package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/version"
)

// Spec: §4.7.10 (Delivery signature envelope), §11 (Record version 4 tests)
// — podium verify <artifact> with a key set that holds an Ed25519 key and
// an ML-DSA-87 key accepts a version 4 record under its ML-DSA-87 envelope,
// and refuses with materialize.signature_invalid and status 1 one whose
// envelope carries an Ed25519 signature over the same delivery hash, which
// the set's Ed25519 key would verify.
func TestVerifyCmd_RefusesAnEd25519Version4Envelope(t *testing.T) {
	hermeticNoKeyHome(t)
	ed, err := sign.GenerateKey(sign.AlgorithmEd25519)
	if err != nil {
		t.Fatal(err)
	}
	ml, err := sign.GenerateKey(sign.AlgorithmMLDSA87)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PODIUM_SIGNATURE_VERIFY_KEY", base64.StdEncoding.EncodeToString(ed.Public())+","+base64.StdEncoding.EncodeToString(ml.Public()))
	t.Setenv("PODIUM_VERIFY_SIGNATURES", "always")
	for _, c := range []struct {
		name   string
		key    sign.PrivateKey
		want   int
		stdout string
	}{
		{"ML-DSA-87 envelope", ml, 0, "request binding: ok"},
		{"Ed25519 envelope", ed, 1, "materialize.signature_invalid"},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				resp := testharness.SealDelivery(map[string]any{
					"id": "finance/pay", "type": "agent", "version": "1.0.0", "layer": "team-finance",
					"delivery_record": version.DeliveryRecordV4,
					"content_hash":    "sha256:" + strings.Repeat("a", 64),
					"content_digest":  "sha384:" + strings.Repeat("b", 96),
					"frontmatter":     "---\ntype: agent\nversion: 1.0.0\n---\nbody\n", "manifest_body": "body\n",
				})
				sig, err := sign.RegistryManagedKey{PrivateKey: c.key, Context: sign.ContextDelivery}.Sign(context.Background(), resp["delivery_hash"].(string))
				if err != nil {
					t.Error(err)
				}
				resp["delivery_signature"] = sig
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(resp)
			}))
			t.Cleanup(srv.Close)
			var code int
			var stdout string
			stderr := captureStderr(t, func() {
				stdout = captureStdout(t, func() { code = verifyCmd([]string{"--registry", srv.URL, "finance/pay"}) })
			})
			if code != c.want || !strings.Contains(stdout+stderr, c.stdout) {
				t.Errorf("verify = %d, stdout %q, stderr %q; want %d and %q", code, stdout, stderr, c.want, c.stdout)
			}
		})
	}
}
