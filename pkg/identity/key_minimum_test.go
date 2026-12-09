package identity

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha512"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// testKeys holds one key of each kind the identity key minimum tests use.
// RSA and ML-DSA generation is slow enough that the tests share one set.
type testKeys struct {
	rsa2048 *rsa.PrivateKey
	rsa3072 *rsa.PrivateKey
	rsa1024 *rsa.PrivateKey
	p256    *ecdsa.PrivateKey
	p384    *ecdsa.PrivateKey
	p521    *ecdsa.PrivateKey
	ed      ed25519.PublicKey
	mldsa87 *mldsa.PrivateKey
	mldsa65 *mldsa.PrivateKey
}

var (
	sharedKeysOnce sync.Once
	sharedKeys     testKeys
)

func sharedTestKeys(t *testing.T) testKeys {
	t.Helper()
	sharedKeysOnce.Do(func() {
		must := func(err error) {
			if err != nil {
				panic(err)
			}
		}
		var err error
		sharedKeys.rsa2048, err = rsa.GenerateKey(rand.Reader, 2048)
		must(err)
		sharedKeys.rsa3072, err = rsa.GenerateKey(rand.Reader, 3072)
		must(err)
		// Go refuses to generate an RSA key below 1024 bits, and 1024 is
		// below the identity minimum.
		sharedKeys.rsa1024, err = rsa.GenerateKey(rand.Reader, 1024)
		must(err)
		sharedKeys.p256, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		must(err)
		sharedKeys.p384, err = ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
		must(err)
		sharedKeys.p521, err = ecdsa.GenerateKey(elliptic.P521(), rand.Reader)
		must(err)
		sharedKeys.ed, _, err = ed25519.GenerateKey(rand.Reader)
		must(err)
		sharedKeys.mldsa87, err = mldsa.GenerateKey(mldsa.MLDSA87())
		must(err)
		sharedKeys.mldsa65, err = mldsa.GenerateKey(mldsa.MLDSA65())
		must(err)
	})
	return sharedKeys
}

// Spec: §6.3.2 (Runtime key algorithms), §6.3.3 (Identity key minimum) —
// each algorithm takes one kind of key: RSA of at least 2048 bits, the curve
// of the ES algorithm, Ed25519, or an ML-DSA-87 key. A key of the right type
// that breaks the minimum wraps ErrKeyBelowMinimum, and a key of the wrong
// type or an unknown algorithm wraps ErrUnsupportedKey.
func TestCheckKeyMinimum(t *testing.T) {
	t.Parallel()
	k := sharedTestKeys(t)
	for _, tc := range []struct {
		alg  string
		key  any
		want error
	}{
		{"RS256", &k.rsa2048.PublicKey, nil},
		{"RS384", &k.rsa3072.PublicKey, nil},
		{"RS512", &k.rsa2048.PublicKey, nil},
		{"RS256", &k.rsa1024.PublicKey, ErrKeyBelowMinimum},
		{"RS256", &k.p256.PublicKey, ErrUnsupportedKey},
		{"ES256", &k.p256.PublicKey, nil},
		{"ES384", &k.p384.PublicKey, nil},
		{"ES512", &k.p521.PublicKey, nil},
		{"ES256", &k.p384.PublicKey, ErrKeyBelowMinimum},
		{"ES384", &k.p256.PublicKey, ErrKeyBelowMinimum},
		{"ES512", &k.p384.PublicKey, ErrKeyBelowMinimum},
		{"ES384", &k.rsa2048.PublicKey, ErrUnsupportedKey},
		{"EdDSA", k.ed, nil},
		{"EdDSA", &k.p256.PublicKey, ErrUnsupportedKey},
		{"ML-DSA-87", k.mldsa87.PublicKey(), nil},
		{"ML-DSA-87", k.mldsa65.PublicKey(), ErrKeyBelowMinimum},
		{"ML-DSA-87", k.ed, ErrUnsupportedKey},
		{"rs256", &k.rsa2048.PublicKey, ErrUnsupportedKey},
		{"PS256", &k.rsa2048.PublicKey, ErrUnsupportedKey},
	} {
		err := CheckKeyMinimum(tc.alg, tc.key)
		if tc.want == nil && err != nil {
			t.Errorf("CheckKeyMinimum(%s, %s) = %v, want nil", tc.alg, keyTypeName(tc.key), err)
		}
		if tc.want != nil && !errors.Is(err, tc.want) {
			t.Errorf("CheckKeyMinimum(%s, %s) = %v, want %v", tc.alg, keyTypeName(tc.key), err, tc.want)
		}
	}
	if err := CheckKeyMinimum("RS256", &k.rsa1024.PublicKey); err == nil || !strings.Contains(err.Error(), "1024 bits, want at least 2048") {
		t.Errorf("RSA-1024 reason = %v, want the size", err)
	}
	if err := CheckKeyMinimum("ES384", &k.p256.PublicKey); err == nil || !strings.Contains(err.Error(), "ES384 needs a P-384 key, got a P-256 key") {
		t.Errorf("curve reason = %v, want both curves", err)
	}
	if err := CheckKeyMinimum("ES512", &k.p256.PublicKey); err == nil || !strings.Contains(err.Error(), "P-521") {
		t.Errorf("ES512 reason = %v, want P-521", err)
	}
}

