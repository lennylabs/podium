package e2e

// End-to-end tests for docs/deployment/operations/outbound-webhooks.md (D-webhook-signature-verification).
//
// The "Verify a delivery" section publishes a Python receiver function and an
// OpenSSL command that compute X-Podium-Signature-384. These tests take a
// delivery the §7.3.2 worker makes to a recording receiver, run the page's
// blocks as published against its body and secret, and compare their result
// with the header the delivery carried.
//
// Spec: §7.3.2 (Delivery guarantee).

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/webhook"
)

const outboundWebhooksPage = "docs/deployment/operations/outbound-webhooks.md"

// recordedDeliveryHeaders makes one outbound delivery under secret and
// returns its body and its X-Podium-Signature-384 value.
func recordedDeliveryHeaders(t *testing.T, secret string) ([]byte, string) {
	t.Helper()
	type got struct {
		body []byte
		sig  string
	}
	ch := make(chan got, 1)
	recv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := new(bytes.Buffer)
		_, _ = b.ReadFrom(r.Body)
		select {
		case ch <- got{b.Bytes(), r.Header.Get(webhook.Signature384Header)}:
		default:
		}
	}))
	t.Cleanup(recv.Close)
	st := store.NewMemory()
	if err := st.CreateWebhookReceiver(context.Background(), store.WebhookReceiver{ID: "r1", TenantID: "default", URL: recv.URL, Secret: secret}); err != nil {
		t.Fatal(err)
	}
	worker := &webhook.Worker{Store: st}
	srv := server.New(apiInProcCore(t), server.WithWebhooks(worker))
	scope := core.EventScope{TenantID: "default", Layers: []string{"L"}}
	data := map[string]any{"layer": "L"}
	ev, ok := srv.WebhookEvent(context.Background(), scope, "layer.ingested", data)
	if !ok {
		t.Fatal("WebhookEvent declined the event")
	}
	if err := st.RecordWebhookEvents(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	worker.Pass(context.Background())
	select {
	case g := <-ch:
		if !strings.HasPrefix(g.sig, "sha384=") {
			t.Fatalf("X-Podium-Signature-384 = %q, want a sha384= value", g.sig)
		}
		return g.body, g.sig
	case <-time.After(5 * time.Second):
		t.Fatal("no outbound webhook delivery within deadline")
	}
	return nil, ""
}

// verifySectionBlock returns the first fenced block of lang in the page's
// "Verify a delivery" section.
func verifySectionBlock(t *testing.T, lang string) string {
	t.Helper()
	page := readFile(t, filepath.Join(repoRoot(t), outboundWebhooksPage))
	_, section, ok := strings.Cut(page, "\n### Verify a delivery\n")
	if !ok {
		t.Fatalf("%s has no Verify a delivery section", outboundWebhooksPage)
	}
	section, _, _ = strings.Cut(section, "\n### ")
	_, block, ok := strings.Cut(section, "```"+lang+"\n")
	if !ok {
		t.Fatalf("the Verify a delivery section has no %s block", lang)
	}
	block, _, _ = strings.Cut(block, "```\n")
	return block
}

// Spec: §7.3.2 (Delivery guarantee) — the page's OpenSSL command prints the
// X-Podium-Signature-384 value of a delivery from its saved body and the
// receiver's secret.
func TestWebhookSignatureVerification_OpenSSLCommand(t *testing.T) {
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("openssl is not installed")
	}
	const secret = "acme-receiver-secret"
	body, sig := recordedDeliveryHeaders(t, secret)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "body.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	res := runDocBlock(t, []string{"SECRET=" + secret}, "cd "+dir+"\n"+verifySectionBlock(t, "bash"))
	if res.Exit != 0 {
		t.Fatalf("documented command exit %d\nstderr: %s", res.Exit, res.Stderr)
	}
	if got := strings.TrimSpace(res.Stdout); got != sig {
		t.Errorf("documented command printed %q, want the delivery's header %q", got, sig)
	}
}

// Spec: §7.3.2 (Delivery guarantee) — the page's Python receiver function
// accepts a delivery's body under its X-Podium-Signature-384 value and the
// receiver's secret, and refuses it under another secret.
func TestWebhookSignatureVerification_PythonReceiver(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not installed")
	}
	const secret = "acme-receiver-secret"
	body, sig := recordedDeliveryHeaders(t, secret)
	dir := t.TempDir()
	bodyPath := filepath.Join(dir, "body.json")
	if err := os.WriteFile(bodyPath, body, 0o600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "receiver.py")
	check := verifySectionBlock(t, "python") + `
import sys
body = open(sys.argv[1], "rb").read()
print(verified(body, sys.argv[2], sys.argv[3]), verified(body, sys.argv[2], "wrong"))
`
	if err := os.WriteFile(script, []byte(check), 0o600); err != nil {
		t.Fatal(err)
	}
	res := runBin(t, "python3", dir, nil, nil, 90*time.Second, "-I", script, bodyPath, sig, secret)
	if res.Exit != 0 {
		t.Fatalf("documented function exit %d\nstderr: %s", res.Exit, res.Stderr)
	}
	if got := strings.TrimSpace(res.Stdout); got != "True False" {
		t.Errorf("verified(right secret), verified(wrong secret) = %q, want \"True False\"", got)
	}
}
