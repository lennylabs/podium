package e2e

// End-to-end coverage for the §6.3.3 oidc-jwt happy path against a live https
// IdP, driving the real podium binary. The IdP is an in-test TLS server whose
// certificate the spawned binary trusts through SSL_CERT_FILE, so the boot
// sequence past the startup guards runs for real: the discovery fetch, the
// JWKS prime that refuses boot when the issuer is unreachable, the verifier
// install, and the accepted-issuer log line. Those lines run only inside the
// spawned process, so a package test cannot reach them.

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// adfsGroupClaim is the full claim-type URI an AD FS issuance rule emits for
// group membership unless the rule is authored with a short name.
const adfsGroupClaim = "http://schemas.microsoft.com/ws/2008/06/identity/claims/groups"

// adfsTokenIssuer is the federation-service identifier an AD FS access token
// carries as iss. It differs from the discovery document's issuer and uses the
// http scheme, which is why it can never be the configured issuer: the §6.3.3
// startup guard requires https on the value the registry resolves discovery
// from. It is compared as a string and never dereferenced.
const adfsTokenIssuer = "http://adfs.acme.example/adfs/services/trust"

// oidcAudience is the canonical accepted audience the e2e registries boot
// with, and oidcSecondAudience is a later entry in the §6.3.3 set.
const (
	oidcAudience       = "https://podium.acme.example"
	oidcSecondAudience = "podium-cli-client"
)

// oidcTestIdP is an https OIDC endpoint serving a discovery document and a
// JWKS, plus the signing key so a test can mint tokens it accepts.
type oidcTestIdP struct {
	srv    *httptest.Server
	key    *rsa.PrivateKey
	caFile string
}

// requireCustomTrustStore skips when the spawned binary cannot be told to
// trust the test IdP's certificate. Go reads SSL_CERT_FILE only on Unix
// systems other than macOS (crypto/x509/root_unix.go build tags, documented at
// crypto/x509/cert_pool.go), and on darwin it consults the system keychain,
// which a test must not modify. CI runs ubuntu-latest, so these cases execute
// there; the in-process equivalents in internal/serverboot cover the same
// verification behavior on every platform, and what is exercised only here is
// the boot wiring inside the spawned process.
func requireCustomTrustStore(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "darwin" {
		t.Skip("darwin ignores SSL_CERT_FILE, so the spawned binary cannot trust the test IdP without touching the system keychain")
	}
}

// startOIDCTestIdP starts the TLS IdP. accessTokenIssuer, when non-empty, is
// published as the discovery document's access_token_issuer, the AD FS
// extension §6.3.3 names as the second accepted issuer.
func startOIDCTestIdP(t *testing.T, accessTokenIssuer string) *oidcTestIdP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	idp := &oidcTestIdP{key: key}

	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		doc := map[string]any{
			"issuer":   idp.srv.URL,
			"jwks_uri": idp.srv.URL + "/jwks",
		}
		if accessTokenIssuer != "" {
			doc["access_token_issuer"] = accessTokenIssuer
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(doc)
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		n := base64.RawURLEncoding.EncodeToString(key.N.Bytes())
		e := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes())
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{{"kty": "RSA", "kid": "test-1", "alg": "RS256", "use": "sig", "n": n, "e": e}},
		})
	})
	idp.srv = httptest.NewTLSServer(mux)
	t.Cleanup(idp.srv.Close)

	// The spawned binary is a separate process with its own trust store, so the
	// server certificate is written out and named through SSL_CERT_FILE.
	caPath := filepath.Join(t.TempDir(), "idp-ca.pem")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: idp.srv.Certificate().Raw})
	if err := os.WriteFile(caPath, pemBytes, 0o600); err != nil {
		t.Fatalf("write CA: %v", err)
	}
	idp.caFile = caPath
	return idp
}

// token mints an RS256 token signed by the IdP's key.
func (i *oidcTestIdP) token(t *testing.T, claims jwt.MapClaims) string {
	t.Helper()
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	tok.Header["kid"] = "test-1"
	signed, err := tok.SignedString(i.key)
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	return signed
}

