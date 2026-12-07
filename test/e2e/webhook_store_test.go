package e2e

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// listWebhooks returns the receivers GET /v1/webhooks lists.
func listWebhooks(t *testing.T, srv *serverProc) []webhookReceiver {
	t.Helper()
	st, body := webhookBearer(t, http.MethodGet, srv.BaseURL+"/v1/webhooks", srv.adminToken, nil)
	if st != http.StatusOK {
		t.Fatalf("GET /v1/webhooks = HTTP %d: %s", st, body)
	}
	var out struct {
		Receivers []webhookReceiver `json:"receivers"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode receivers: %v\n%s", err, body)
	}
	return out.Receivers
}

// Spec: §7.3.2 (Receiver storage), §13.12 (Webhooks) — through the binary, a
// receiver registered before a restart is listed after it, because the
// registry keeps receivers in its metadata store; a start that finds
// PODIUM_WEBHOOK_STORE_PATH set logs that the file's receivers are not
// registered and lists none of them.
func TestWebhookStore_ReceiversSurviveARestart(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	first := startWebhookAdminServer(t, "", withHome(home), withAllowedHost("127.0.0.1"))
	rec := registerWebhook(t, first, "https://127.0.0.1:9/hook", "restart-secret", "layer.ingested")
	stopProc(first.cmd)

	legacy := filepath.Join(t.TempDir(), "webhooks.json")
	if err := os.WriteFile(legacy, []byte(`[{"ID":"wh-legacy","TenantID":"default","URL":"https://hooks.acme.com/x","Secret":"s"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	second := startWebhookAdminServer(t, "", withHome(home), withAllowedHost("127.0.0.1"), withEnv("PODIUM_WEBHOOK_STORE_PATH="+legacy))
	got := listWebhooks(t, second)
	if len(got) != 1 || got[0].ID != rec.ID {
		t.Fatalf("receivers after the restart = %+v, want %s alone", got, rec.ID)
	}
	if want := "PODIUM_WEBHOOK_STORE_PATH is set, but the registry keeps webhook receivers in its metadata store"; !strings.Contains(second.log(), want) {
		t.Errorf("no store-path warning in the log:\n%s", second.log())
	}
}

// Spec: §13.12 (Webhooks) — a PODIUM_WEBHOOK_ATTEMPT_TIMEOUT or
// PODIUM_WEBHOOK_POLL_INTERVAL that does not parse or is not above zero
// refuses startup with config.invalid naming the variable.
func TestWebhookStore_RefusesBadDurations(t *testing.T) {
	t.Parallel()
	for _, kv := range []string{"PODIUM_WEBHOOK_ATTEMPT_TIMEOUT=0s", "PODIUM_WEBHOOK_ATTEMPT_TIMEOUT=soon", "PODIUM_WEBHOOK_POLL_INTERVAL=-1s"} {
		name := strings.SplitN(kv, "=", 2)[0]
		out := runPodium(t, "", []string{"HOME=" + t.TempDir(), kv}, "serve", "--standalone")
		combined := out.Stderr + out.Stdout
		if out.Exit == 0 || !strings.Contains(combined, "config.invalid: "+name) {
			t.Errorf("serve with %s: exit=%d\n%s", kv, out.Exit, combined)
		}
	}
}

// Spec: §7.3.2 (Event records, Per-receiver debounce window) — through the
// binary, a registry killed while a debounce window is open leaves the
// window in the store, and the next start delivers its batch at the close
// time, once.
func TestWebhookStore_KilledRegistryWindowIsDeliveredAfterRestart(t *testing.T) {
	t.Parallel()
	requireSubprocessTLSTrust(t)
	const secret = "window-after-kill"
	sink := newNotificationSink(t, withSinkTLS(), withSinkSecret(secret))
	home := t.TempDir()
	first := startWebhookAdminServer(t, "", withHome(home), withSink(t, sink))
	registerWebhookDebounced(t, first, sink.URL(), secret, "4s", "layer.ingested")
	publishProbe(t, first, "window-layer", "1.0.0")
	if err := first.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-first.exited
	if sink.count() != 0 {
		t.Fatalf("a delivery reached the receiver before its window closed: %+v", sink.all())
	}
	second := startWebhookAdminServer(t, "", withHome(home), withSink(t, sink))
	if !sink.waitForDelivery(1, 15*time.Second) {
		t.Fatalf("the window was not delivered after the restart\nserver log:\n%s", second.log())
	}
	time.Sleep(time.Second)
	batches := 0
	for _, d := range sink.all() {
		if d.Body["event"] == "batch" {
			batches++
		}
	}
	if batches != 1 || sink.count() != 1 {
		t.Errorf("deliveries after the restart = %+v, want one batch", sink.all())
	}
}
