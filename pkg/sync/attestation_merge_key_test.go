package sync

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/lennylabs/podium/pkg/attest"
)

// Spec: §7.5.2 (defaults.attestation) — review round 1 of #271 (F2): the
// two entry points of the decoder read one block from one file, also where a
// merge key supplies defaults or attestation, from a mapping or a sequence,
// with a key of the mapping itself taking precedence over a merged one.
func TestAttestationBlock_MergeKeysReadAlike(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := filepath.Join(dir, "sync.yaml")
	for _, body := range []string{
		"defaults:\n  <<: {attestation: {policy: require}}\n",
		"base: &b {attestation: {policy: warn}}\ndefaults:\n  <<: *b\n",
		"x: &x {registry: r}\ny: &y {attestation: {policy: require}}\ndefaults:\n  <<: [*x, *y]\n",
		"y: &y {attestation: {policy: require}}\ndefaults:\n  <<: *y\n  attestation: {policy: warn}\n",
		"<<: {defaults: {attestation: {policy: require}}}\n",
		"defaults:\n  <<: {registry: r}\n",
	} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		a, aerr := ReadAttestationBlock(p)
		var cfg SyncConfig
		if err := yaml.Unmarshal([]byte(body), &cfg); err != nil {
			t.Fatalf("%q: %v", body, err)
		}
		b, berr := cfg.Defaults.AttestationBlock(p)
		if (aerr == nil) != (berr == nil) || !reflect.DeepEqual(a, b) {
			t.Errorf("%q: ReadAttestationBlock = %+v, %v; Defaults.AttestationBlock = %+v, %v", body, a, aerr, b, berr)
		}
	}
}

// Spec: §7.5.2 (defaults.attestation) — re-review of #271: a sync.yaml that
// gives defaults twice, attestation twice under defaults, or any key twice
// in one mapping does not load, so the first of two blocks is never taken.
func TestReadAttestationBlock_RepeatedKeys(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "sync.yaml")
	for _, body := range []string{
		"defaults:\n  attestation:\n    policy: none\ndefaults:\n  attestation:\n    policy: require\n",
		"defaults:\n  attestation:\n    policy: none\n  attestation:\n    policy: require\n",
		"profiles:\n  a: {}\n  a: {}\n",
		"x: &a {k: 1, k: 2}\ndefaults: {attestation: *a}\n",
	} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadAttestationBlock(p); err == nil {
			t.Errorf("%q loaded", body)
		}
	}
	if err := os.WriteFile(p, []byte("a: &a {policy: warn}\ndefaults:\n  attestation: *a\n  registry: r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err := ReadAttestationBlock(p); err != nil || b == nil {
		t.Errorf("an alias used once = %+v, %v", b, err)
	}
}

// Spec: §7.5.2 (defaults.attestation) — review round 3 of #271: the one
// repeated-key check that every consumer runs counts a repeated merge key
// and a repeat in a mapping no reader decodes, and passes a file that
// repeats nothing or does not parse (the parser reports that).
func TestCheckRepeatedKeys(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		"defaults:\n  <<: {attestation: {policy: none}}\n  <<: {attestation: {policy: require}}\n",
		"profiles:\n  p:\n    x: {k: 1, k: 2}\n",
	} {
		if err := CheckRepeatedKeys([]byte(body)); err == nil {
			t.Errorf("%q passed", body)
		}
	}
	for _, body := range []string{"defaults: {attestation: {policy: warn}}\n", "defaults: [\n", ""} {
		if err := CheckRepeatedKeys([]byte(body)); err != nil {
			t.Errorf("%q = %v", body, err)
		}
	}
}

// Spec: §7.5.2 (defaults.attestation) — Python SDK review of #271: a
// sync.yaml whose aliases or merge keys form a cycle is refused with
// config.attestation_policy_unavailable by every reader, rather than
// recursing until the stack overflows. yaml.v3 parses each of the
// self-referencing forms below into a yaml.Node without an error; a cycle
// written with an alias to an anchor defined later ("a: &a {<<: *b}" before
// "b: &b {<<: *a}") is refused by yaml.v3 at parse time as an unknown
// anchor, so the two-node cycle is written with the inner node nested.
func TestAttestationReaders_RefuseAliasCycles(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "sync.yaml")
	for _, body := range []string{
		"defaults: &d\n  <<: *d\n",
		"a: &a {x: &b {<<: *a}}\ndefaults: *b\n",
		"a: &a [*a]\ndefaults: {attestation: {policy: warn}}\n",
		"defaults: &d {attestation: *d}\n",
		"a: &a {<<: *b}\nb: &b {<<: *a}\ndefaults: *a\n",
	} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadAttestationBlock(p); err == nil || !strings.Contains(err.Error(), attest.CodePolicyUnavailable) {
			t.Errorf("%q: ReadAttestationBlock = %v", body, err)
		}
		var doc yaml.Node
		if yaml.Unmarshal([]byte(body), &doc) != nil {
			continue
		}
		if err := CheckRepeatedKeys([]byte(body)); err == nil {
			t.Errorf("%q: CheckRepeatedKeys passed", body)
		}
		if err := CheckKnownKeys([]byte(body)); err == nil {
			t.Errorf("%q: CheckKnownKeys passed", body)
		}
		if n := lookupMerged(doc.Content[0], "absent"); n != nil {
			t.Errorf("%q: lookupMerged = %v", body, n)
		}
	}
}
