// Package notification implements the §9 NotificationProvider SPI.
// Providers deliver operational notifications (ingest failure,
// embedding-provider outage past N minutes, layer auto-disable on
// force-push) to a fanout target configured by the operator via
// PODIUM_NOTIFICATION_PROVIDER.
//
// This is distinct from the §7.3.2 outbound webhook stream, which
// carries change events for downstream consumers (manifest
// upserted, dependents changed, etc.). NotificationProvider is for
// operators; webhooks are for tooling.
package notification

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/smtp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/outbound"
	"github.com/lennylabs/podium/pkg/webhook"
)

// Severity classifies a Notification.
type Severity string

const (
	SeverityInfo    Severity = "info"
	SeverityWarning Severity = "warning"
	SeverityError   Severity = "error"
)

// Notification is one operational message.
type Notification struct {
	Severity   Severity          `json:"severity"`
	Title      string            `json:"title"`
	Body       string            `json:"body"`
	Recipients []string          `json:"recipients,omitempty"`
	Tags       map[string]string `json:"tags,omitempty"`
	Time       time.Time         `json:"time"`
}

// Provider is the SPI an implementation satisfies.
type Provider interface {
	ID() string
	Notify(ctx context.Context, n Notification) error
}

// Noop discards notifications. Default when no provider is wired.
type Noop struct{}

// ID returns "noop".
func (Noop) ID() string { return "noop" }

// Notify discards n.
func (Noop) Notify(context.Context, Notification) error { return nil }

// LogProvider writes each notification to log.Printf. Useful for
// standalone deployments where stdout/stderr is the only sink.
type LogProvider struct{}

// ID returns "log".
func (LogProvider) ID() string { return "log" }