// gwOIDCServer starts a standalone registry under oidc-jwt against idp, with a
// public layer and an engineering-group layer so the test can assert §4.6
// visibility from the verified token. audiences is the §6.3.3 accepted set the
// registry boots with, passed as the comma-separated environment form.
// extraEnv carries the claim-name settings.
func gwOIDCServer(t *testing.T, idp *oidcTestIdP, audiences []string, extraEnv ...string) *serverProc {
	t.Helper()
	home := t.TempDir()
	env := append([]string{
		"HOME=" + home,
		"PODIUM_CONFIG_FILE=" + gwOIDCConfigFile(t, home, ""),
		"PODIUM_INGEST_OFFLINE=true",
		"PODIUM_IDENTITY_PROVIDER=oidc-jwt",
		"PODIUM_OAUTH_ISSUER=" + idp.srv.URL,
		"PODIUM_OAUTH_AUDIENCE=" + strings.Join(audiences, ","),
		"SSL_CERT_FILE=" + idp.caFile,
	}, extraEnv...)
	return startServerArgs(t, env, "serve", "--standalone")
}

// gwOIDCConfigFile writes the registry.yaml the oidc-jwt e2e registries boot
// on, carrying a public layer and an engineering-group layer, and returns its
// path. extraBlocks is appended under `registry:` so a caller can add the
// identity_provider block when the configuration under test is the config-file
// form rather than the environment form.
func gwOIDCConfigFile(t *testing.T, home, extraBlocks string) string {
	t.Helper()
	pubRoot := writeRegistry(t, map[string]string{"welcome/ARTIFACT.md": agentArtifact("public welcome")})
	engRoot := writeRegistry(t, map[string]string{"secret/ARTIFACT.md": agentArtifact("engineering secret")})
	cfg := "" +
		"registry:\n" +
		"  layers:\n" +
		"    - id: public-layer\n" +
		"      source:\n" +
		"        local:\n" +
		"          path: " + pubRoot + "\n" +
		"      visibility:\n" +
		"        public: true\n" +
		"    - id: eng-layer\n" +
		"      source:\n" +
		"        local:\n" +
		"          path: " + engRoot + "\n" +
		"      visibility:\n" +
		"        groups: [engineering]\n" +
		extraBlocks
	cfgPath := filepath.Join(home, "registry.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		t.Fatalf("write registry.yaml: %v", err)
	}
	return cfgPath
}

// bearer returns the Authorization header map for tok.
func bearer(tok string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + tok}
}

// Spec: §6.3.3 — the registry boots under oidc-jwt against a reachable https
// issuer, primes discovery and the JWKS, installs the verifier, and resolves
// §4.6 visibility from a verified token. The token carries the standard `sub`
// and an array `groups` claim, so this is the profile a deployment gets with
// neither claim-name setting configured.
func TestOIDCJWT_DefaultClaimsVisibility(t *testing.T) {
	requireCustomTrustStore(t)
	idp := startOIDCTestIdP(t, "")
	srv := gwOIDCServer(t, idp, []string{oidcAudience})

	member := idp.token(t, jwt.MapClaims{
		"iss":    idp.srv.URL,
		"aud":    oidcAudience,
		"sub":    "alice@acme.com",
		"groups": []string{"engineering"},
		"exp":    time.Now().Add(time.Hour).Unix(),
	})
	outsider := idp.token(t, jwt.MapClaims{
		"iss": idp.srv.URL,
		"aud": oidcAudience,
		"sub": "bob@acme.com",
		"exp": time.Now().Add(time.Hour).Unix(),
	})

	if st, body := gwHeaderGet(t, srv.BaseURL+"/v1/load_artifact?id=welcome", bearer(member)); st != 200 {
		t.Errorf("member load public welcome = %d, want 200\nbody: %s\nlog:\n%s", st, body, srv.log())
	}
	if st, body := gwHeaderGet(t, srv.BaseURL+"/v1/load_artifact?id=secret", bearer(member)); st != 200 {
		t.Errorf("member load engineering secret = %d, want 200\nbody: %s\nlog:\n%s", st, body, srv.log())
	}
	if st, _ := gwHeaderGet(t, srv.BaseURL+"/v1/load_artifact?id=secret", bearer(outsider)); st != 404 {
		t.Errorf("non-member load engineering secret = %d, want 404", st)
	}
	if st, _ := gwHeaderGet(t, srv.BaseURL+"/v1/load_artifact?id=secret", nil); st != 404 {
		t.Errorf("anonymous load engineering secret = %d, want 404", st)
	}
	if got := srv.log(); !strings.Contains(got, "accepted issuers "+idp.srv.URL) {
		t.Errorf("boot log does not name the accepted issuer:\n%s", got)
	}
	// Spec: §6.3.3 — the registry names the accepted audiences in its startup
	// log, on the same provider line and whatever the set's size.
	if got := srv.log(); !strings.Contains(got, "accepted audiences "+oidcAudience) {
		t.Errorf("boot log does not name the accepted audiences:\n%s", got)
	}
}

