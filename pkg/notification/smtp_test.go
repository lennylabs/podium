package notification

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness/smtprelay"
)

// relaySMTP returns an email provider pointed at relay, trusting its
// certificate, in mode.
func relaySMTP(relay *smtprelay.Relay, mode SMTPTLSMode) SMTP {
	return SMTP{
		Host:      relay.Host(),
		Port:      relay.Port(),
		From:      "podium@acme.com",
		To:        []string{"ops@acme.com"},
		TLS:       mode,
		TLSConfig: &tls.Config{RootCAs: relay.CertPool()},
	}
}

// Spec: §9.1 — the email NotificationProvider sends to a Notification's
// own Recipients and renders the severity, title, and body into the mail.
// Spec: §13.12 (Notifications) — under the default opportunistic mode a relay
// that offers no STARTTLS receives the message over the plain connection.
func TestSMTP_NotifyUsesRecipientsAndRendersMessage(t *testing.T) {
	relay := smtprelay.Start(t, smtprelay.Options{})
	s := relaySMTP(relay, "")
	err := s.Notify(context.Background(), Notification{
		Severity:   SeverityError,
		Title:      "ingest-failed",
		Body:       "git fetch failed for layer team-shared",
		Recipients: []string{"alice@acme.com", "bob@acme.com"},
		Time:       time.Unix(0, 0).UTC(),
	})
	if err != nil {
		t.Fatalf("Notify: %v", err)
	}
	msgs := relay.Messages()
	if len(msgs) != 1 {
		t.Fatalf("relay accepted %d messages, want 1", len(msgs))
	}
	m := msgs[0]
	if m.From != "podium@acme.com" {
		t.Errorf("from = %q", m.From)
	}
	// Per-notification Recipients override the configured To list.
	if strings.Join(m.To, ",") != "alice@acme.com,bob@acme.com" {
		t.Errorf("to = %v, want notification recipients", m.To)
	}
	if !strings.Contains(m.Data, "Subject: [podium error] ingest-failed") {
		t.Errorf("missing severity-prefixed subject in message:\n%s", m.Data)
	}
	if !strings.Contains(m.Data, "git fetch failed for layer team-shared") {
		t.Errorf("missing body in message:\n%s", m.Data)
	}
	if m.TLS {
		t.Errorf("message sent over TLS by a relay that offers no STARTTLS")
	}
}

// Spec: §9.1 — when a Notification carries no Recipients, the email
// provider falls back to its configured To list.
func TestSMTP_FallsBackToConfiguredRecipients(t *testing.T) {
	relay := smtprelay.Start(t, smtprelay.Options{})
	s := relaySMTP(relay, SMTPTLSOpportunistic)
	s.To = []string{"team@acme.com"}
	if err := s.Notify(context.Background(), Notification{Title: "t", Body: "b"}); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	msgs := relay.Messages()
	if len(msgs) != 1 || strings.Join(msgs[0].To, ",") != "team@acme.com" {
		t.Errorf("messages = %+v, want one to the configured To", msgs)
	}
}

// Spec: §9.1 — port 0 dials the submission port 587.
func TestSMTP_DefaultPort(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := SMTP{Host: "127.0.0.1", From: "p@acme.com", To: []string{"x@acme.com"}}.Notify(ctx, Notification{Title: "t"})
	if err == nil || !strings.Contains(err.Error(), "127.0.0.1:587") {
		t.Errorf("err = %v, want a dial error naming 127.0.0.1:587", err)
	}
}

// Spec: §9.1 — the email provider reports an error rather than silently
// dropping a notification when no recipient can be resolved, or when the
// host / sender is unset.
func TestSMTP_ErrorsOnMissingFields(t *testing.T) {
	cases := []struct {
		name string
		s    SMTP
	}{
		{"no host", SMTP{From: "p@acme.com", To: []string{"x@acme.com"}}},
		{"no from", SMTP{Host: "h", To: []string{"x@acme.com"}}},
		{"no recipients", SMTP{Host: "h", From: "p@acme.com"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := c.s.Notify(context.Background(), Notification{Title: "t"}); err == nil {
				t.Errorf("Notify(%s) = nil, want error", c.name)
			}
		})
	}
}