// TestKeyMessageHelpers covers the name helpers on inputs no supported key
// produces.
func TestKeyMessageHelpers(t *testing.T) {
	t.Parallel()
	if got := curveName(nil); got != "unknown-curve" {
		t.Errorf("curveName(nil) = %q", got)
	}
	if got := curveAlgorithm(elliptic.P224()); got != "" {
		t.Errorf("curveAlgorithm(P-224) = %q, want none", got)
	}
	if got := keyTypeName("x"); got != "string" {
		t.Errorf("keyTypeName(string) = %q", got)
	}
	if got := keyTypeName(sharedTestKeys(t).mldsa65.PublicKey()); got != "an ML-DSA-65 key" {
		t.Errorf("keyTypeName(ML-DSA-65) = %q", got)
	}
}

// TestClassifyJWSKey pins the CNSA classes the cnsa2 profile reads: ML-DSA-87
// is CNSA 2.0; ES384 over P-384 and RS384 or RS512 over RSA of at least 3072
// bits are CNSA 1.0; everything else, RS256 at any size included, is neither.
func TestClassifyJWSKey(t *testing.T) {
	t.Parallel()
	k := sharedTestKeys(t)
	for _, tc := range []struct {
		alg  string
		key  any
		want KeyClass
	}{
		{"ML-DSA-87", k.mldsa87.PublicKey(), KeyClassCNSA2},
		{"ML-DSA-87", k.mldsa65.PublicKey(), KeyClassNone},
		{"ES384", &k.p384.PublicKey, KeyClassCNSA1},
		{"ES384", &k.p256.PublicKey, KeyClassNone},
		{"RS384", &k.rsa3072.PublicKey, KeyClassCNSA1},
		{"RS512", &k.rsa3072.PublicKey, KeyClassCNSA1},
		{"RS384", &k.rsa2048.PublicKey, KeyClassNone},
		{"RS256", &k.rsa3072.PublicKey, KeyClassNone},
		{"ES256", &k.p256.PublicKey, KeyClassNone},
		{"ES512", &k.p521.PublicKey, KeyClassNone},
		{"EdDSA", k.ed, KeyClassNone},
	} {
		if got := ClassifyJWSKey(tc.alg, tc.key); got != tc.want {
			t.Errorf("ClassifyJWSKey(%s, %s) = %d, want %d", tc.alg, keyTypeName(tc.key), got, tc.want)
		}
	}
}

