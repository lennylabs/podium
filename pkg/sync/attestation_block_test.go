package sync

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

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
		"defaults:\n  attestation:\n    policy: require\n    policy_file: p.json\n    trusted_root_file: r.json\n    root_max_age: 24h\n    overlay: deny\n    pin_signers: true\n    layer_roots: {team: skills, other: docs}\n",
		"defaults: {}\n", "defaults:\n  attestation:\n", "defaults:\n  attestation: ~\n", "defaults:\n  attestation:\n    policy: ~\n",
		"defaults:\n  attestation: require\n",
		"defaults:\n  attestation:\n    polcy: require\n",
		"defaults:\n  attestation:\n    policy: [require]\n",
		"defaults:\n  attestation:\n    overlay: maybe\n",
		"defaults:\n  attestation:\n    layer_roots: {a: 1}\n",
		"defaults:\n  attestation:\n    layer_roots: {Team: skills}\n",
		"defaults:\n  attestation:\n    layer_roots: {overlay: skills}\n",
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

// decodeBlock parses a sync.yaml body read from path and decodes its
// attestation block through Defaults.AttestationBlock.
func decodeBlock(t *testing.T, path, body string) (*AttestationBlock, error) {
	t.Helper()
	cfg := &SyncConfig{}
	if err := yaml.Unmarshal([]byte(body), cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return cfg.Defaults.AttestationBlock(path)
}

// Spec: §7.5.2, §4.7.11 (User sources of the MCP server) — the
// defaults.attestation block decodes its keys, resolves a relative path
// against the directory of its file and keeps an absolute one, and an absent
// or null block or key is unset.
func TestAttestationBlock_Decode(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, ".podium", "sync.yaml")
	abs := filepath.Join(dir, "abs.json")
	got, err := decodeBlock(t, path, `defaults:
  registry: http://x
  attestation:
    policy: require
    policy_file: ../p.json
    trusted_root_file: `+abs+`
    root_max_age: 24h
    overlay: deny
    layer_roots: {team: skills, other: docs}
    pin_signers: true
`)
	want := &AttestationBlock{Path: path, Policy: attest.ModeRequire, PolicyFile: filepath.Join(dir, "p.json"), TrustedRootFile: abs,
		RootMaxAge: 24 * time.Hour, RootMaxAgeSet: true, Overlay: OverlayDeny, LayerRoots: map[string]string{"team": "skills", "other": "docs"}, PinSigners: true}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("decode = %+v, %v", got, err)
	}
	if got, err := decodeBlock(t, path, "defaults:\n  attestation:\n    policy_file: p.json\n"); err != nil || got.PolicyFile != filepath.Join(dir, ".podium", "p.json") {
		t.Errorf("relative policy_file = %+v, %v", got, err)
	}
	for _, body := range []string{"defaults: {}\n", "defaults:\n  attestation:\n", "defaults:\n  attestation: ~\n"} {
		if got, err := decodeBlock(t, path, body); err != nil || got != nil {
			t.Errorf("%q: %+v, %v, want no block", body, got, err)
		}
	}
	if got, err := decodeBlock(t, path, "defaults:\n  attestation:\n    policy: ~\n"); err != nil || got == nil || !reflect.DeepEqual(*got, AttestationBlock{Path: path}) {
		t.Errorf("a null policy = %+v, %v, want an empty block", got, err)
	}
}

// Spec: §7.5.2, §4.7.11 (User sources of the MCP server) — a block that is
// not a mapping, an unknown key, a key twice, and a value of another type
// are refused: an empty or unknown policy, an empty or negative root_max_age
// or one with surrounding spaces, an empty policy_file or trusted_root_file,
// a key that is a sequence, a non-boolean pin_signers, a layer given twice,
// and a layer_roots key that is no string.
func TestAttestationBlock_Refusals(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "sync.yaml")
	for _, body := range []string{
		"defaults:\n  attestation: require\n",
		"defaults:\n  attestation:\n    polcy: require\n",
		"defaults:\n  attestation:\n    policy: [require]\n",
		"defaults:\n  attestation:\n    overlay: maybe\n",
		"defaults:\n  attestation:\n    layer_roots: [a]\n",
		"defaults:\n  attestation:\n    layer_roots: {a: 1}\n",
		"defaults:\n  attestation:\n    layer_roots: {a: x, a: y}\n",
		"defaults:\n  attestation:\n    layer_roots: {123: skills}\n",
		"defaults:\n  attestation:\n    pin_signers: \"true\"\n",
		"defaults:\n  attestation:\n    policy: \"\"\n",
		"defaults:\n  attestation:\n    policy: strict\n",
		"defaults:\n  attestation:\n    root_max_age: \"\"\n",
		"defaults:\n  attestation:\n    root_max_age: \" 24h\"\n",
		"defaults:\n  attestation:\n    root_max_age: -1h\n",
		"defaults:\n  attestation:\n    policy_file: \"\"\n",
		"defaults:\n  attestation:\n    trusted_root_file: \"\"\n",
		"defaults:\n  attestation:\n    ? [a]\n    : b\n",
		"defaults:\n  attestation:\n    policy: warn\n    policy: none\n",
	} {
		if _, err := decodeBlock(t, path, body); err == nil || !strings.Contains(err.Error(), "defaults.attestation") {
			t.Errorf("%q: err = %v", body, err)
		}
	}
}

// Spec: §7.5.2 (YAML anchors and aliases) — the key check refuses an anchor
// or an alias before it reads a key, so it never follows an alias.
func TestCheckKnownKeys_RefusesAnchors(t *testing.T) {
	t.Parallel()
	err := CheckKnownKeys([]byte("listing_budgets: &a {}\ndefaults: *a\n"))
	if !errors.Is(err, ErrYAMLAnchor) || !strings.Contains(err.Error(), "line 1: anchor &a") {
		t.Errorf("an aliased defaults block: err = %v, want the anchor refused", err)
	}
}

// Spec: §4.6 (Layer IDs), §7.5.2 — a layer_roots key that breaks the layer
// ID rule names no layer, so the block does not load and the error leads with
// config.attestation_policy_unavailable.
func TestAttestationBlock_LayerRootsKeyBreaksTheRule(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "sync.yaml")
	for _, key := range []string{"Team", "team finance", "overlay"} {
		body := "defaults:\n  attestation:\n    layer_roots: {\"" + key + "\": skills}\n"
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadAttestationBlock(path); err == nil || !strings.Contains(err.Error(), attest.CodePolicyUnavailable) {
			t.Errorf("key %q: %v, want a refusal with %s", key, err, attest.CodePolicyUnavailable)
		}
	}
}
