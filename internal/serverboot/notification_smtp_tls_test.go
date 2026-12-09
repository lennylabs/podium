package serverboot

import (
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/notification"
)

// Spec: §13.12 (Notifications, PODIUM_NOTIFICATION_SMTP_TLS) — unset and the
// empty string select opportunistic, required is read as required, and the
// mode reaches the email provider, alone and inside multi.
func TestNotificationSMTPTLS_ModeReachesTheEmailProvider(t *testing.T) {
	newBootFixture(t)
	for raw, want := range map[string]notification.SMTPTLSMode{
		"":              notification.SMTPTLSOpportunistic,
		"opportunistic": notification.SMTPTLSOpportunistic,
		"required":      notification.SMTPTLSRequired,
	} {
		t.Setenv("PODIUM_NOTIFICATION_SMTP_TLS", raw)
		cfg, err := loadBootConfig()
		if err != nil {
			t.Fatalf("%q: loadBootConfig: %v", raw, err)
		}
		if cfg.notificationSMTPTLS != want {
			t.Errorf("%q: mode = %q, want %q", raw, cfg.notificationSMTPTLS, want)
		}
	}

	t.Setenv("PODIUM_NOTIFICATION_SMTP_HOST", "smtp.acme.com")
	t.Setenv("PODIUM_NOTIFICATION_SMTP_FROM", "podium@acme.com")
	t.Setenv("PODIUM_NOTIFICATION_PROVIDER", "email")
	if p, ok := openNotifier(notification.SMTPTLSRequired).(notification.SMTP); !ok || p.TLS != notification.SMTPTLSRequired {
		t.Errorf("email provider = %+v, want TLS required", p)
	}
	t.Setenv("PODIUM_NOTIFICATION_PROVIDER", "multi")
	multi, ok := openNotifier(notification.SMTPTLSRequired).(notification.MultiProvider)
	if !ok {
		t.Fatalf("multi provider type = %T", multi)
	}
	found := false
	for _, sub := range multi.Providers {
		if s, ok := sub.(notification.SMTP); ok {
			found = s.TLS == notification.SMTPTLSRequired
		}
	}
	if !found {
		t.Errorf("multi providers = %+v, want an email provider with TLS required", multi.Providers)
	}
}

// Spec: §13.12 (Notifications, PODIUM_NOTIFICATION_SMTP_TLS; Values the
// registry refuses) — a value that names neither mode refuses the start with
// config.invalid naming the variable and the value, whichever provider is
// selected, and a white-space value refuses it as a security setting.
// Matrix: §6.10 (config.invalid)
func TestNotificationSMTPTLS_Refusals(t *testing.T) {
	newBootFixture(t)
	for _, raw := range []string{"Required", "starttls", "true"} {
		t.Setenv("PODIUM_NOTIFICATION_SMTP_TLS", raw)
		_, err := loadBootConfig()
		if err == nil || !strings.HasPrefix(err.Error(), "config.invalid: PODIUM_NOTIFICATION_SMTP_TLS") || !strings.Contains(err.Error(), `"`+raw+`"`) {
			t.Errorf("%q: %v, want config.invalid naming PODIUM_NOTIFICATION_SMTP_TLS and the value", raw, err)
		}
	}
	t.Setenv("PODIUM_NOTIFICATION_SMTP_TLS", "  ")
	_, err := loadBootConfig()
	if err == nil || !strings.HasPrefix(err.Error(), "config.invalid: PODIUM_NOTIFICATION_SMTP_TLS is set to white space alone") {
		t.Errorf("white space: %v, want the security-class refusal", err)
	}

	cfg := &Config{}
	t.Setenv("PODIUM_NOTIFICATION_SMTP_TLS", "bogus")
	cfg.notificationSMTPTLS, cfg.notificationSMTPTLSErr = parseNotificationSMTPTLS()
	if cfg.notificationSMTPTLS != notification.SMTPTLSOpportunistic {
		t.Errorf("refused value mode = %q, want the default", cfg.notificationSMTPTLS)
	}
	found := false
	for _, e := range cfg.SettingErrors() {
		found = found || strings.Contains(e.Error(), "PODIUM_NOTIFICATION_SMTP_TLS")
	}
	if !found {
		t.Error("SettingErrors reports no refusal of PODIUM_NOTIFICATION_SMTP_TLS=bogus")
	}
}
