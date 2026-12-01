package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"
)

// idTokenWith returns an unsigned ID token whose payload is the given JSON.
// decodeIdentity reads the payload alone, so the header and signature are
// placeholders.
func idTokenWith(payload string) string {
	return "header." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".sig"
}

// Spec: §7.7, §6.3.1 — `podium login` reads the groups claim in the forms the
// registry reads: a single-string claim is one group and is not split, an
// array element that is not a string is left out, and a value the registry
// drops (empty, or holding a control character) is not printed. A claim of an
// unreadable type leaves that field out and keeps the rest of the line.
func TestDecodeIdentity_ReadsGroupsAsTheRegistryDoes(t *testing.T) {
	cases := []struct {
		name    string
		payload string
		want    string
	}{
		{"single string", `{"sub":"alice","groups":"engineering"}`, "sub=alice groups=engineering"},
		{"single string with separator", `{"sub":"alice","groups":"eng,finance"}`, "sub=alice groups=eng,finance"},
		{"array", `{"sub":"alice","groups":["engineering","finance"]}`, "sub=alice groups=engineering,finance"},
		{"array with a non-string element", `{"sub":"alice","groups":["engineering",7,null,"finance"]}`, "sub=alice groups=engineering,finance"},
		{"array with dropped values", `{"sub":"alice","groups":["","engineering","bad\u0007name"]}`, "sub=alice groups=engineering"},
		{"control character string", `{"sub":"alice","groups":"bad\u001bname"}`, "sub=alice"},
		{"number", `{"sub":"alice","groups":7}`, "sub=alice"},
		{"object", `{"sub":"alice","groups":{"a":"b"}}`, "sub=alice"},
		{"non-string email", `{"sub":"alice","email":7,"groups":"engineering"}`, "sub=alice groups=engineering"},
		{"non-string sub", `{"sub":7,"groups":"engineering"}`, "groups=engineering"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := decodeIdentity(idTokenWith(tc.payload)); got != tc.want {
				t.Errorf("decodeIdentity = %q, want %q", got, tc.want)
			}
		})
	}
	// A payload that is not a JSON object carries no claims to print.
	if got := decodeIdentity(idTokenWith(`["alice"]`)); got != "" {
		t.Errorf("decodeIdentity(array payload) = %q, want empty", got)
	}
}

// Spec: §7.7 — a completed device-code login prints the identity decoded from
// the ID token, including a groups claim the IdP emits as a single string for
// a caller in exactly one group. The keychain is go-keyring's in-memory mock,
// so the test writes no token to the OS keychain.
func TestLoginCmd_PrintsSingleStringGroupsClaim(t *testing.T) {
	keyring.MockInit()
	idToken := idTokenWith(`{"sub":"alice","email":"alice@acme.com","email_verified":true,"groups":"engineering"}`)

	mux := http.NewServeMux()
	mux.HandleFunc("/device", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"device_code":      "dc-123",
			"user_code":        "WXYZ-1234",
			"verification_uri": "https://idp.acme.com/activate",
			"expires_in":       600,
			"interval":         1,
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "at-alice",
			"token_type":   "Bearer",
			"id_token":     idToken,
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	for _, k := range []string{
		"PODIUM_REGISTRY", "PODIUM_OAUTH_AUTHORIZATION_ENDPOINT",
		"PODIUM_OAUTH_TOKEN_URL", "PODIUM_OAUTH_AUDIENCE",
	} {
		t.Setenv(k, "")
	}
	t.Setenv("PODIUM_TOKEN_KEYCHAIN_NAME", "podium-login-groups-test")

	var code int
	out := captureStderr(t, func() {
		code = loginCmd([]string{
			"--registry", "https://podium.acme.com",
			"--issuer", srv.URL + "/device",
			"--token-url", srv.URL + "/token",
			"--no-browser",
		})
	})
	if code != 0 {
		t.Fatalf("login exit code = %d, want 0; stderr:\n%s", code, out)
	}
	want := "Logged in as: sub=alice email=alice@acme.com groups=engineering"
	if !strings.Contains(out, want) {
		t.Errorf("stderr does not carry %q:\n%s", want, out)
	}
}
