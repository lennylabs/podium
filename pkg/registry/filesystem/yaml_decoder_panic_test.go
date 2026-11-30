package filesystem

import (
	"errors"
	"testing"
	"testing/fstest"

	"github.com/lennylabs/podium/internal/testharness"
)

// decoderPanicConfig is a config file that is valid YAML and that makes
// yaml.v3 panic: the sequence [k] is a key of the root mapping, which also
// holds a merge key, and the merge code hashes every key of that mapping.
const decoderPanicConfig = "<<: {multi_layer: true}\n? [k]\n: v\n"

// Spec: §13.11.1 — a .registry-config that the YAML decoder cannot process
// fails Open with ErrConfigInvalid (config.invalid).
// Matrix: §6.10 (config.invalid)
func TestOpen_RegistryConfigDecoderPanic(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	testharness.WriteTree(t, root, testharness.WriteTreeOption{Path: ".registry-config", Content: decoderPanicConfig})
	if _, err := Open(root); !errors.Is(err, ErrConfigInvalid) {
		t.Fatalf("Open err = %v, want ErrConfigInvalid", err)
	}
}

// Spec: §4.7.11 (Visibility of a path-bootstrapped layer), §4.6 — a
// .layer-config that a layer author controls and that the YAML decoder
// cannot process does not parse: Open fails with ErrConfigInvalid, and an
// ingest cycle reads it as a declared visibility that admits no caller.
func TestLayerConfig_DecoderPanic(t *testing.T) {
	t.Parallel()
	body := "<<: {visibility: {public: true}}\n? [k]\n: v\n"
	root := t.TempDir()
	testharness.WriteTree(t, root,
		testharness.WriteTreeOption{Path: ".layer-config", Content: body},
		testharness.WriteTreeOption{Path: "x/ARTIFACT.md", Content: "---\ntype: agent\nversion: 1.0.0\ndescription: d\n---\nbody\n"},
	)
	if _, err := Open(root); !errors.Is(err, ErrConfigInvalid) {
		t.Fatalf("Open err = %v, want ErrConfigInvalid", err)
	}
	dv, err := ReadDirectoryVisibility(fstest.MapFS{LayerConfigFile: {Data: []byte(body)}})
	if err != nil || !dv.Declared || !dv.Malformed || dv.Visibility.Public {
		t.Fatalf("ReadDirectoryVisibility = %+v, %v, want a malformed declaration that admits no caller", dv, err)
	}
}