// Spec: §6.3.3 — the AD FS profile end to end: the token's iss is the
// discovery document's access_token_issuer rather than the configured issuer,
// the subject comes from the claim PODIUM_OAUTH_SUBJECT_CLAIM names, and group
// membership comes from the claim PODIUM_OAUTH_GROUPS_CLAIM names in the
// single-string form an IdP emits for a caller in exactly one group.
func TestOIDCJWT_ADFSProfileVisibility(t *testing.T) {
	requireCustomTrustStore(t)
	idp := startOIDCTestIdP(t, adfsTokenIssuer)
	srv := gwOIDCServer(t, idp, []string{oidcAudience},
		"PODIUM_OAUTH_SUBJECT_CLAIM=idsub",
		"PODIUM_OAUTH_GROUPS_CLAIM="+adfsGroupClaim,
	)

	member := idp.token(t, jwt.MapClaims{
		"iss":          adfsTokenIssuer,
		"aud":          oidcAudience,
		"idsub":        "S-1-5-21-alice",
		adfsGroupClaim: "engineering", // single group: a string, not an array
		"exp":          time.Now().Add(time.Hour).Unix(),
	})

	if st, body := gwHeaderGet(t, srv.BaseURL+"/v1/load_artifact?id=secret", bearer(member)); st != 200 {
		t.Errorf("AD FS member load engineering secret = %d, want 200\nbody: %s\nlog:\n%s", st, body, srv.log())
	}

	// The configured issuer stays accepted alongside the second value.
	viaConfigured := idp.token(t, jwt.MapClaims{
		"iss":          idp.srv.URL,
		"aud":          oidcAudience,
		"idsub":        "S-1-5-21-alice",
		adfsGroupClaim: []string{"engineering"},
		"exp":          time.Now().Add(time.Hour).Unix(),
	})
	if st, body := gwHeaderGet(t, srv.BaseURL+"/v1/load_artifact?id=secret", bearer(viaConfigured)); st != 200 {
		t.Errorf("token under the configured issuer = %d, want 200\nbody: %s\nlog:\n%s", st, body, srv.log())
	}

	// A token from neither accepted issuer is rejected with
	// auth.untrusted_token, so the widened set is two values rather than any
	// value. §6.3.3 rejects a token that fails iss validation rather than
	// treating the request as anonymous, which is what a request carrying no
	// token gets.
	foreign := idp.token(t, jwt.MapClaims{
		"iss":          "https://evil.example/adfs",
		"aud":          oidcAudience,
		"idsub":        "S-1-5-21-mallory",
		adfsGroupClaim: "engineering",
		"exp":          time.Now().Add(time.Hour).Unix(),
	})
	st, body := gwHeaderGet(t, srv.BaseURL+"/v1/load_artifact?id=secret", bearer(foreign))
	if st != 401 || !strings.Contains(string(body), "auth.untrusted_token") {
		t.Errorf("token from an unaccepted issuer = %d %s, want 401 auth.untrusted_token", st, body)
	}

	// A token carrying only `sub` is rejected once a subject claim is
	// configured, because the configured claim has no fallback.
	subOnly := idp.token(t, jwt.MapClaims{
		"iss":          adfsTokenIssuer,
		"aud":          oidcAudience,
		"sub":          "alice@acme.com",
		adfsGroupClaim: "engineering",
		"exp":          time.Now().Add(time.Hour).Unix(),
	})
	st, body = gwHeaderGet(t, srv.BaseURL+"/v1/load_artifact?id=secret", bearer(subOnly))
	if st != 401 || !strings.Contains(string(body), "auth.untrusted_token") {
		t.Errorf("token carrying only sub under a configured subject claim = %d %s, want 401 auth.untrusted_token", st, body)
	}

	log := srv.log()
	for _, want := range []string{
		"accepted issuers",
		adfsTokenIssuer,
		`subject from claim "idsub"`,
		fmt.Sprintf("group membership from claim %q", adfsGroupClaim),
	} {
		if !strings.Contains(log, want) {
			t.Errorf("boot log missing %q:\n%s", want, log)
		}
	}
}

