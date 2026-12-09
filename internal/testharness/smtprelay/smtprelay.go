// Package smtprelay is a loopback SMTP relay for tests of the §9.1 email
// NotificationProvider. It speaks enough ESMTP for net/smtp's client: EHLO,
// optional STARTTLS under a generated self-signed certificate, AUTH PLAIN,
// MAIL, RCPT, DATA, RSET, NOOP, and QUIT. It records every command and every
// accepted message, so a test can assert what a client sent and whether it
// sent it over TLS.
//
// Spec: §13.12 (Notifications, PODIUM_NOTIFICATION_SMTP_TLS)
package smtprelay

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/textproto"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Message is one message the relay accepted.
type Message struct {
	From string
	To   []string
	Data string
	// TLS reports whether STARTTLS had upgraded the session when the
	// message was accepted.
	TLS bool
}

// Options configures a Relay.
type Options struct {
	// STARTTLS makes the relay advertise and accept STARTTLS.
	STARTTLS bool
	// NoAUTH makes the relay advertise no AUTH extension.
	NoAUTH bool
	// Reject names command verbs, such as "RCPT", that the relay answers
	// with 550.
	Reject []string
	// RejectMessage makes the relay answer the end of a message's data
	// with 554 and keep no message.
	RejectMessage bool
}

// Relay is a running loopback SMTP relay.
type Relay struct {
	ln      net.Listener
	opts    Options
	cert    tls.Certificate
	certDER []byte

	// mu guards commands and messages, which the session goroutines append
	// to while the test reads them.
	mu       sync.Mutex
	commands []string
	messages []Message
	wg       sync.WaitGroup
}

// Start runs a relay on a loopback port until the test ends.
func Start(t testing.TB, opts Options) *Relay {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("smtprelay: listen: %v", err)
	}
	r := &Relay{ln: ln, opts: opts}
	r.cert, r.certDER = selfSigned(t)
	r.wg.Add(1)
	go r.accept()
	t.Cleanup(func() {
		_ = ln.Close()
		r.wg.Wait()
	})
	return r
}

// Host is the relay's host, 127.0.0.1, which its certificate names.
func (r *Relay) Host() string { return "127.0.0.1" }

// Port is the relay's port.
func (r *Relay) Port() int { return r.ln.Addr().(*net.TCPAddr).Port }

// CertPool holds the relay's self-signed certificate, for a client that
// should trust it.
func (r *Relay) CertPool() *x509.CertPool {
	pool := x509.NewCertPool()
	c, _ := x509.ParseCertificate(r.certDER)
	pool.AddCert(c)
	return pool
}

// CAPEM is the relay's certificate in PEM form, for SSL_CERT_FILE of a
// subprocess that should trust it.
func (r *Relay) CAPEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: r.certDER})
}

// Commands returns the command verbs the relay received, upper-cased, in
// order across sessions.
func (r *Relay) Commands() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.commands...)
}

// Messages returns the messages the relay accepted.
func (r *Relay) Messages() []Message {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Message(nil), r.messages...)
}

// WaitForMessages waits until the relay has accepted n messages or the
// timeout passes, and reports whether it has.
func (r *Relay) WaitForMessages(n int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if len(r.Messages()) >= n {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (r *Relay) accept() {
	defer r.wg.Done()
	for {
		conn, err := r.ln.Accept()
		if err != nil {
			return
		}
		r.wg.Add(1)
		go func() {
			defer r.wg.Done()
			defer func() { _ = conn.Close() }()
			r.session(conn)
		}()
	}
}

// session serves one connection. It ends on QUIT, on a read error, or when
// the connection closes.
func (r *Relay) session(conn net.Conn) {
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	tp := textproto.NewConn(conn)
	_ = tp.PrintfLine("220 relay ESMTP")
	upgraded := false
	var from string
	var to []string
	for {
		line, err := tp.ReadLine()
		if err != nil {
			return
		}
		verb, arg, _ := strings.Cut(line, " ")
		verb = strings.ToUpper(verb)
		r.record(verb)
		if slices.Contains(r.opts.Reject, verb) {
			_ = tp.PrintfLine("550 rejected")
			continue
		}
		switch verb {
		case "EHLO", "HELO":
			lines := []string{"relay", "8BITMIME"}
			if !r.opts.NoAUTH {
				lines = append(lines, "AUTH PLAIN")
			}
			if r.opts.STARTTLS && !upgraded {
				lines = append(lines, "STARTTLS")
			}
			for i, l := range lines {
				sep := "-"
				if i == len(lines)-1 {
					sep = " "
				}
				_ = tp.PrintfLine("250%s%s", sep, l)
			}
		case "STARTTLS":
			if !r.opts.STARTTLS || upgraded {
				_ = tp.PrintfLine("502 not offered")
				continue
			}
			_ = tp.PrintfLine("220 go ahead")
			tc := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{r.cert}})
			if err := tc.Handshake(); err != nil {
				return
			}
			conn, upgraded = tc, true
			tp = textproto.NewConn(tc)
			from, to = "", nil
		case "AUTH":
			_ = tp.PrintfLine("235 accepted")
		case "MAIL":
			from = addrArg(arg)
			_ = tp.PrintfLine("250 ok")
		case "RCPT":
			to = append(to, addrArg(arg))
			_ = tp.PrintfLine("250 ok")
		case "DATA":
			_ = tp.PrintfLine("354 send")
			b, err := io.ReadAll(tp.DotReader())
			if err != nil {
				return
			}
			if r.opts.RejectMessage {
				_ = tp.PrintfLine("554 message rejected")
				continue
			}
			r.mu.Lock()
			r.messages = append(r.messages, Message{From: from, To: to, Data: string(b), TLS: upgraded})
			r.mu.Unlock()
			from, to = "", nil
			_ = tp.PrintfLine("250 queued")
		case "RSET", "NOOP":
			_ = tp.PrintfLine("250 ok")
		case "QUIT":
			_ = tp.PrintfLine("221 bye")
			return
		default:
			_ = tp.PrintfLine("500 unknown")
		}
	}
}

func (r *Relay) record(verb string) {
	r.mu.Lock()
	r.commands = append(r.commands, verb)
	r.mu.Unlock()
}

// addrArg extracts the address from "FROM:<a@b>" or "TO:<a@b>".
func addrArg(arg string) string {
	_, v, _ := strings.Cut(arg, ":")
	v, _, _ = strings.Cut(strings.TrimSpace(v), " ")
	return strings.Trim(v, "<>")
}

// selfSigned makes a P-384 certificate for 127.0.0.1 and localhost.
func selfSigned(t testing.TB) (tls.Certificate, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatalf("smtprelay: key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "smtprelay"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:              []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("smtprelay: certificate: %v", err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, der
}
