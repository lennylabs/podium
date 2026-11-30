package sync

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/internal/yamlsafe"
	"github.com/lennylabs/podium/pkg/attest"
)

// decoderPanicSyncYAML is a sync.yaml that is valid YAML and that makes
// yaml.v3 panic: the mapping {a: b} is a key of a mapping that also holds a
// merge key, and the merge code hashes every key of that mapping.
const decoderPanicSyncYAML = "x: &s {a: 1}\ndefaults:\n  <<: *s\n  ? {a: b}\n"

// decoderPanicTopLevel is the same construct at the top level of a document,
// with a sequence as the key, so it reaches a reader that decodes the
// document root into a struct, such as the lock reader.
const decoderPanicTopLevel = "<<: {version: 2}\n? [k]\n: v\n"

// wantUnprocessable fails unless err is the error of a document the YAML
// decoder cannot process.
func wantUnprocessable(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, yamlsafe.ErrUnprocessable) {
		t.Fatalf("%s = %v, want an error wrapping yamlsafe.ErrUnprocessable", what, err)
	}
}

// Spec: §7.5.2 — a workspace sync.yaml that a cloned repository controls and
// that makes the YAML decoder panic does not parse. Every reader of the file
// returns an error rather than ending the process: the config readers of
// podium sync, and the attestation-block reader that podium sync, podium
// verify, and podium-mcp share, which refuses with
// config.attestation_policy_unavailable.
func TestSyncYAML_DecoderPanicIsAnError(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	path := filepath.Join(ws, ".podium", "sync.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(decoderPanicSyncYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := ReadConfigFile(path)
	wantUnprocessable(t, "ReadConfigFile", err)
	_, err = ReadConfig(ws)
	wantUnprocessable(t, "ReadConfig", err)
	_, err = readStateConfig(ws)
	wantUnprocessable(t, "readStateConfig", err)
	_, _, err = LoadMergedConfig(ws, t.TempDir())
	wantUnprocessable(t, "LoadMergedConfig", err)

	_, err = ReadAttestationBlock(path)
	if err == nil || !strings.HasPrefix(err.Error(), attest.CodePolicyUnavailable+": "+path+": "+yamlsafe.ErrUnprocessable.Error()) {
		t.Fatalf("ReadAttestationBlock = %v, want %s naming %s and the decoder failure", err, attest.CodePolicyUnavailable, path)
	}
}

// Spec: §7.5.3 — a committed lock file that makes the YAML decoder panic is a
// lock the release cannot read, and ReadLock returns an error.
func TestReadLock_DecoderPanicIsAnError(t *testing.T) {
	t.Parallel()
	target := t.TempDir()
	if err := os.MkdirAll(filepath.Join(target, ".podium"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, ".podium", "sync.lock"), []byte(decoderPanicTopLevel), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := ReadLock(target)
	wantUnprocessable(t, "ReadLock", err)
}

// Spec: §7.5.7 — podium profile edit over a profile that makes the YAML
// decoder panic fails with an error naming sync.yaml and writes nothing.
func TestEditProfile_DecoderPanicIsAnError(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	path := filepath.Join(ws, ".podium", "sync.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	body := "profiles:\n  p:\n    <<: {include: [a]}\n    ? [k]\n    : v\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := editProfileYAML(ProfileEditOptions{Target: ws, Profile: "p", AddInclude: []string{"b"}})
	wantUnprocessable(t, "editProfileYAML", err)
	if got, _ := os.ReadFile(path); string(got) != body {
		t.Errorf("sync.yaml after the failed edit = %q, want it unchanged", got)
	}
}