// Spec: §6.3.3 — the registry refuses to start when the issuer's discovery
// document is unreachable, rather than serving a registry whose tokens it
// cannot verify. This drives the Prime failure branch through the binary.
func TestOIDCJWT_UnreachableIssuerRefusesBoot(t *testing.T) {
	idp := startOIDCTestIdP(t, "")
	unreachable := idp.srv.URL
	idp.srv.Close() // the URL still parses as https and now refuses connections

	gwExpectStartupFailure(t, "refusing to start",
		"PODIUM_IDENTITY_PROVIDER=oidc-jwt",
		"PODIUM_OAUTH_ISSUER="+unreachable,
		"PODIUM_OAUTH_AUDIENCE="+oidcAudience,
		"SSL_CERT_FILE="+idp.caFile,
	)
}

// Spec: §6.3.3, §13.12 — the spawned registry reads the JWKS cache TTL and the
// stale grace from the environment, and once the issuer becomes unreachable
// it stops trusting the cached key set when the set's age passes the TTL plus
// the grace. The member's token then resolves an anonymous caller, so the
// engineering layer is hidden while the public layer still serves.
func TestOIDCJWT_StaleJWKSPastGraceIsAnonymous(t *testing.T) {
	requireCustomTrustStore(t)
	idp := startOIDCTestIdP(t, "")
	srv := gwOIDCServer(t, idp, []string{oidcAudience},
		"PODIUM_OAUTH_JWKS_CACHE_TTL_SECONDS=1",
		"PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS=0",
	)
	member := idp.token(t, jwt.MapClaims{
		"iss":    idp.srv.URL,
		"aud":    oidcAudience,
		"sub":    "alice@acme.com",
		"groups": []string{"engineering"},
		"exp":    time.Now().Add(time.Hour).Unix(),
	})
	if st, body := gwHeaderGet(t, srv.BaseURL+"/v1/load_artifact?id=secret", bearer(member)); st != 200 {
		t.Fatalf("member load engineering secret with the issuer reachable = %d, want 200\nbody: %s\nlog:\n%s", st, body, srv.log())
	}

	idp.srv.Close()
	time.Sleep(1500 * time.Millisecond)
	if st, body := gwHeaderGet(t, srv.BaseURL+"/v1/load_artifact?id=secret", bearer(member)); st != 404 {
		t.Errorf("member load engineering secret past TTL+grace with the issuer unreachable = %d, want 404\nbody: %s\nlog:\n%s", st, body, srv.log())
	}
	if st, body := gwHeaderGet(t, srv.BaseURL+"/v1/load_artifact?id=welcome", bearer(member)); st != 200 {
		t.Errorf("member load public welcome past TTL+grace = %d, want 200\nbody: %s", st, body)
	}
}

// Spec: §6.3.3, §6.10, §7.3.1 — the §7.3.1 layer read refuses a credential
// the registry's request-time verifier could not verify, with the §6.10
// envelope that failure already carries, and it does so in the spawned
// binary. That path exists only when the boot sequence installs the
// error-preserving identity resolver on the layer endpoint, which no package
// test reaches: the browser-stack fixture builds its own endpoint, and the
// unit tests inject their own resolver.
//
// A request carrying no credential is a different condition under oidc-jwt.
// The verifier resolves it as an anonymous caller with no error, so it is not
// refused and reads the layers §4.6 admits it, which is what keeps a
// signed-out layer panel working.
func TestOIDCJWT_LayerListRefusesUnverifiableCredential(t *testing.T) {
	requireCustomTrustStore(t)
	idp := startOIDCTestIdP(t, "")
	srv := gwOIDCServer(t, idp, []string{oidcAudience})

	foreign := idp.token(t, jwt.MapClaims{
		"iss":    "https://evil.example/adfs",
		"aud":    oidcAudience,
		"sub":    "mallory@evil.example",
		"groups": []string{"engineering"},
		"exp":    time.Now().Add(time.Hour).Unix(),
	})
	st, body := gwHeaderGet(t, srv.BaseURL+"/v1/layers", bearer(foreign))
	if st != 401 || !strings.Contains(string(body), "auth.untrusted_token") {
		t.Errorf("layer read with a token from an unaccepted issuer = %d %s, want 401 auth.untrusted_token\nlog:\n%s",
			st, body, srv.log())
	}

	expired := idp.token(t, jwt.MapClaims{
		"iss":    idp.srv.URL,
		"aud":    oidcAudience,
		"sub":    "alice@acme.com",
		"groups": []string{"engineering"},
		"exp":    time.Now().Add(-time.Hour).Unix(),
	})
	st, body = gwHeaderGet(t, srv.BaseURL+"/v1/layers", bearer(expired))
	if st != 401 || !strings.Contains(string(body), "auth.token_expired") {
		t.Errorf("layer read with an expired token = %d %s, want 401 auth.token_expired", st, body)
	}

	if st, body := gwHeaderGet(t, srv.BaseURL+"/v1/layers", nil); st != 200 {
		t.Errorf("layer read carrying no credential = %d %s, want 200", st, body)
	}
}

