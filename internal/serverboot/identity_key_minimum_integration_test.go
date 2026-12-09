package serverboot

// Integration coverage for the identity key minimum and ML-DSA-87 identity
// keys (§6.3.2 Runtime key algorithms, §6.3.3 Identity key minimum): the
// production verifiers behind a real registry server, driven over HTTP.

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha512"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/lennylabs/podium/pkg/identity"
)

func b64url(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// pemOf returns the PKIX PEM block of a public key.
func pemOf(t *testing.T, pub any) string {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

// signKID signs claims under method with kid in the header.
func signKID(t *testing.T, method jwt.SigningMethod, kid string, key any, claims jwt.MapClaims) string {
	t.Helper()
	tok := jwt.NewWithClaims(method, claims)
	if kid != "" {
		tok.Header["kid"] = kid
	}
	s, err := tok.SignedString(key)
	if err != nil {
		t.Fatalf("sign %s: %v", method.Alg(), err)
	}
	return s
}

// Spec: §6.3.3 (Identity key minimum) — an oidc-jwt registry whose issuer
// publishes an AKP ML-DSA-87 key and an RSA key below 2048 bits admits the
// ML-DSA-87 token, refuses the token signed by the skipped RSA key, and
// refuses an ES384 token signed by a P-256 key with auth.untrusted_token.
func TestIdentityKeyMinimum_OIDCJWTOverHTTP(t *testing.T) {
	t.Parallel()
	pq, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		t.Fatal(err)
	}
	weak, _ := rsa.GenerateKey(rand.Reader, 1024)
	p256, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ecRaw, _ := p256.PublicKey.Bytes()
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": "http://" + r.Host, "jwks_uri": "http://" + r.Host + "/jwks"})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{
			{"kty": "AKP", "kid": "pq", "alg": "ML-DSA-87", "pub": b64url(pq.PublicKey().Bytes())},
			{"kty": "RSA", "kid": "weak", "n": b64url(weak.N.Bytes()), "e": b64url(big.NewInt(int64(weak.E)).Bytes())},
			{"kty": "EC", "kid": "ec", "crv": "P-256", "x": b64url(ecRaw[1:33]), "y": b64url(ecRaw[33:])},
		}})
	})
	idp := httptest.NewServer(mux)
	t.Cleanup(idp.Close)

	verifier := identity.NewOIDCVerifier(idp.URL, gwAudiences, 0)
	if err := verifier.Prime(); err != nil {
		t.Fatalf("Prime: %v", err)
	}
	ts := gatewayServer(t, oidcJWTVerifier(verifier, "", nil, false))
	claims := gwClaims(idp.URL, "alice@acme.com", []string{"engineering"})

	if st, body := loadArtifact(t, ts.URL, "eng/secret", bearer(signKID(t, identity.SigningMethodMLDSA87, "pq", pq, claims))); st != 200 {
		t.Errorf("ML-DSA-87 token = %d, want 200\nbody: %s", st, body)
	}
	for name, tok := range map[string]string{
		"RSA-1024 key": signKID(t, jwt.SigningMethodRS256, "weak", weak, claims),
		"ES384 on P-256": func() string {
			tok := jwt.NewWithClaims(jwt.SigningMethodES384, claims)
			tok.Header["kid"] = "ec"
			input, _ := tok.SigningString()
			digest := sha512.Sum384([]byte(input))
			r, s, err := ecdsa.Sign(rand.Reader, p256, digest[:])
			if err != nil {
				t.Fatal(err)
			}
			sig := make([]byte, 96)
			r.FillBytes(sig[:48])
			s.FillBytes(sig[48:])
			return input + "." + b64url(sig)
		}(),
	} {
		st, body := loadArtifact(t, ts.URL, "eng/secret", bearer(tok))
		var env struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(body, &env)
		if st != 401 || env.Code != "auth.untrusted_token" {
			t.Errorf("%s: status %d code %q, want 401 auth.untrusted_token\nbody: %s", name, st, env.Code, body)
		}
	}
}

// Spec: §6.3.2 (Runtime key algorithms) — a keys file with an ML-DSA-87
// record loads, and the injected-session-token verifier built from it admits
// a token the runtime signs with ML-DSA-87.
func TestIdentityKeyMinimum_MLDSA87RuntimeKeyOverHTTP(t *testing.T) {
	t.Parallel()
	pq, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "runtime-keys.json")
	body, _ := json.Marshal([]map[string]string{{"issuer": "pq-runtime", "algorithm": "ML-DSA-87", "public_key_pem": pemOf(t, pq.PublicKey())}})
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	keys, err := loadRuntimeKeys(path)
	if err != nil {
		t.Fatalf("loadRuntimeKeys: %v", err)
	}
	ts := gatewayServer(t, injectedTokenVerifier(keys, gwAudiences, nil))
	tok := signKID(t, identity.SigningMethodMLDSA87, "", pq, jwt.MapClaims{
		"iss": "pq-runtime", "act": "pq-runtime", "aud": gwAudience, "sub": "alice",
		"groups": []any{"engineering"}, "exp": time.Now().Add(5 * time.Minute).Unix(),
	})
	if st, body := loadArtifact(t, ts.URL, "eng/secret", bearer(tok)); st != 200 {
		t.Errorf("ML-DSA-87 runtime token = %d, want 200\nbody: %s", st, body)
	}
}

// Spec: §6.3.2 (Runtime key algorithms), §13.12 (PODIUM_RUNTIME_KEYS_PATH) —
// a record below the minimum refuses the start with
// config.runtime_keys_unavailable, and the message names the record's
// issuer, the reason, and the remedy.
// Matrix: §6.10 (config.runtime_keys_unavailable)
func TestLoadRuntimeKeys_RecordBelowMinimum(t *testing.T) {
	t.Parallel()
	weak, _ := rsa.GenerateKey(rand.Reader, 1024)
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	for name, rec := range map[string]map[string]string{
		"RSA-1024":       {"issuer": "legacy-runtime", "algorithm": "RS256", "public_key_pem": pemOf(t, &weak.PublicKey)},
		"ES256 on P-384": {"issuer": "legacy-runtime", "algorithm": "ES256", "public_key_pem": pemOf(t, &p384.PublicKey)},
		"lowercase alg":  {"issuer": "legacy-runtime", "algorithm": "es384", "public_key_pem": pemOf(t, &p384.PublicKey)},
	} {
		path := filepath.Join(t.TempDir(), "runtime-keys.json")
		body, _ := json.Marshal([]map[string]string{rec})
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := loadRuntimeKeys(path)
		if err == nil {
			t.Errorf("%s: loadRuntimeKeys = nil, want a refusal", name)
			continue
		}
		msg := err.Error()
		for _, want := range []string{"config.runtime_keys_unavailable", `"legacy-runtime"`, "breaks the runtime key rule", "or remove the record"} {
			if !strings.Contains(msg, want) {
				t.Errorf("%s: message %q lacks %q", name, msg, want)
			}
		}
	}
}