// Spec: §6.3.2, §6.3.3 — an ML-DSA-87 JWS signature is the FIPS 204
// signature over the signing input with the empty context string.
func TestSigningMethodMLDSA87(t *testing.T) {
	t.Parallel()
	k := sharedTestKeys(t)
	m := jwt.GetSigningMethod("ML-DSA-87")
	if m == nil || m.Alg() != AlgMLDSA87 {
		t.Fatalf("ML-DSA-87 is not registered with golang-jwt: %v", m)
	}
	const input = "header.payload"
	sig, err := m.Sign(input, k.mldsa87)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	if len(sig) != mldsa.MLDSA87SignatureSize {
		t.Errorf("signature is %d bytes, want %d", len(sig), mldsa.MLDSA87SignatureSize)
	}
	if err := m.Verify(input, sig, k.mldsa87.PublicKey()); err != nil {
		t.Errorf("Verify: %v", err)
	}
	if err := m.Verify(input+"x", sig, k.mldsa87.PublicKey()); !errors.Is(err, errMLDSAVerification) {
		t.Errorf("Verify of another input = %v, want a signature failure", err)
	}
	// A signature made under a non-empty context does not verify, because
	// JOSE fixes the empty context.
	ctxSig, err := k.mldsa87.Sign(nil, []byte(input), &mldsa.Options{Context: "podium/artifact/v1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Verify(input, ctxSig, k.mldsa87.PublicKey()); !errors.Is(err, errMLDSAVerification) {
		t.Errorf("Verify of a context signature = %v, want a signature failure", err)
	}
	if err := m.Verify(input, sig, &k.rsa2048.PublicKey); !errors.Is(err, jwt.ErrInvalidKeyType) {
		t.Errorf("Verify under RSA = %v, want ErrInvalidKeyType", err)
	}
	if err := m.Verify(input, sig, k.mldsa65.PublicKey()); !errors.Is(err, jwt.ErrInvalidKeyType) {
		t.Errorf("Verify under ML-DSA-65 = %v, want ErrInvalidKeyType", err)
	}
	if _, err := m.Sign(input, k.rsa2048); !errors.Is(err, jwt.ErrInvalidKeyType) {
		t.Errorf("Sign with RSA = %v, want ErrInvalidKeyType", err)
	}
	if _, err := m.Sign(input, k.mldsa65); !errors.Is(err, jwt.ErrInvalidKeyType) {
		t.Errorf("Sign with ML-DSA-65 = %v, want ErrInvalidKeyType", err)
	}
}

// Spec: §6.3.3 (Identity key minimum) — an AKP key is used only when its
// required alg is ML-DSA-87 and pub decodes to a 2592-byte ML-DSA-87 key, and
// an RSA key below 2048 bits is below the minimum.
func TestJWK_PublicKey_AKPAndRSAMinimum(t *testing.T) {
	t.Parallel()
	k := sharedTestKeys(t)
	pub := b64u(k.mldsa87.PublicKey().Bytes())
	got, err := jwk{Kty: "AKP", Alg: "ML-DSA-87", Pub: pub}.publicKey()
	if err != nil {
		t.Fatalf("AKP ML-DSA-87: %v", err)
	}
	if mk, ok := got.(*mldsa.PublicKey); !ok || !mk.Equal(k.mldsa87.PublicKey()) {
		t.Errorf("AKP key = %T, want the ML-DSA-87 key", got)
	}
	for name, bad := range map[string]jwk{
		"missing alg":  {Kty: "AKP", Pub: pub},
		"ML-DSA-65":    {Kty: "AKP", Alg: "ML-DSA-65", Pub: b64u(k.mldsa65.PublicKey().Bytes())},
		"bad base64":   {Kty: "AKP", Alg: "ML-DSA-87", Pub: "!!!"},
		"short pub":    {Kty: "AKP", Alg: "ML-DSA-87", Pub: b64u(k.mldsa65.PublicKey().Bytes())},
		"wrong family": {Kty: "AKP", Alg: "RS256", Pub: pub},
	} {
		if _, err := bad.publicKey(); err == nil {
			t.Errorf("%s: publicKey() = nil error, want a refusal", name)
		}
	}
	weak := jwk{Kty: "RSA", N: b64u(k.rsa1024.N.Bytes()), E: b64u(big.NewInt(int64(k.rsa1024.E)).Bytes())}
	if _, err := weak.publicKey(); !errors.Is(err, ErrKeyBelowMinimum) {
		t.Errorf("RSA-1024 JWK = %v, want ErrKeyBelowMinimum", err)
	}
}

// keySetIdP serves a discovery document and a JWKS whose body the test sets.
type keySetIdP struct {
	srv  *httptest.Server
	mu   sync.Mutex
	jwks []map[string]any
}

func newKeySetIdP(t *testing.T, jwks ...map[string]any) *keySetIdP {
	t.Helper()
	idp := &keySetIdP{jwks: jwks}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": "http://" + r.Host, "jwks_uri": "http://" + r.Host + "/jwks"})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		idp.mu.Lock()
		defer idp.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": idp.jwks})
	})
	idp.srv = httptest.NewServer(mux)
	t.Cleanup(idp.srv.Close)
	return idp
}