// Spec: §6.3.3, §4.6 — the registry boots over an accepted-audience set given
// as the comma-separated environment form, admits a token stamped with the
// later entry, and resolves the same group-scoped view the canonical audience
// resolves. The startup log names both configured audiences beside the
// accepted issuer, which is the operator-visible record of the set.
func TestOIDCJWT_AudienceSetVisibility(t *testing.T) {
	requireCustomTrustStore(t)
	idp := startOIDCTestIdP(t, "")
	srv := gwOIDCServer(t, idp, []string{oidcAudience, oidcSecondAudience})

	member := idp.token(t, jwt.MapClaims{
		"iss":    idp.srv.URL,
		"aud":    oidcSecondAudience,
		"sub":    "alice@acme.com",
		"groups": []string{"engineering"},
		"exp":    time.Now().Add(time.Hour).Unix(),
	})
	if st, body := gwHeaderGet(t, srv.BaseURL+"/v1/load_artifact?id=welcome", bearer(member)); st != 200 {
		t.Errorf("later-audience member load public welcome = %d, want 200\nbody: %s\nlog:\n%s", st, body, srv.log())
	}
	if st, body := gwHeaderGet(t, srv.BaseURL+"/v1/load_artifact?id=secret", bearer(member)); st != 200 {
		t.Errorf("later-audience member load engineering secret = %d, want 200\nbody: %s\nlog:\n%s", st, body, srv.log())
	}

	// The set is two values rather than any value.
	foreign := idp.token(t, jwt.MapClaims{
		"iss":    idp.srv.URL,
		"aud":    "https://unconfigured.example",
		"sub":    "alice@acme.com",
		"groups": []string{"engineering"},
		"exp":    time.Now().Add(time.Hour).Unix(),
	})
	st, body := gwHeaderGet(t, srv.BaseURL+"/v1/layers", bearer(foreign))
	if st != 401 || !strings.Contains(string(body), "auth.untrusted_token") {
		t.Errorf("token under an unconfigured audience = %d %s, want 401 auth.untrusted_token", st, body)
	}

	want := "accepted issuers " + idp.srv.URL + " and accepted audiences " + oidcAudience + ", " + oidcSecondAudience
	if got := srv.log(); !strings.Contains(got, want) {
		t.Errorf("boot log does not name %q:\n%s", want, got)
	}
}

