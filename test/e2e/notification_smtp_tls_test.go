package e2e

// PODIUM_NOTIFICATION_SMTP_TLS through the binary. A standalone server sends
// its ingest-failure notification through the email provider to a loopback
// SMTP relay, and the relay records what the registry sent and whether
// STARTTLS had upgraded the session.
//
// Spec: §13.12 (Notifications, PODIUM_NOTIFICATION_SMTP_TLS; Values the
// registry refuses), §9.1 (NotificationProvider).

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness/smtprelay"
)

// startServerEmailNotifier boots a standalone server whose email provider
// sends to relay with PODIUM_NOTIFICATION_SMTP_TLS=mode, or with the variable
// unset when mode is empty.
func startServerEmailNotifier(t *testing.T, relay *smtprelay.Relay, mode string, extra ...string) *serverProc {
	t.Helper()
	env := []string{
		"HOME=" + t.TempDir(),
		"PODIUM_NOTIFICATION_PROVIDER=email",
		"PODIUM_NOTIFICATION_SMTP_HOST=" + relay.Host(),
		fmt.Sprintf("PODIUM_NOTIFICATION_SMTP_PORT=%d", relay.Port()),
		"PODIUM_NOTIFICATION_SMTP_FROM=podium@acme.com",
		"PODIUM_NOTIFICATION_SMTP_TO=ops@acme.com",
	}
	if mode != "" {
		env = append(env, "PODIUM_NOTIFICATION_SMTP_TLS="+mode)
	}
	return startServerArgs(t, append(env, extra...), "serve", "--standalone", "--layer-path", writeRegistry(t, map[string]string{
		"seed/ARTIFACT.md": smallteamLowArtifact("seed"),
	}))
}

// waitForLog waits until the server log contains want and returns the log.
func waitForLog(t *testing.T, srv *serverProc, want string, timeout time.Duration) (string, bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if l := srv.log(); strings.Contains(l, want) {
			return l, true
		}
		if time.Now().After(deadline) {
			return srv.log(), false
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Spec: §13.12 (Notifications, PODIUM_NOTIFICATION_SMTP_TLS) — under the
// default, a relay that offers no STARTTLS receives the notification over the
// plain connection.
func TestNotificationSMTPTLS_DefaultSendsWithoutSTARTTLS(t *testing.T) {
	t.Parallel()
	relay := smtprelay.Start(t, smtprelay.Options{})
	srv := startServerEmailNotifier(t, relay, "")
	failLayerReingest(t, srv, "smtp-default-layer")
	if !relay.WaitForMessages(1, 10*time.Second) {
		t.Fatalf("relay received no notification\nserver log:\n%s", srv.log())
	}
	m := relay.Messages()[0]
	if m.TLS || !strings.Contains(m.Data, "ingest failed for layer smtp-default-layer") || !slices.Equal(m.To, []string{"ops@acme.com"}) {
		t.Errorf("message = %+v, want the ingest-failure notification to ops@acme.com over the plain connection", m)
	}
}

// Spec: §13.12 (Notifications, PODIUM_NOTIFICATION_SMTP_TLS) — under
// `required`, a relay that offers no STARTTLS receives no sender, recipient,
// or message; the delivery fails and the registry logs it with the provider.
func TestNotificationSMTPTLS_RequiredRefusesARelayWithoutSTARTTLS(t *testing.T) {
	t.Parallel()
	relay := smtprelay.Start(t, smtprelay.Options{})
	srv := startServerEmailNotifier(t, relay, "required")
	failLayerReingest(t, srv, "smtp-required-layer")
	log, ok := waitForLog(t, srv, "notification (email):", 10*time.Second)
	if !ok {
		t.Fatalf("no failed email delivery logged\nserver log:\n%s", log)
	}
	if !strings.Contains(log, "does not offer STARTTLS") {
		t.Errorf("failure line does not name the missing STARTTLS:\n%s", log)
	}
	cmds := relay.Commands()
	for _, verb := range []string{"MAIL", "RCPT", "DATA"} {
		if slices.Contains(cmds, verb) {
			t.Errorf("relay received %s under required: %v", verb, cmds)
		}
	}
	if n := len(relay.Messages()); n != 0 {
		t.Errorf("relay accepted %d messages, want 0", n)
	}
}

// Spec: §13.12 (Notifications, PODIUM_NOTIFICATION_SMTP_TLS) — under the
// default as under `required`, a STARTTLS handshake whose relay certificate
// does not verify fails the delivery.
func TestNotificationSMTPTLS_UnverifiedRelayCertificateFailsTheDelivery(t *testing.T) {
	t.Parallel()
	relay := smtprelay.Start(t, smtprelay.Options{STARTTLS: true})
	srv := startServerEmailNotifier(t, relay, "")
	failLayerReingest(t, srv, "smtp-untrusted-layer")
	log, ok := waitForLog(t, srv, "notification (email):", 10*time.Second)
	if !ok || !strings.Contains(log, "STARTTLS") {
		t.Fatalf("no STARTTLS failure logged\nserver log:\n%s", log)
	}
	if slices.Contains(relay.Commands(), "MAIL") || len(relay.Messages()) != 0 {
		t.Errorf("relay received a message after a failed handshake: %v", relay.Commands())
	}
}

// Spec: §13.12 (Notifications, PODIUM_NOTIFICATION_SMTP_TLS) — under
// `required`, a relay that offers STARTTLS with a certificate the registry
// trusts receives the notification over the upgraded connection.
func TestNotificationSMTPTLS_RequiredSendsOverSTARTTLS(t *testing.T) {
	t.Parallel()
	requireSubprocessTLSTrust(t)
	relay := smtprelay.Start(t, smtprelay.Options{STARTTLS: true})
	srv := startServerEmailNotifier(t, relay, "required", "SSL_CERT_FILE="+writeCABundle(t, [][]byte{relay.CAPEM()}))
	failLayerReingest(t, srv, "smtp-starttls-layer")
	if !relay.WaitForMessages(1, 10*time.Second) {
		t.Fatalf("relay received no notification\nserver log:\n%s", srv.log())
	}
	if m := relay.Messages()[0]; !m.TLS {
		t.Errorf("message sent without STARTTLS under required: %+v", m)
	}
}

// Spec: §13.12 (Notifications, PODIUM_NOTIFICATION_SMTP_TLS; Values the
// registry refuses) — a value that names neither mode, and a value of white
// space alone, refuse the start with config.invalid naming the variable
// before the listener binds, with no notification provider selected.
// Matrix: §6.10 (config.invalid)
func TestNotificationSMTPTLS_SettingRefusedAtStartup(t *testing.T) {
	t.Parallel()
	bad := gwExpectStartupFailure(t, "config.invalid: PODIUM_NOTIFICATION_SMTP_TLS", "PODIUM_NOTIFICATION_SMTP_TLS=Required")
	if !strings.Contains(bad, `"Required"`) {
		t.Errorf("refusal does not name the value:\n%s", bad)
	}
	blank := gwExpectStartupFailure(t, "config.invalid: PODIUM_NOTIFICATION_SMTP_TLS is set to white space alone", "PODIUM_NOTIFICATION_SMTP_TLS= ")
	for _, out := range []string{bad, blank} {
		if strings.Contains(out, "listening on") {
			t.Errorf("the refused start bound a listener:\n%s", out)
		}
	}
}