func rsaJWK(kid string, k *rsa.PrivateKey) map[string]any {
	return map[string]any{"kty": "RSA", "kid": kid, "n": b64u(k.N.Bytes()), "e": b64u(big.NewInt(int64(k.E)).Bytes())}
}

func ecJWK(t *testing.T, kid, crv string, k *ecdsa.PrivateKey) map[string]any {
	x, y := ecCoords(t, &k.PublicKey)
	return map[string]any{"kty": "EC", "kid": kid, "crv": crv, "x": x, "y": y}
}

func akpJWK(kid string, k *mldsa.PrivateKey) map[string]any {
	return map[string]any{"kty": "AKP", "kid": kid, "alg": "ML-DSA-87", "pub": b64u(k.PublicKey().Bytes())}
}

// signToken signs claims under method with kid in the header.
func signToken(t *testing.T, method jwt.SigningMethod, kid string, key any, claims jwt.MapClaims) string {
	t.Helper()
	tok := jwt.NewWithClaims(method, claims)
	tok.Header["kid"] = kid
	s, err := tok.SignedString(key)
	if err != nil {
		t.Fatalf("sign %s: %v", method.Alg(), err)
	}
	return s
}

// forgeES384WithP256 builds an ES384-labelled token signed by a P-256 key:
// the SHA-384 digest is signed with the P-256 key, which truncates it to the
// curve's size, and r and s are left-padded to the 48 bytes ES384 expects.
// golang-jwt checks only that length, so without the curve binding the token
// verifies under the P-256 key.
func forgeES384WithP256(t *testing.T, kid string, key *ecdsa.PrivateKey, claims jwt.MapClaims) string {
	t.Helper()
	tok := jwt.NewWithClaims(jwt.SigningMethodES384, claims)
	tok.Header["kid"] = kid
	input, err := tok.SigningString()
	if err != nil {
		t.Fatal(err)
	}
	digest := sha512.Sum384([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	sig := make([]byte, 96)
	r.FillBytes(sig[:48])
	s.FillBytes(sig[48:])
	if err := jwt.SigningMethodES384.Verify(input, sig, &key.PublicKey); err != nil {
		t.Fatalf("the forged signature does not verify without the binding, so the test proves nothing: %v", err)
	}
	return input + "." + b64u(sig)
}

// Spec: §6.3.3 (Identity key minimum) — the oidc-jwt verifier accepts an
// ML-DSA-87 token under an AKP key, verifies an EC key only under its curve's
// algorithm, skips an RSA key below 2048 bits, and logs that key's kid once
// for the life of the process.
func TestOIDCVerifier_IdentityKeyMinimum(t *testing.T) {
	t.Parallel()
	k := sharedTestKeys(t)
	idp := newKeySetIdP(t,
		rsaJWK("weak", k.rsa1024),
		rsaJWK("rsa", k.rsa2048),
		ecJWK(t, "ec256", "P-256", k.p256),
		akpJWK("pq", k.mldsa87),
	)
	var mu sync.Mutex
	var lines []string
	v := NewOIDCVerifier(idp.srv.URL, testAudiences, time.Hour)
	v.logf = func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, fmt.Sprintf(format, args...))
	}
	if err := v.Prime(); err != nil {
		t.Fatalf("Prime: %v", err)
	}
	claims := validClaims(idp.srv.URL, testAudience)

	if id, err := v.Verify(signToken(t, SigningMethodMLDSA87, "pq", k.mldsa87, claims)); err != nil || id.Sub != "alice@acme.com" {
		t.Errorf("ML-DSA-87 token: id=%+v err=%v, want alice", id, err)
	}
	if _, err := v.Verify(signToken(t, jwt.SigningMethodES256, "ec256", k.p256, claims)); err != nil {
		t.Errorf("ES256 token under P-256: %v", err)
	}
	if _, err := v.Verify(forgeES384WithP256(t, "ec256", k.p256, claims)); !errors.Is(err, ErrUntrustedToken) || !strings.Contains(err.Error(), "does not match the P-256 key") {
		t.Errorf("ES384 token under a P-256 key = %v, want auth.untrusted_token naming the curve", err)
	}
	if _, err := v.Verify(signToken(t, jwt.SigningMethodRS256, "pq", k.rsa2048, claims)); !errors.Is(err, ErrUntrustedToken) {
		t.Errorf("RS256 token against the AKP key = %v, want auth.untrusted_token", err)
	}
	if _, err := v.Verify(signToken(t, jwt.SigningMethodRS256, "weak", k.rsa1024, claims)); !errors.Is(err, ErrUntrustedToken) {
		t.Errorf("token under the skipped RSA-1024 key = %v, want auth.untrusted_token", err)
	}

	// A second fetch of the same set logs nothing new.
	if err := v.refresh(); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	// Spec: §6.3.3 — the P-256 key draws a warning on its first fetch.
	if len(lines) != 2 || !strings.Contains(lines[0], `kid="weak"`) || !strings.Contains(lines[0], "1024 bits") ||
		!strings.Contains(lines[1], `warning: oidc-jwt: JWKS key kid="ec256"`) || !strings.Contains(lines[1], "P-256") {
		t.Errorf("log lines = %q, want the kid weak line with its size and the ec256 warning", lines)
	}
}

