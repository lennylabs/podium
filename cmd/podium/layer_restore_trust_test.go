package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeLayerFile writes content to a fresh file and returns its path.
func writeLayerFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "layer.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write layer file: %v", err)
	}
	return path
}

// bodyJSON encodes a request body for comparison.
func bodyJSON(t *testing.T, body map[string]any) string {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Spec: §7.3.1 (Layer CLI), §4.7.11 (Mark reset) — `podium layer update
// --restore-trust-from <file>` sends the trust_mode, trust_requirements,
// trust_require_types, and trust_layer_root of a layer object, clearing each
// that the object omits or holds as null, with reset_attestation_mark and,
// when the object holds an attested_commit, that commit as to_commit, and
// no other trust or record member of the object.
func TestLayerUpdateCmd_RestoreTrustFrom(t *testing.T) {
	reg := newCredentialFlagsRegistry(t)
	commit := strings.Repeat("a", 40)
	saved := writeLayerFile(t, `{
  "id": "finance",
  "source_type": "git",
  "trust_mode": "require",
  "trust_requirements": [{"signers": [{"issuer": "i", "identity": "alice@acme.com", "source_repository": "https://github.com/acme/finance"}]}],
  "trust_require_types": null,
  "trust_layer_root": "",
  "attestation_mark": "2026-11-20T09:00:00Z",
  "attested_commit": "`+commit+`",
  "attestation_status": "ok"
}
`)
	if code, stderr := runLayerCommand(t, layerUpdate, "--id", "finance", "--restore-trust-from", saved); code != 0 {
		t.Fatalf("restore exit %d: %s", code, stderr)
	}
	want := `{"reset_attestation_mark":true,"to_commit":"` + commit + `","trust_layer_root":"","trust_mode":"require",` +
		`"trust_require_types":[],"trust_requirements":[{"signers":[{"identity":"alice@acme.com","issuer":"i","source_repository":"https://github.com/acme/finance"}]}]}`
	if got := bodyJSON(t, reg.onlyBody(t)); got != want {
		t.Errorf("body\n%s\nwant\n%s", got, want)
	}

	reg = newCredentialFlagsRegistry(t)
	bare := writeLayerFile(t, `{"id": "plain", "trust_mode": null, "trust_layer_root": null, "attested_commit": null}`)
	if code, stderr := runLayerCommand(t, layerUpdate, "--id", "plain", "--restore-trust-from", bare); code != 0 {
		t.Fatalf("restore of a layer with no policy exit %d: %s", code, stderr)
	}
	want = `{"reset_attestation_mark":true,"trust_layer_root":"","trust_mode":"","trust_require_types":[],"trust_requirements":[]}`
	if got := bodyJSON(t, reg.onlyBody(t)); got != want {
		t.Errorf("body\n%s\nwant\n%s", got, want)
	}
}

// Spec: §7.3.1 (Layer CLI), §4.7.11 (Mark reset) — `podium layer update
// --reset-attestation-mark --to-commit <sha>` sends both members beside the
// policy flags, --to-commit alone is a usage error, and --restore-trust-from
// beside a trust flag or a reset flag is a usage error. A file the command
// cannot read or decode exits 1. No refused invocation sends a request.
func TestLayerUpdateCmd_ResetFlags(t *testing.T) {
	reg := newCredentialFlagsRegistry(t)
	commit := strings.Repeat("b", 40)
	if code, stderr := runLayerCommand(t, layerUpdate, "--id", "finance", "--trust", "warn", "--reset-attestation-mark", "--to-commit", commit); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if got, want := bodyJSON(t, reg.onlyBody(t)), `{"reset_attestation_mark":true,"to_commit":"`+commit+`","trust_mode":"warn"}`; got != want {
		t.Errorf("body %s, want %s", got, want)
	}

	reg = newCredentialFlagsRegistry(t)
	saved := writeLayerFile(t, `{"id": "finance"}`)
	for _, c := range []struct {
		args []string
		code int
		msg  string
	}{
		{[]string{"--to-commit", commit}, 2, "--to-commit is only valid with --reset-attestation-mark"},
		{[]string{"--restore-trust-from", saved, "--trust", "warn", "--clear-trust-require-types"}, 2,
			"cannot be combined with --clear-trust-require-types, --trust"},
		{[]string{"--restore-trust-from", saved, "--reset-attestation-mark", "--to-commit", commit}, 2,
			"cannot be combined with --reset-attestation-mark, --to-commit"},
		{[]string{"--restore-trust-from", filepath.Join(t.TempDir(), "absent.json")}, 1, "read the --restore-trust-from file"},
		{[]string{"--restore-trust-from", writeLayerFile(t, "not json")}, 1, "decode the layer object"},
		{[]string{"--restore-trust-from", writeLayerFile(t, "null")}, 1, "holds null"},
		{[]string{"--restore-trust-from", writeLayerFile(t, `{"trust_mode": 3}`)}, 1, "trust_mode is not a string"},
		{[]string{"--restore-trust-from", writeLayerFile(t, `{"attested_commit": true}`)}, 1, "attested_commit is not a string"},
	} {
		code, stderr := runLayerCommand(t, layerUpdate, append([]string{"--id", "finance"}, c.args...)...)
		if code != c.code || !strings.Contains(stderr, c.msg) {
			t.Errorf("%v: exit %d, stderr %q", c.args, code, stderr)
		}
	}
	if got := reg.requests(); len(got) != 0 {
		t.Errorf("refused invocations sent %v", got)
	}
}
