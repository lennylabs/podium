package e2e

// End-to-end tests for the §4.7.11 timestamp option of a Sigstore instance
// (docs/signing-and-attestation/registry/trust-policy.md and
// consumers/attestation-policy.md): the registry's sigstore.instances
// timestamp and sigstore.public_good keys, their start refusals, the
// re-evaluation a restart with the option runs, and the consumer policy
// file's instance timestamp member in `podium sync`.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/registry/filesystem"
)

// signE2ELayerSETOnly signs the layer at dir with a bundle whose only time
// is the integrated time of a Rekor v1 signed entry timestamp, as GitHub
// Actions provenance for a public repository carries.
func signE2ELayerSETOnly(t *testing.T, h *sh.Harness, dir string) {
	t.Helper()
	content, err := filesystem.LayerContent(filesystem.Layer{ID: "team", Path: dir})
	if err != nil {
		t.Fatal(err)
	}
	subjects := []sh.Subject{{Name: ".podium/layer", SHA256: strings.TrimPrefix(attest.LayerDigest(content), "sha256:")}}
	for _, s := range content.Subjects {
		subjects = append(subjects, sh.Subject{Name: s.Name, SHA256: strings.TrimPrefix(s.Digest, "sha256:")})
	}
	bundle := h.DSSEBundle(sh.Statement(t, "https://slsa.dev/provenance/v1", subjects...), sh.WithSCT(), sh.WithRekorV1Entry())
	attDir := filepath.Join(dir, ".podium", "attestations")
	if err := os.MkdirAll(attDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeE2EFile(t, attDir, attest.BundleFileName(bundle), bundle)
}

// acmeRegistryYAML is a registry.yaml that defines the instance acme, with
// a transparency log and certificate transparency, and timestamp ts when it
// is not empty.
func acmeRegistryYAML(rootFile, ts string) []byte {
	body := "registry:\n  sigstore:\n    instances:\n      - name: acme\n        trusted_root: " + rootFile +
		"\n        transparency_log: true\n        certificate_transparency: true\n"
	if ts != "" {
		body += "        timestamp: " + ts + "\n"
	}
	return []byte(body)
}

// artifactOutcome reads the served attestation outcome of id.
func artifactOutcome(t *testing.T, env []string, id string) string {
	t.Helper()
	res := runPodium(t, "", env, "artifact", "show", id, "--json")
	cliWantExit(t, res, 0, "artifact show --json")
	var shown struct {
		AttestationOutcome struct {
			Outcome string `json:"outcome"`
		} `json:"attestation_outcome"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &shown); err != nil {
		t.Fatalf("artifact show: %v\n%s", err, res.Stdout)
	}
	return shown.AttestationOutcome.Outcome
}

// Spec: §4.7.11 (Timestamp option, Policy key, Re-evaluation), §13.12,
// §7.5 (Author attestation) — a layer whose bundle's only time is a signed
// entry timestamp on an instance with a transparency log is verified while
// the instance's timestamp is optional; a restart with timestamp: required
// re-evaluates it, so the artifact is served as failed and a reingest is
// refused; a consumer policy file whose instance sets timestamp: required
// refuses the record in `podium sync`, which accepts it under optional.
func TestTimestampOption_RegistryRestartAndSync(t *testing.T) {
	t.Parallel()
	h := sh.New(t)
	home := t.TempDir()
	layer := writeRegistry(t, map[string]string{"finance/ap/pay-invoice/ARTIFACT.md": agentArtifact("pay")})
	signE2ELayerSETOnly(t, h, layer)
	rootFile := writeE2EFile(t, home, "acme.json", h.TrustedRootJSON(sh.WithCTLogKey()))
	cfgPath := writeE2EFile(t, home, "registry.yaml", acmeRegistryYAML(rootFile, ""))
	srvEnv := []string{"HOME=" + home, "PODIUM_CONFIG_FILE=" + cfgPath, "PODIUM_INGEST_OFFLINE=true"}
	srv := startServerArgs(t, srvEnv, "serve", "--standalone")
	env := brEnv(srv.BaseURL)
	cliWantExit(t, runPodium(t, "", env, "layer", "register", "--id", "team", "--local", layer, "--trust", "require",
		"--trust-signer", sh.DefaultIssuer+"="+sh.DefaultSAN, "--trust-instance", "acme"), 0, "register")
	cliWantExit(t, runPodium(t, "", env, "layer", "reingest", "team"), 0, "reingest under optional")
	if got := artifactOutcome(t, env, "finance/ap/pay-invoice"); got != "verified" {
		t.Fatalf("outcome under optional %q", got)
	}

	clientHome := t.TempDir()
	policy := func(ts string) string {
		dir := t.TempDir()
		writeE2EFile(t, dir, "acme.json", h.TrustedRootJSON(sh.WithCTLogKey()))
		inst := `{"name":"acme","trusted_root_file":"acme.json","transparency_log":"required","certificate_transparency":"required"` + ts + `}`
		rule := `{"ids":["finance/**"],"mode":"require","requirements":[{"signers":[{"issuer":"` + sh.DefaultIssuer + `","identity":"` + sh.DefaultSAN + `","instance":"acme"}]}]}`
		return writeE2EFile(t, dir, "policy.json", []byte(`{"version":1,"instances":[`+inst+`],"rules":[`+rule+`]}`))
	}
	sync := func(policyFile string) cliResult {
		t.Helper()
		e := append([]string{"HOME=" + clientHome, "USERPROFILE=" + clientHome, "PODIUM_ATTESTATION_POLICY_FILE=" + policyFile}, env...)
		return runPodium(t, "", e, "sync", "--target", t.TempDir(), "--harness", "none")
	}
	cliWantExit(t, sync(policy(`,"timestamp":"optional"`)), 0, "sync under optional")
	res := sync(policy(`,"timestamp":"required"`))
	cliWantExit(t, res, 1, "sync under required")
	cliContains(t, res.Stderr, "rejected: finance/ap/pay-invoice", "rejected line")
	res = sync(policy(`,"timestamp":"always"`))
	cliWantExit(t, res, 2, "sync with an invalid timestamp")
	cliContains(t, res.Stderr, "config.attestation_policy_unavailable", "policy refusal")

	stopProc(srv.cmd)
	writeE2EFile(t, home, "registry.yaml", acmeRegistryYAML(rootFile, "required"))
	srv = startServerArgs(t, srvEnv, "serve", "--standalone")
	env = brEnv(srv.BaseURL)
	if got := artifactOutcome(t, env, "finance/ap/pay-invoice"); got != "failed" {
		t.Fatalf("outcome after the restart with required %q", got)
	}
	res = runPodium(t, "", env, "layer", "reingest", "team")
	cliWantExit(t, res, 1, "reingest under required")
}

// Spec: §13.12, §4.7.11 (Start checks) — a sigstore.public_good that is not
// a mapping, holds another member, or sets another timestamp, and a
// sigstore.instances timestamp of another value, refuse the start with
// config.invalid naming the key.
// Matrix: §6.10 (config.invalid)
func TestTimestampOption_StartRefusals(t *testing.T) {
	t.Parallel()
	h := sh.New(t)
	for name, tc := range map[string]struct{ body, want string }{
		"public_good scalar": {"registry:\n  sigstore:\n    public_good: required\n", "sigstore.public_good must be a mapping"},
		"public_good member": {"registry:\n  sigstore:\n    public_good:\n      timestamps: required\n", `unknown member "timestamps"`},
		"public_good value":  {"registry:\n  sigstore:\n    public_good:\n      timestamp: always\n", `sigstore.public_good.timestamp "always"`},
		"instance timestamp": {"", `timestamp "sometimes" is neither optional nor required`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			body := []byte(tc.body)
			if tc.body == "" {
				body = acmeRegistryYAML(writeE2EFile(t, home, "acme.json", h.TrustedRootJSON(sh.WithCTLogKey())), "sometimes")
			}
			cfgPath := writeE2EFile(t, home, "registry.yaml", body)
			res := runPodium(t, "", []string{"HOME=" + home, "PODIUM_CONFIG_FILE=" + cfgPath, "PODIUM_INGEST_OFFLINE=true"},
				"serve", "--standalone", "--bind", "127.0.0.1:0")
			out := res.Stdout + res.Stderr
			if res.Exit == 0 || !strings.Contains(out, "config.invalid") || !strings.Contains(out, tc.want) {
				t.Fatalf("exit %d, want config.invalid with %q:\n%s", res.Exit, tc.want, out)
			}
		})
	}
}
