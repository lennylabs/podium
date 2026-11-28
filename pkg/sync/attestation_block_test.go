package sync

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/lennylabs/podium/pkg/attest"
)

// Spec: §7.5 (Author attestation), §4.7.11 (Machine file) — a consumer that
// has parsed a sync.yaml decodes its block through Defaults.AttestationBlock
// with the rules of ReadAttestationBlock, so podium-mcp, the machine file,
// and podium sync read one block one way.
func TestDefaultsAttestationBlock_MatchesTheFileReader(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "sync.yaml")
	for _, body := range []string{
		"defaults:\n  attestation:\n    policy: require\n    policy_file: p.json\n    trusted_root_file: r.json\n    root_max_age: 24h\n    overlay: deny\n    pin_signers: true\n    layer_roots: {team: skills, other: &r docs}\n",
		"x: &mode warn\ndefaults:\n  attestation:\n    policy: *mode\n",
		"x: &blk {policy: none}\ndefaults:\n  attestation: *blk\n",
		"defaults: {}\n", "defaults:\n  attestation:\n", "defaults:\n  attestation: ~\n", "defaults:\n  attestation:\n    policy: ~\n",
		"defaults:\n  attestation: require\n",
		"defaults:\n  attestation:\n    polcy: require\n",
		"defaults:\n  attestation:\n    policy: [require]\n",
		"defaults:\n  attestation:\n    overlay: maybe\n",
		"defaults:\n  attestation:\n    layer_roots: {a: 1}\n",
		"defaults:\n  attestation:\n    policy: a\n    policy: b\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		want, wantErr := ReadAttestationBlock(path)
		var cfg SyncConfig
		if err := yaml.Unmarshal([]byte(body), &cfg); err != nil {
			t.Fatalf("%q: %v", body, err)
		}
		got, err := cfg.Defaults.AttestationBlock(path)
		if (err == nil) != (wantErr == nil) || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: Defaults.AttestationBlock = %+v, %v; ReadAttestationBlock = %+v, %v", body, got, err, want, wantErr)
		}
		if err != nil && !strings.Contains(err.Error(), attest.CodePolicyUnavailable) {
			t.Errorf("%q: %v does not lead with the code", body, err)
		}
	}
}

// Spec: §4.7.11 (Policy sources), §7.5 (Author attestation) — the keys that
// take effect from a user source alone are reported when a block sets them,
// layer_roots among them.
func TestAttestationBlock_UserOnlyKeys(t *testing.T) {
	t.Parallel()
	b := &AttestationBlock{TrustedRootFile: "/r", RootMaxAgeSet: true, Overlay: OverlayDeny, LayerRoots: map[string]string{"a": "b"}, Policy: attest.ModeRequire}
	if got := b.UserOnlyKeys(); !slices.Equal(got, []string{"trusted_root_file", "root_max_age", "overlay", "layer_roots"}) {
		t.Errorf("UserOnlyKeys = %v", got)
	}
	if got := (&AttestationBlock{Policy: attest.ModeRequire, PolicyFile: "/p"}).UserOnlyKeys(); len(got) != 0 {
		t.Errorf("UserOnlyKeys of a block of repository keys = %v", got)
	}
}

// Spec: §4.7.11 (Known keys), §7.5.2 — a key outside the schema at the top
// level or under defaults is refused and named, so a misplaced or
// misspelled protective block is not dropped; every schema key passes.
func TestCheckKnownKeys(t *testing.T) {
	t.Parallel()
	for body, key := range map[string]string{
		"attestation:\n  policy: require\n":                 `"attestation"`,
		"defaults:\n  attestations:\n    policy: require\n": `"defaults.attestations"`,
		"default:\n  attestation:\n    policy: require\n":   `"default"`,
	} {
		if err := CheckKnownKeys([]byte(body)); err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("%q: err = %v, want %s named", body, err, key)
		}
	}
	all := "defaults:\n  registry: x\n  harness: none\n  target: t\n  profile: p\n  identity: i\n  verify_signatures: always\n" +
		"  on_unparseable: keep\n  min_server_version: 0.1.0\n  attestation: {policy: none}\nlisting_budgets: {}\nprofiles: {}\ntargets: []\n"
	for _, body := range []string{all, "", "defaults: [\n", "- a\n", "defaults: x\n", "d: &a {x: 1}\ndefaults: *a\n"} {
		err := CheckKnownKeys([]byte(body))
		if (body == "d: &a {x: 1}\ndefaults: *a\n") != (err != nil) {
			t.Errorf("%q: err = %v", body, err)
		}
	}
}