// Notify writes a single-line representation.
func (LogProvider) Notify(_ context.Context, n Notification) error {
	tags := ""
	if len(n.Tags) > 0 {
		keys := make([]string, 0, len(n.Tags))
		for k := range n.Tags {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		buf := bytes.Buffer{}
		for _, k := range keys {
			fmt.Fprintf(&buf, " %s=%s", k, n.Tags[k])
		}
		tags = buf.String()
	}
	log.Printf("[notify %s] %s — %s%s", n.Severity, n.Title, n.Body, tags)
	return nil
}

// Webhook posts a JSON payload to URL, signed with the two §7.3.2
// signature headers when Secret is set, so receivers can reuse their
// outbound webhook verification code.
type Webhook struct {
	URL    string
	Secret string // optional HMAC key
	Client *http.Client
}

// ID returns "webhook".
func (Webhook) ID() string { return "webhook" }

// Notify POSTs n to URL with Content-Type application/json. When
// Secret is set, X-Podium-Signature carries sha256= and the hex
// HMAC-SHA256 of the body, and X-Podium-Signature-384 carries sha384=
// and the hex HMAC-SHA-384 of the body.
//
// Spec: §13.12 (Notifications, PODIUM_NOTIFICATION_WEBHOOK_SECRET)
func (w Webhook) Notify(ctx context.Context, n Notification) error {
	if w.URL == "" {
		return errors.New("notification: webhook URL required")
	}
	body, err := json.Marshal(n)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if w.Secret != "" {
		webhook.SetSignatureHeaders(req.Header, body, w.Secret)
	}
	c := w.Client
	if c == nil {
		c = outbound.Default().Client(cryptoprofile.Webhooks)
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode >= 400 {
		return fmt.Errorf("notification: webhook returned %d", resp.StatusCode)
	}
	return nil
}

// SMTPTLSMode is the STARTTLS requirement of the email provider, the
// value of PODIUM_NOTIFICATION_SMTP_TLS.
type SMTPTLSMode string

const (
	// SMTPTLSOpportunistic upgrades the connection with STARTTLS when the
	// relay offers it and sends over the unencrypted connection when it
	// does not. It is the default, and the zero value means it.
	SMTPTLSOpportunistic SMTPTLSMode = "opportunistic"
	// SMTPTLSRequired sends only over a connection STARTTLS has upgraded.
	SMTPTLSRequired SMTPTLSMode = "required"
)

// ErrUnknownSMTPTLSMode is returned by ParseSMTPTLSMode for a value that
// names neither mode.
var ErrUnknownSMTPTLSMode = errors.New("notification: unknown SMTP TLS mode")

// ErrSTARTTLSUnavailable is returned by SMTP.Notify under SMTPTLSRequired
// when the relay does not offer STARTTLS.
var ErrSTARTTLSUnavailable = errors.New("notification: smtp relay does not offer STARTTLS")

// ParseSMTPTLSMode reads a PODIUM_NOTIFICATION_SMTP_TLS value. The empty
// string is the unset variable and selects the default; the caller reads
// a white-space value as a refusal before it gets here (§13.12 class rule).
// The match is exact, so "Required" is refused rather than read as a mode.
//
// Spec: §13.12 (Notifications, PODIUM_NOTIFICATION_SMTP_TLS)
func ParseSMTPTLSMode(v string) (SMTPTLSMode, error) {
	switch SMTPTLSMode(v) {
	case "", SMTPTLSOpportunistic:
		return SMTPTLSOpportunistic, nil
	case SMTPTLSRequired:
		return SMTPTLSRequired, nil
	}
	return "", fmt.Errorf("%w %q: want %s or %s", ErrUnknownSMTPTLSMode, v, SMTPTLSOpportunistic, SMTPTLSRequired)
}

// SMTP delivers notifications as email over SMTP, the email delivery
// of the §9.1 NotificationProvider. Each Notification is sent to its
// own Recipients list when present, falling back to the provider's
// configured To addresses. The message body carries the severity,
// title, and body as an RFC 5322 text/plain mail.
type SMTP struct {
	// Host and Port name the SMTP relay (for example "smtp.acme.com",
	// 587). Port 0 defaults to 587 (submission).
	Host string
	Port int
	// From is the envelope and header sender address.
	From string
	// To is the default recipient list used when a Notification
	// carries no Recipients of its own.
	To []string
	// Username and Password authenticate via PLAIN auth when both are
	// set. Left empty for relays that accept unauthenticated
	// submission from the registry host.
	Username string
	Password string
	// TLS is the STARTTLS requirement. The zero value is
	// SMTPTLSOpportunistic.
	TLS SMTPTLSMode
	// TLSConfig is the client configuration of the STARTTLS handshake. Nil
	// uses a configuration that verifies the relay's certificate for Host
	// with the system roots. Its ServerName, when empty, is set to Host.
	// The cryptographic profile supplies its own configuration here.
	TLSConfig *tls.Config
}

// ID returns "email".
func (SMTP) ID() string { return "email" }

// Notify renders n as an email and sends it to the resolved
// recipient list. Returns an error when no recipient can be
// determined, when STARTTLS is required and the relay does not offer
// it, when a STARTTLS handshake fails, or when the relay rejects the
// message. ctx bounds the whole session.
func (s SMTP) Notify(ctx context.Context, n Notification) error {
	if s.Host == "" {
		return errors.New("notification: smtp host required")
	}
	if s.From == "" {
		return errors.New("notification: smtp from address required")
	}
	to := n.Recipients
	if len(to) == 0 {
		to = s.To
	}
	if len(to) == 0 {
		return errors.New("notification: smtp has no recipients (set To or Notification.Recipients)")
	}
	port := s.Port
	if port == 0 {
		port = 587
	}
	addr := fmt.Sprintf("%s:%d", s.Host, port)
	return s.send(ctx, addr, to, s.message(to, n))
}

// send runs one SMTP session to addr. It follows smtp.SendMail, which
// accepts no tls.Config and cannot refuse a relay that offers no
// STARTTLS, with the STARTTLS step made explicit.
func (s SMTP) send(ctx context.Context, addr string, to []string, msg []byte) error {
	conn, err := outbound.Default().Dialer().DialContext(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("notification: smtp: dial %s: %w", addr, err)
	}
	// Closing the connection on cancellation unblocks a read the relay
	// never answers, so ctx bounds the session and not only the dial.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	c, err := outbound.Default().NewSMTPClient(conn, s.Host)
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("notification: smtp: greeting from %s: %w", addr, err)
	}
	defer func() { _ = c.Close() }()
	if err := s.startTLS(c); err != nil {
		return err
	}
	if err := s.auth(c); err != nil {
		return err
	}
	return deliverMessage(c, s.From, to, msg)
}

// startTLS upgrades the session when the relay offers STARTTLS. Under
// SMTPTLSRequired a relay that does not offer it ends the session before
// any credential, sender, or recipient is sent.
//
// Spec: §13.12 (Notifications, PODIUM_NOTIFICATION_SMTP_TLS)
func (s SMTP) startTLS(c *smtp.Client) error {
	// Hello surfaces an EHLO failure, which Extension would report only as
	// an extension the relay does not offer. "localhost" is the name
	// smtp.SendMail sent.
	if err := c.Hello("localhost"); err != nil {
		return fmt.Errorf("notification: smtp: EHLO to %s: %w", s.Host, err)
	}
	if offered, _ := c.Extension("STARTTLS"); !offered {
		if s.TLS == SMTPTLSRequired {
			_ = c.Quit()
			return fmt.Errorf("%w: %s (PODIUM_NOTIFICATION_SMTP_TLS=required)", ErrSTARTTLSUnavailable, s.Host)
		}
		return nil
	}
	if err := c.StartTLS(s.tlsConfig()); err != nil {
		return fmt.Errorf("notification: smtp: STARTTLS with %s: %w", s.Host, err)
	}
	return nil
}

// tlsConfig is the STARTTLS client configuration: TLSConfig, or the smtp
// surface's configuration of the process's outbound policy, which under
// default is the configuration smtp.SendMail used, with ServerName
// defaulting to Host.
func (s SMTP) tlsConfig() *tls.Config {
	if s.TLSConfig == nil {
		return outbound.Default().ClientTLSConfig(cryptoprofile.SMTP, s.Host)
	}
	cfg := s.TLSConfig.Clone()
	if cfg.ServerName == "" {
		cfg.ServerName = s.Host
	}
	return cfg
}

// auth authenticates with PLAIN when both credentials are set. net/smtp's
// PlainAuth refuses to send them over an unencrypted connection to a host
// other than localhost, as smtp.SendMail did.
func (s SMTP) auth(c *smtp.Client) error {
	if s.Username == "" || s.Password == "" {
		return nil
	}
	if ok, _ := c.Extension("AUTH"); !ok {
		return fmt.Errorf("notification: smtp: %s does not offer AUTH", s.Host)
	}
	if err := c.Auth(smtp.PlainAuth("", s.Username, s.Password, s.Host)); err != nil {
		return fmt.Errorf("notification: smtp: AUTH with %s: %w", s.Host, err)
	}
	return nil
}

// deliverMessage sends the envelope and msg, then ends the session.
func deliverMessage(c *smtp.Client, from string, to []string, msg []byte) error {
	if err := c.Mail(from); err != nil {
		return fmt.Errorf("notification: smtp: MAIL: %w", err)
	}
	for _, rcpt := range to {
		if err := c.Rcpt(rcpt); err != nil {
			return fmt.Errorf("notification: smtp: RCPT %s: %w", rcpt, err)
		}
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("notification: smtp: DATA: %w", err)
	}
	if _, err := w.Write(msg); err != nil {
		return fmt.Errorf("notification: smtp: write message: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("notification: smtp: end message: %w", err)
	}
	return c.Quit()
}

// message builds the RFC 5322 representation of n addressed to the
// resolved recipient list. The subject prefixes the severity so an
// operator can filter on it; the body repeats the structured fields.
func (s SMTP) message(to []string, n Notification) []byte {
	subject := n.Title
	if n.Severity != "" {
		subject = fmt.Sprintf("[podium %s] %s", n.Severity, n.Title)
	}
	when := n.Time
	if when.IsZero() {
		when = time.Now()
	}
	var b strings.Builder
	fmt.Fprintf(&b, "From: %s\r\n", s.From)
	fmt.Fprintf(&b, "To: %s\r\n", strings.Join(to, ", "))
	fmt.Fprintf(&b, "Subject: %s\r\n", subject)
	fmt.Fprintf(&b, "Date: %s\r\n", when.UTC().Format(time.RFC1123Z))
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	b.WriteString("\r\n")
	b.WriteString(n.Body)
	if len(n.Tags) > 0 {
		keys := make([]string, 0, len(n.Tags))
		for k := range n.Tags {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteString("\r\n\r\n")
		for _, k := range keys {
			fmt.Fprintf(&b, "%s: %s\r\n", k, n.Tags[k])
		}
	}
	return []byte(b.String())
}

// MultiProvider fans a Notify out to every wrapped provider. A
// failure from any single provider is logged and other providers
// still receive the notification.
type MultiProvider struct {
	Providers []Provider
}

// ID returns "multi".
func (MultiProvider) ID() string { return "multi" }

// Notify fans out to every provider concurrently. Returns the
// first error observed; all providers complete regardless.
func (m MultiProvider) Notify(ctx context.Context, n Notification) error {
	if len(m.Providers) == 0 {
		return nil
	}
	var wg sync.WaitGroup
	errs := make([]error, len(m.Providers))
	for i, p := range m.Providers {
		wg.Add(1)
		go func(i int, p Provider) {
			defer wg.Done()
			errs[i] = p.Notify(ctx, n)
		}(i, p)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}
