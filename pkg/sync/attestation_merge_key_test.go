package sync

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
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