// Spec: §13.12, §6.3.3 — identity_provider.audience written as a YAML sequence
// boots a registry, and every entry reaches the accepted-audience set the
// verifier holds. Reading the resolved row back through `config show`
// establishes that the sequence decodes; only a boot establishes that the
// registry starts on it, which is the failure the scalar key already had.
func TestOIDCJWT_AudienceSequenceFromConfigFileBoots(t *testing.T) {
	requireCustomTrustStore(t)
	idp := startOIDCTestIdP(t, "")
	home := t.TempDir()
	cfgPath := gwOIDCConfigFile(t, home, ""+
		"  identity_provider:\n"+
		"    type: oidc-jwt\n"+
		"    issuer: "+idp.srv.URL+"\n"+
		"    audience:\n"+
		"      - "+oidcAudience+"\n"+
		"      - "+oidcSecondAudience+"\n")
	// The environment carries no identity settings, so the config file is the
	// only source of the provider, the issuer, and the audience set.
	srv := startServerArgs(t, []string{
		"HOME=" + home,
		"PODIUM_CONFIG_FILE=" + cfgPath,
		"PODIUM_INGEST_OFFLINE=true",
		"PODIUM_IDENTITY_PROVIDER=",
		"PODIUM_OAUTH_ISSUER=",
		"PODIUM_OAUTH_AUDIENCE=",
		"SSL_CERT_FILE=" + idp.caFile,
	}, "serve", "--standalone")

	member := idp.token(t, jwt.MapClaims{
		"iss":    idp.srv.URL,
		"aud":    oidcSecondAudience,
		"sub":    "alice@acme.com",
		"groups": []string{"engineering"},
		"exp":    time.Now().Add(time.Hour).Unix(),
	})
	if st, body := gwHeaderGet(t, srv.BaseURL+"/v1/load_artifact?id=secret", bearer(member)); st != 200 {
		t.Errorf("later-audience member load engineering secret = %d, want 200\nbody: %s\nlog:\n%s", st, body, srv.log())
	}

	got := srv.log()
	want := "accepted issuers " + idp.srv.URL + " and accepted audiences " + oidcAudience + ", " + oidcSecondAudience
	if !strings.Contains(got, want) {
		t.Errorf("boot log does not name %q:\n%s", want, got)
	}
	// A sequence that reached the guard as no entry would refuse startup, and a
	// config file dropped on a decode error would boot with no layers at all.
	if strings.Contains(got, "config.oidc_jwt_audience_unset") || strings.Contains(got, "ignored registry.yaml") {
		t.Errorf("boot log reports a refused or discarded config file:\n%s", got)
	}
}

// Spec: §4.6, §6.3.1, §6.3.3, §7.3.1 — under oidc-jwt the registry resolves
// the caller from a credential it verifies, so the §6.3.1 pushed directory
// decides a `groups:` filter: a verified caller whose token carries no
// matching group claim reads the layer because SCIM places the subject in the
// group. The read is asserted on both consumers, the composed catalog and the
// §7.3.1 layer read, and the startup line reports the expansion permitted.
// test/e2e/auth_scim_visibility_test.go pins the injected-session-token half.
func TestOIDCJWT_SCIMDirectoryDrivesVisibility(t *testing.T) {
	requireCustomTrustStore(t)
	const scimToken = "oidcjwt-scim-bearer"
	idp := startOIDCTestIdP(t, "")
	srv := gwOIDCServer(t, idp, []string{oidcAudience}, "PODIUM_SCIM_TOKENS="+scimToken)

	st, body := oidcSCIMDo(t, http.MethodPost, srv.BaseURL+"/scim/v2/Users",
		scimToken, "application/scim+json", oidcSCIMUserBody("alice@acme.com"))
	if st != http.StatusCreated {
		t.Fatalf("SCIM create user = %d, want 201\nbody: %s\nlog:\n%s", st, body, srv.log())
	}
	var user struct{ ID string }
	if err := json.Unmarshal(body, &user); err != nil {
		t.Fatalf("decode SCIM user: %v (body=%s)", err, body)
	}
	st, body = oidcSCIMDo(t, http.MethodPost, srv.BaseURL+"/scim/v2/Groups",
		scimToken, "application/scim+json", oidcSCIMGroupBody("engineering", []string{user.ID}))
	if st != http.StatusCreated {
		t.Fatalf("SCIM create group = %d, want 201\nbody: %s", st, body)
	}

	// The token carries no groups claim, so the directory is the only route to
	// the engineering layer.
	member := idp.token(t, jwt.MapClaims{
		"iss": idp.srv.URL,
		"aud": oidcAudience,
		"sub": "alice@acme.com",
		"exp": time.Now().Add(time.Hour).Unix(),
	})
	if st, body := gwHeaderGet(t, srv.BaseURL+"/v1/load_artifact?id=secret", bearer(member)); st != 200 {
		t.Errorf("SCIM member load engineering secret = %d, want 200\nbody: %s\nlog:\n%s", st, body, srv.log())
	}
	if ids := gwLayerIDs(t, srv, bearer(member)); !gwListsLayer(ids, "eng-layer") {
		t.Errorf("SCIM member layer read = %v, want it to name eng-layer\nlog:\n%s", ids, srv.log())
	}

	if got := srv.log(); !strings.Contains(got, "SCIM group expansion in layer visibility: true") {
		t.Errorf("boot log does not report the expansion permitted:\n%s", got)
	}
}