// Spec: §6.3.3 (Identity key minimum) — a key set in which no key is usable
// counts as a failed fetch, so Prime, which the start runs, fails; the
// skipped below-minimum key is still logged.
func TestOIDCVerifier_OnlyBelowMinimumKeysFailsPrime(t *testing.T) {
	t.Parallel()
	idp := newKeySetIdP(t, rsaJWK("weak", sharedTestKeys(t).rsa1024))
	var lines []string
	v := NewOIDCVerifier(idp.srv.URL, testAudiences, time.Hour)
	v.logf = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	if err := v.Prime(); err == nil || !strings.Contains(err.Error(), "no usable asymmetric keys") {
		t.Errorf("Prime = %v, want the no-usable-keys failure", err)
	}
	if len(lines) != 1 {
		t.Errorf("log lines = %q, want one", lines)
	}
}

// runtimeClaims returns a valid §6.3.2 claim set for issuer.
func runtimeClaims(issuer string) jwt.MapClaims {
	return jwt.MapClaims{
		"iss": issuer,
		"aud": testAudience,
		"sub": "alice",
		"act": issuer,
		"exp": time.Now().Add(5 * time.Minute).Unix(),
	}
}

// Spec: §6.3.2 (Runtime key algorithms) — an ML-DSA-87 runtime record
// verifies an ML-DSA-87 token, a token whose alg names another algorithm is
// rejected with auth.untrusted_runtime, and Register refuses a key below the
// minimum.
func TestRuntimeKeyRegistry_MLDSA87AndMinimum(t *testing.T) {
	t.Parallel()
	k := sharedTestKeys(t)
	reg := NewRuntimeKeyRegistry()
	if err := reg.Register(RuntimeKey{Issuer: "pq-runtime", Algorithm: "ML-DSA-87", Key: k.mldsa87.PublicKey()}); err != nil {
		t.Fatalf("Register ML-DSA-87: %v", err)
	}
	verify := reg.JWTVerifier(testAudiences, nil)
	if id, err := verify(signToken(t, SigningMethodMLDSA87, "", k.mldsa87, runtimeClaims("pq-runtime"))); err != nil || id.Sub != "alice" {
		t.Errorf("ML-DSA-87 runtime token: id=%+v err=%v", id, err)
	}
	if _, err := verify(signToken(t, jwt.SigningMethodRS256, "", k.rsa2048, runtimeClaims("pq-runtime"))); !errors.Is(err, ErrUntrustedRuntime) {
		t.Errorf("RS256 token for an ML-DSA-87 record = %v, want auth.untrusted_runtime", err)
	}
	for name, rk := range map[string]RuntimeKey{
		"RSA-1024":        {Issuer: "a", Algorithm: "RS256", Key: &k.rsa1024.PublicKey},
		"ES256 on P-384":  {Issuer: "b", Algorithm: "ES256", Key: &k.p384.PublicKey},
		"ML-DSA-65 key":   {Issuer: "c", Algorithm: "ML-DSA-87", Key: k.mldsa65.PublicKey()},
		"lowercase rs256": {Issuer: "d", Algorithm: "rs256", Key: &k.rsa2048.PublicKey},
	} {
		if err := reg.Register(rk); err == nil {
			t.Errorf("%s: Register = nil, want a refusal", name)
		}
	}
}