// Spec: §9.1 — the email provider identifies as "email".
func TestSMTP_ID(t *testing.T) {
	if id := (SMTP{}).ID(); id != "email" {
		t.Errorf("ID() = %q, want email", id)
	}
}

// Spec: §13.12 (Notifications, PODIUM_NOTIFICATION_SMTP_TLS) — under
// `required`, a relay that does not offer STARTTLS receives no credential,
// sender, or recipient, and the delivery fails.
func TestSMTP_RequiredRefusesARelayWithoutSTARTTLS(t *testing.T) {
	relay := smtprelay.Start(t, smtprelay.Options{})
	s := relaySMTP(relay, SMTPTLSRequired)
	s.Username, s.Password = "alice", "secret"
	err := s.Notify(context.Background(), Notification{Title: "t", Body: "b"})
	if !errors.Is(err, ErrSTARTTLSUnavailable) {
		t.Fatalf("err = %v, want ErrSTARTTLSUnavailable", err)
	}
	cmds := relay.Commands()
	for _, verb := range []string{"AUTH", "MAIL", "RCPT", "DATA"} {
		if slices.Contains(cmds, verb) {
			t.Errorf("relay received %s before the refusal: %v", verb, cmds)
		}
	}
	if !slices.Contains(cmds, "QUIT") {
		t.Errorf("session not ended with QUIT: %v", cmds)
	}
	if n := len(relay.Messages()); n != 0 {
		t.Errorf("relay accepted %d messages, want 0", n)
	}
}

// Spec: §13.12 (Notifications, PODIUM_NOTIFICATION_SMTP_TLS) — a relay that
// offers STARTTLS receives the message, and the credentials, over the
// upgraded connection under either value.
func TestSMTP_STARTTLSUpgradesUnderBothModes(t *testing.T) {
	for _, mode := range []SMTPTLSMode{SMTPTLSOpportunistic, SMTPTLSRequired} {
		t.Run(string(mode), func(t *testing.T) {
			relay := smtprelay.Start(t, smtprelay.Options{STARTTLS: true})
			s := relaySMTP(relay, mode)
			s.Username, s.Password = "alice", "secret"
			if err := s.Notify(context.Background(), Notification{Title: "t", Body: "b"}); err != nil {
				t.Fatalf("Notify: %v", err)
			}
			msgs := relay.Messages()
			if len(msgs) != 1 || !msgs[0].TLS {
				t.Fatalf("messages = %+v, want one sent over TLS", msgs)
			}
			cmds := relay.Commands()
			if i, j := slices.Index(cmds, "STARTTLS"), slices.Index(cmds, "AUTH"); i < 0 || j < i {
				t.Errorf("AUTH not sent after STARTTLS: %v", cmds)
			}
		})
	}
}

// Spec: §13.12 (Notifications, PODIUM_NOTIFICATION_SMTP_TLS) — under either
// value, a STARTTLS handshake whose relay certificate does not verify fails
// the delivery before the sender is named.
func TestSMTP_FailedHandshakeFailsTheDelivery(t *testing.T) {
	for _, mode := range []SMTPTLSMode{SMTPTLSOpportunistic, SMTPTLSRequired} {
		t.Run(string(mode), func(t *testing.T) {
			relay := smtprelay.Start(t, smtprelay.Options{STARTTLS: true})
			s := relaySMTP(relay, mode)
			s.TLSConfig = nil // system roots, which do not hold the relay's certificate
			err := s.Notify(context.Background(), Notification{Title: "t"})
			if err == nil || !strings.Contains(err.Error(), "STARTTLS") {
				t.Fatalf("err = %v, want a STARTTLS failure", err)
			}
			if slices.Contains(relay.Commands(), "MAIL") || len(relay.Messages()) != 0 {
				t.Errorf("relay received a message after a failed handshake: %v", relay.Commands())
			}
		})
	}
}

