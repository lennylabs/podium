package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/sync"
)

func TestParsePolicies_AcceptsGoDurationAndDaySuffix(t *testing.T) {
	policies, err := parsePolicies([]string{
		"artifacts.searched=720h",
		"artifacts.viewed=30d",
	})
	if err != nil {
		t.Fatalf("parsePolicies: %v", err)
	}
	if len(policies) != 2 {
		t.Fatalf("got %d policies, want 2", len(policies))
	}
	if policies[0].Type != "artifacts.searched" || policies[0].MaxAge.Hours() != 720 {
		t.Errorf("policy[0] = %+v", policies[0])
	}
	if policies[1].Type != "artifacts.viewed" || policies[1].MaxAge.Hours() != 30*24 {
		t.Errorf("policy[1] = %+v", policies[1])
	}
}

func TestParsePolicies_RejectsBadInput(t *testing.T) {
	for _, in := range []string{
		"missing-equals",
		"bad=notaduration",
		"bad=10x",
	} {
		if _, err := parsePolicies([]string{in}); err == nil {
			t.Errorf("parsePolicies(%q) = nil error, want error", in)
		}
	}
}

func TestGuessTokenURL(t *testing.T) {
	cases := map[string]string{
		"https://issuer.example/oauth2/device":   "https://issuer.example/oauth2/token",
		"https://issuer.example/v1/oauth/device": "https://issuer.example/v1/oauth/token",
		"https://issuer.example/device":          "https://issuer.example/token",
		"https://issuer.example/custom-auth":     "https://issuer.example/custom-auth/token",
	}
	for in, want := range cases {
		if got := guessTokenURL(in); got != want {
			t.Errorf("guessTokenURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestReplaceSuffix(t *testing.T) {
	if got := replaceSuffix("path/device", "/device", "/token"); got != "path/token" {
		t.Errorf("replaceSuffix swap: got %q", got)
	}
	if got := replaceSuffix("path/other", "/device", "/token"); got != "path/other" {
		t.Errorf("replaceSuffix no-op: got %q", got)
	}
	if got := replaceSuffix("d", "/device", "/token"); got != "d" {
		t.Errorf("replaceSuffix short input: got %q", got)
	}
}

func TestSplitOn(t *testing.T) {
	cases := map[string][]string{
		"":                      {},
		"a":                     {"a"},
		"a b c":                 {"a", "b", "c"},
		"a,b,c":                 {"a", "b", "c"},
		"  a, b  c, ":           {"a", "b", "c"},
		"openid profile,groups": {"openid", "profile", "groups"},
	}
	for in, want := range cases {
		got := splitOn(in)
		if len(got) == 0 && len(want) == 0 {
			continue
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("splitOn(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestEnvDefault(t *testing.T) {
	const key = "PODIUM_TEST_ENVDEFAULT_XYZZY"
	t.Setenv(key, "")
	if got := envDefault(key, "fallback"); got != "fallback" {
		t.Errorf("envDefault unset: got %q, want fallback", got)
	}
	t.Setenv(key, "from-env")
	if got := envDefault(key, "fallback"); got != "from-env" {
		t.Errorf("envDefault set: got %q, want from-env", got)
	}
}

// spec: §4.7.9, §6.2 — loadSignatureProvider builds each named provider. An
// empty name names no provider. The registry-managed arm resolves only the
// half its keyUse names, on a hermetic home: with no material each use
// refuses with config.signature_provider_unavailable, the sign half never
// reads PODIUM_SIGNATURE_VERIFY_KEY, and with a key file each use returns the
// half it needs. The sigstore-keyless arm takes the §6.2 endpoint defaults
// and reads the trusted root (see assertKeylessEndpoints). Not parallel: it
// mutates the environment.
//
// Spec: §6.2
func TestLoadSignatureProvider(t *testing.T) {
	cases := []struct {
		name    string
		wantErr bool
		wantTyp string
	}{
		{"", true, ""},
		{"noop", false, "sign.Noop"},
		{"NOOP", false, "sign.Noop"},
		{"sigstore-keyless", false, "sign.SigstoreKeyless"},
		{"unknown", true, ""},
	}
	for _, c := range cases {
		got, err := loadSignatureProvider(c.name, keyForVerify)
		if c.wantErr {
			if err == nil || !strings.Contains(err.Error(), "unknown signature provider:") {
				t.Errorf("loadSignatureProvider(%q) = %v, want the unknown-provider error", c.name, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("loadSignatureProvider(%q) = %v", c.name, err)
			continue
		}
		gotTyp := fmt.Sprintf("%T", got)
		if gotTyp != c.wantTyp {
			t.Errorf("loadSignatureProvider(%q) type = %s, want %s", c.name, gotTyp, c.wantTyp)
		}
		_ = sign.Provider(got)
	}

	t.Setenv("HOME", t.TempDir())
	t.Setenv("PODIUM_SIGNATURE_VERIFY_KEY", "")
	t.Setenv("PODIUM_SIGN_KEY_PATH", "")
	if _, err := loadSignatureProvider("registry-managed", keyForVerify); err == nil || !strings.Contains(err.Error(), "config.signature_provider_unavailable") {
		t.Errorf("verify half with no material = %v, want config.signature_provider_unavailable", err)
	}
	other, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PODIUM_SIGNATURE_VERIFY_KEY", base64.StdEncoding.EncodeToString(other))
	if _, err := loadSignatureProvider("registry-managed", keyForSign); err == nil || !strings.Contains(err.Error(), "config.signature_provider_unavailable") {
		t.Errorf("sign half with only a verify key = %v, want config.signature_provider_unavailable", err)
	}
	t.Setenv("PODIUM_SIGNATURE_VERIFY_KEY", "")
	priv, pub := writeRegistryKeyFile(t)
	verifier, err := loadSignatureProvider("registry-managed", keyForVerify)
	if err != nil || !reflect.DeepEqual(verifier.(sign.RegistryManagedKey).Trusted, []sign.PublicKey{sign.PublicKey(pub)}) {
		t.Errorf("verify half with a key file = %v, %v; want the file's public key as the whole set", verifier, err)
	}
	// Spec: §4.7.9 — each purpose verifies under its own ML-DSA-87 context:
	// an envelope over a content hash under the artifact context, and a
	// delivery signature under the delivery context.
	if got := verifier.(sign.RegistryManagedKey).Context; got != sign.ContextArtifact {
		t.Errorf("verify half context = %q, want %q", got, sign.ContextArtifact)
	}
	delivery, err := loadSignatureProvider("registry-managed", keyForDelivery)
	if err != nil || delivery.(sign.RegistryManagedKey).Context != sign.ContextDelivery {
		t.Errorf("delivery half = %v, %v; want the delivery context", delivery, err)
	}
	signer, err := loadSignatureProvider("registry-managed", keyForSign)
	if err != nil || !signer.(sign.RegistryManagedKey).PrivateKey.Equal(sign.PrivateKey(priv)) {
		t.Errorf("sign half with a key file = %v, %v; want the file's private key", signer, err)
	}
	assertKeylessEndpoints(t)
}

// assertKeylessEndpoints pins the sigstore-keyless arm of
// loadSignatureProvider: PODIUM_SIGSTORE_FULCIO_URL, PODIUM_SIGSTORE_REKOR_URL,
// and PODIUM_SIGSTORE_TSA_URL take the literal §6.2 defaults when unset and
// when empty, a set value overrides each one, and TrustRoot holds the bytes of
// the file PODIUM_SIGSTORE_TRUSTED_ROOT_FILE names.
//
// Spec: §6.2
func assertKeylessEndpoints(t *testing.T) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "trusted_root.json")
	rootBytes := []byte(`{"mediaType":"application/vnd.dev.sigstore.trustedroot+json;version=0.1"}`)
	if err := os.WriteFile(root, rootBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PODIUM_SIGSTORE_TRUSTED_ROOT_FILE", root)
	t.Setenv("PODIUM_SIGSTORE_REQUEST_TIMEOUT", "")
	keys := []string{"PODIUM_SIGSTORE_FULCIO_URL", "PODIUM_SIGSTORE_REKOR_URL", "PODIUM_SIGSTORE_TSA_URL"}
	defaults := [3]string{
		"https://fulcio.sigstore.dev",
		"https://log2025-1.rekor.sigstore.dev",
		"https://timestamp.sigstore.dev/api/v1/timestamp",
	}
	overrides := [3]string{"https://fulcio.acme.test", "https://rekor.acme.test", "https://tsa.acme.test/api/v1/timestamp"}
	cases := []struct {
		name string
		set  func(key string, i int)
		want [3]string
	}{
		{"unset", func(key string, _ int) { t.Setenv(key, ""); _ = os.Unsetenv(key) }, defaults},
		{"empty", func(key string, _ int) { t.Setenv(key, "") }, defaults},
		{"set", func(key string, i int) { t.Setenv(key, overrides[i]) }, overrides},
	}
	for _, c := range cases {
		for i, key := range keys {
			c.set(key, i)
		}
		p, err := loadSignatureProvider("sigstore-keyless", keyForSign)
		if err != nil {
			t.Fatalf("%s: loadSignatureProvider = %v", c.name, err)
		}
		k := p.(sign.SigstoreKeyless)
		if got := [3]string{k.FulcioURL, k.RekorURL, k.TSAURL}; got != c.want {
			t.Errorf("%s: endpoints = %v, want %v", c.name, got, c.want)
		}
		if string(k.TrustRoot) != string(rootBytes) {
			t.Errorf("%s: TrustRoot = %q, want the bytes of %s", c.name, k.TrustRoot, root)
		}
	}
}

func TestStringSliceFlag_Set(t *testing.T) {
	var s stringSliceFlag
	if err := s.Set("a"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	_ = s.Set("b")
	_ = s.Set("c")
	if got := []string(s); strings.Join(got, ",") != "a,b,c" {
		t.Errorf("stringSliceFlag = %v", got)
	}
	if str := s.String(); !strings.Contains(str, "a") || !strings.Contains(str, "c") {
		t.Errorf("String() = %q", str)
	}
}

func TestFormatToggles_EmptyAndPopulated(t *testing.T) {
	if got := formatToggles(nil); got != "(none)" {
		t.Errorf("empty = %q", got)
	}
	got := formatToggles([]sync.LockToggle{{ID: "personal/a"}, {ID: "personal/b"}})
	if got != "personal/a, personal/b" {
		t.Errorf("populated = %q", got)
	}
}

func TestFormatList_EmptyAndPopulated(t *testing.T) {
	if got := formatList(nil); got != "(none)" {
		t.Errorf("empty = %q", got)
	}
	if got := formatList([]string{"x", "y"}); got != "x, y" {
		t.Errorf("populated = %q", got)
	}
}

// spec: §7.5 — the --json envelope is
// {profile, target, harness, scope, artifacts: [{id, version, type, layer}]}.
func TestPrintJSON_EmitsSpecEnvelope(t *testing.T) {
	got := captureStdout(t, func() {
		printJSON(&sync.Result{
			Adapter: "claude-code",
			Profile: "finance-team",
			Target:  "/tmp/proj",
			Scope: sync.ScopeFilter{
				Include: []string{"finance/**"},
				Exclude: []string{"finance/**/legacy/**"},
				Types:   []string{"skill", "agent"},
			},
			Artifacts: []sync.ArtifactResult{
				{ID: "personal/a", Version: "1.0.0", Type: "agent", Layer: "personal", Files: []string{".claude/agents/a.md"}},
				{ID: "personal/b", Version: "2.1.0", Type: "skill", Layer: "personal", Files: []string{".claude/agents/b.md"}},
			},
		}, nil)
	})
	var envelope struct {
		Profile string `json:"profile"`
		Target  string `json:"target"`
		Harness string `json:"harness"`
		Scope   struct {
			Include []string `json:"include"`
			Exclude []string `json:"exclude"`
			Type    []string `json:"type"`
		} `json:"scope"`
		Artifacts []struct {
			ID      string `json:"id"`
			Version string `json:"version"`
			Type    string `json:"type"`
			Layer   string `json:"layer"`
		} `json:"artifacts"`
	}
	if err := json.Unmarshal([]byte(got), &envelope); err != nil {
		t.Fatalf("printJSON output not valid JSON: %v\n%s", err, got)
	}
	if envelope.Harness != "claude-code" || envelope.Profile != "finance-team" || envelope.Target != "/tmp/proj" {
		t.Errorf("envelope = %+v", envelope)
	}
	if len(envelope.Scope.Include) != 1 || envelope.Scope.Include[0] != "finance/**" || len(envelope.Scope.Type) != 2 {
		t.Errorf("scope = %+v", envelope.Scope)
	}
	if len(envelope.Artifacts) != 2 {
		t.Fatalf("artifacts = %+v", envelope.Artifacts)
	}
	if envelope.Artifacts[1].Version != "2.1.0" || envelope.Artifacts[1].Type != "skill" || envelope.Artifacts[0].Layer != "personal" {
		t.Errorf("artifact fields = %+v", envelope.Artifacts)
	}
	// The non-spec "files" key is gone.
	if strings.Contains(got, "\"files\"") || strings.Contains(got, "\"adapter\"") {
		t.Errorf("envelope still carries adapter/files keys:\n%s", got)
	}
	// Spec: §7.5.8 — a run that computes no listing carries listing: null.
	if !strings.Contains(got, "\"listing\": null") {
		t.Errorf("envelope lacks listing: null:\n%s", got)
	}
}

func TestPrintHuman_IncludesAdapterAndArtifacts(t *testing.T) {
	got := captureStdout(t, func() {
		printHuman(&sync.Result{
			Adapter: "claude-code",
			Target:  "/tmp/proj",
			Artifacts: []sync.ArtifactResult{
				{ID: "personal/a", Layer: "personal", Files: []string{".claude/agents/a.md"}},
			},
		}, true)
	})
	for _, want := range []string{
		"(dry-run; nothing written)",
		"adapter: claude-code",
		"target:  /tmp/proj",
		"personal/a",
		"[personal]",
		".claude/agents/a.md",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("printHuman output missing %q\n--- got ---\n%s", want, got)
		}
	}
}

// captureStdout is defined in config_test.go and shared across the package.

// --- subcommand --help and missing-arg exit-code tests --- //

func TestSubcommands_HelpExitsZero(t *testing.T) {
	for name, cmd := range map[string]func([]string) int{
		"loginCmd":              loginCmd,
		"logoutCmd":             logoutCmd,
		"signCmd":               signCmd,
		"verifyCmd":             verifyCmd,
		"quotaCmd":              quotaCmd,
		"impactCmd":             impactCmd,
		"lintCmd":               lintCmd,
		"syncCmd":               syncCmd,
		"syncOverrideCmd":       syncOverrideCmd,
		"syncSaveAsCmd":         syncSaveAsCmd,
		"adminGrantCmd":         adminGrantCmd,
		"adminRevokeCmd":        adminRevokeCmd,
		"adminShowEffectiveCmd": adminShowEffectiveCmd,
		"adminReembedCmd":       adminReembedCmd,
		"adminEraseCmd":         adminEraseCmd,
		"adminRetentionCmd":     adminRetentionCmd,
	} {
		t.Run(name+"_help", func(t *testing.T) {
			withStderr(t, func() {
				if code := cmd([]string{"--help"}); code != 0 {
					t.Errorf("%s(--help) = %d, want 0", name, code)
				}
			})
		})
	}
}

func TestDispatchers_NoArgsExit2_HelpExit0(t *testing.T) {
	for name, cmd := range map[string]func([]string) int{
		"cacheCmd":        cacheCmd,
		"configCmd":       configCmd,
		"layerCmd":        layerCmd,
		"profileCmd":      profileCmd,
		"domainCmd":       domainCmd,
		"artifactCmd":     artifactCmd,
		"adminRuntimeCmd": adminRuntimeCmd,
	} {
		t.Run(name+"_noargs", func(t *testing.T) {
			withStderr(t, func() {
				if code := cmd(nil); code != 2 {
					t.Errorf("%s(nil) = %d, want 2", name, code)
				}
			})
		})
		t.Run(name+"_help", func(t *testing.T) {
			withStderr(t, func() {
				if code := cmd([]string{"help"}); code != 0 {
					t.Errorf("%s(help) = %d, want 0", name, code)
				}
			})
		})
		t.Run(name+"_unknown", func(t *testing.T) {
			withStderr(t, func() {
				if code := cmd([]string{"definitelynotacommand"}); code != 2 {
					t.Errorf("%s(unknown) = %d, want 2", name, code)
				}
			})
		})
	}
}

func TestSubcommands_MissingRegistryExits2(t *testing.T) {
	// Each of these requires --registry. Without the env var or flag
	// set, they should exit 2 before touching the network. Isolate the
	// config scopes (§7.5.2) so a developer's real ~/.podium/sync.yaml or a
	// project sync.yaml in a parent directory cannot resolve a registry and
	// turn the expected exit-2 into a network attempt.
	t.Setenv("PODIUM_REGISTRY", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	t.Chdir(t.TempDir())
	cases := map[string][]string{
		"logoutCmd":       nil,
		"quotaCmd":        nil,
		"impactCmd":       {"some/id"},
		"adminGrantCmd":   {"alice"},
		"adminRevokeCmd":  {"alice"},
		"adminReembedCmd": nil,
	}
	type cmdEntry struct {
		fn   func([]string) int
		args []string
	}
	entries := map[string]cmdEntry{
		"logoutCmd":       {logoutCmd, cases["logoutCmd"]},
		"quotaCmd":        {quotaCmd, cases["quotaCmd"]},
		"impactCmd":       {impactCmd, cases["impactCmd"]},
		"adminGrantCmd":   {adminGrantCmd, cases["adminGrantCmd"]},
		"adminRevokeCmd":  {adminRevokeCmd, cases["adminRevokeCmd"]},
		"adminReembedCmd": {adminReembedCmd, cases["adminReembedCmd"]},
	}
	for name, e := range entries {
		t.Run(name, func(t *testing.T) {
			withStderr(t, func() {
				if code := e.fn(e.args); code != 2 {
					t.Errorf("%s = %d, want 2", name, code)
				}
			})
		})
	}
}

func TestImpactCmd_NoArgsExits2(t *testing.T) {
	t.Setenv("PODIUM_REGISTRY", "http://127.0.0.1:1")
	withStderr(t, func() {
		if code := impactCmd(nil); code != 2 {
			t.Errorf("impactCmd(nil) = %d, want 2", code)
		}
	})
}

func TestAdminEraseCmd_NoArgsExits2(t *testing.T) {
	withStderr(t, func() {
		if code := adminEraseCmd(nil); code != 2 {
			t.Errorf("adminEraseCmd(nil) = %d, want 2", code)
		}
	})
}

func TestAdminRetentionCmd_NoPolicyExits2(t *testing.T) {
	withStderr(t, func() {
		if code := adminRetentionCmd(nil); code != 2 {
			t.Errorf("adminRetentionCmd(nil) = %d, want 2", code)
		}
	})
}

func TestAdminReembedCmd_ArtifactWithoutVersionExits2(t *testing.T) {
	t.Setenv("PODIUM_REGISTRY", "http://127.0.0.1:1")
	withStderr(t, func() {
		if code := adminReembedCmd([]string{"--artifact", "foo"}); code != 2 {
			t.Errorf("adminReembedCmd(--artifact only) = %d, want 2", code)
		}
	})
}

func TestSignCmd_MissingHashExits2(t *testing.T) {
	withStderr(t, func() {
		if code := signCmd(nil); code != 2 {
			t.Errorf("signCmd(nil) = %d, want 2", code)
		}
	})
}

func TestVerifyCmd_MissingFieldsExits2(t *testing.T) {
	withStderr(t, func() {
		if code := verifyCmd(nil); code != 2 {
			t.Errorf("verifyCmd(nil) = %d, want 2", code)
		}
	})
}

func TestSignCmd_RoundTripWithNoopProvider(t *testing.T) {
	out := captureStdout(t, func() {
		withStderr(t, func() {
			rc := signCmd([]string{
				"--provider", "noop",
				"--content-hash", "sha256:" + strings.Repeat("a", 64),
			})
			if rc != 0 {
				t.Errorf("signCmd rc = %d, want 0", rc)
			}
		})
	})
	if out == "" {
		t.Errorf("expected signCmd to emit an envelope on stdout; got empty")
	}
}

func TestLoginCmd_MissingIssuerExits2(t *testing.T) {
	t.Setenv("PODIUM_REGISTRY", "http://127.0.0.1:1")
	t.Setenv("PODIUM_OAUTH_AUTHORIZATION_ENDPOINT", "")
	withStderr(t, func() {
		if code := loginCmd(nil); code != 2 {
			t.Errorf("loginCmd(nil) = %d, want 2", code)
		}
	})
}

func TestDomainSearchCmd_NoQueryExits2(t *testing.T) {
	t.Setenv("PODIUM_REGISTRY", "http://127.0.0.1:1")
	withStderr(t, func() {
		if code := domainSearch(nil); code != 2 {
			t.Errorf("domainSearch(nil) = %d, want 2", code)
		}
	})
}

func TestArtifactShowCmd_NoArgsExits2(t *testing.T) {
	t.Setenv("PODIUM_REGISTRY", "http://127.0.0.1:1")
	withStderr(t, func() {
		if code := artifactShow(nil); code != 2 {
			t.Errorf("artifactShow(nil) = %d, want 2", code)
		}
	})
}

func TestDomainAnalyze_MissingRegistryExits2(t *testing.T) {
	t.Setenv("PODIUM_REGISTRY", "")
	withStderr(t, func() {
		if code := domainAnalyze(nil); code != 2 {
			t.Errorf("domainAnalyze(nil) = %d, want 2", code)
		}
	})
}

// withStderr swaps os.Stderr for a discard pipe so noisy validation
// errors don't clutter the test output.
func withStderr(t *testing.T, fn func()) {
	t.Helper()
	orig := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("Pipe: %v", err)
	}
	os.Stderr = w
	defer func() {
		os.Stderr = orig
		_ = w.Close()
		go func() { _, _ = io.Copy(io.Discard, r); _ = r.Close() }()
	}()
	fn()
}