// Spec: §13.12 (Notifications) — a configured TLSConfig is used without
// being changed, and its ServerName defaults to the relay host.
func TestSMTP_TLSConfigIsClonedWithTheHostAsServerName(t *testing.T) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS13}
	got := SMTP{Host: "smtp.acme.com", TLSConfig: cfg}.tlsConfig()
	if got == cfg || got.ServerName != "smtp.acme.com" || got.MinVersion != tls.VersionTLS13 {
		t.Errorf("tlsConfig = %+v, want a clone with ServerName smtp.acme.com", got)
	}
	if cfg.ServerName != "" {
		t.Errorf("configured TLSConfig changed: ServerName = %q", cfg.ServerName)
	}
	named := SMTP{Host: "smtp.acme.com", TLSConfig: &tls.Config{ServerName: "relay.acme.com"}}.tlsConfig()
	if named.ServerName != "relay.acme.com" {
		t.Errorf("ServerName = %q, want the configured relay.acme.com", named.ServerName)
	}
}

// Spec: §9.1 — the email provider reports a relay that rejects the session
// as a failed delivery: a relay without AUTH when credentials are set, and a
// rejected recipient.
func TestSMTP_RelayRefusalsFailTheDelivery(t *testing.T) {
	cases := map[string]struct {
		opts smtprelay.Options
		user string
		want string
	}{
		"no AUTH":           {smtprelay.Options{NoAUTH: true}, "alice", "does not offer AUTH"},
		"AUTH rejected":     {smtprelay.Options{Reject: []string{"AUTH"}}, "alice", "AUTH with"},
		"MAIL rejected":     {smtprelay.Options{Reject: []string{"MAIL"}}, "", "MAIL"},
		"RCPT rejected":     {smtprelay.Options{Reject: []string{"RCPT"}}, "", "RCPT"},
		"DATA rejected":     {smtprelay.Options{Reject: []string{"DATA"}}, "", "DATA"},
		"EHLO and HELO 550": {smtprelay.Options{Reject: []string{"EHLO", "HELO"}}, "", "EHLO"},
		"message rejected":  {smtprelay.Options{RejectMessage: true}, "", "end message"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			relay := smtprelay.Start(t, c.opts)
			s := relaySMTP(relay, SMTPTLSOpportunistic)
			if c.user != "" {
				s.Username, s.Password = c.user, "secret"
			}
			err := s.Notify(context.Background(), Notification{Title: "t"})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want one containing %q", err, c.want)
			}
		})
	}
}

// Spec: §9.1 — the context bounds the whole session, so a relay that accepts
// the connection and never greets does not hold the delivery.
func TestSMTP_ContextBoundsTheSession(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		c, err := ln.Accept()
		if err == nil {
			t.Cleanup(func() { _ = c.Close() })
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	s := SMTP{Host: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port, From: "p@acme.com", To: []string{"x@acme.com"}}
	start := time.Now()
	if err := s.Notify(ctx, Notification{Title: "t"}); err == nil || !strings.Contains(err.Error(), "greeting") {
		t.Errorf("err = %v, want a greeting failure", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Notify returned after %v, want it bounded by the context", d)
	}
}

// Spec: §13.12 (Notifications, PODIUM_NOTIFICATION_SMTP_TLS) — the values are
// `opportunistic` and `required`, the empty string is the default, and every
// other value, including another case, is refused.
func TestParseSMTPTLSMode(t *testing.T) {
	for in, want := range map[string]SMTPTLSMode{"": SMTPTLSOpportunistic, "opportunistic": SMTPTLSOpportunistic, "required": SMTPTLSRequired} {
		if got, err := ParseSMTPTLSMode(in); err != nil || got != want {
			t.Errorf("ParseSMTPTLSMode(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"Required", "true", "starttls", " required"} {
		if _, err := ParseSMTPTLSMode(in); !errors.Is(err, ErrUnknownSMTPTLSMode) {
			t.Errorf("ParseSMTPTLSMode(%q) err = %v, want ErrUnknownSMTPTLSMode", in, err)
		}
	}
}
