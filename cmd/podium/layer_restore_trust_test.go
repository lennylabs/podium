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
// trust_require_types, and trust_layer_root of the layer object of --id,
// clearing each that the object omits or holds as null, with
// reset_attestation_mark and, when the object holds an attested_commit and
// its source_type is not local, that commit as to_commit, and no other trust
// or record member of the object. A local layer's commit is not sent.
func TestLayerUpdateCmd_RestoreTrustFrom(t *testing.T) {
	commit := strings.Repeat("a", 40)
	for _, c := range []struct {
		name, id, file, want string
	}{
		{"git layer with a commit", "finance", `{
  "id": "finance",
  "source_type": "git",
  "trust_mode": "require",
  "trust_requirements": [{"signers": [{"issuer": "i", "identity": "alice@acme.com", "source_repository": "https://github.com/acme/finance"}]}],
  "trust_require_types": null,
  "trust_layer_root": "",
  "attestation_mark": "2026-11-20T09:00:00Z",
  "attested_commit": "` + commit + `",
  "attestation_status": "ok"
}
`, `{"reset_attestation_mark":true,"to_commit":"` + commit + `","trust_layer_root":"","trust_mode":"require",` +
			`"trust_require_types":[],"trust_requirements":[{"signers":[{"identity":"alice@acme.com","issuer":"i","source_repository":"https://github.com/acme/finance"}]}]}`},
		{"layer with no policy", "plain", `{"id": "plain", "source_type": "git", "trust_mode": null, "trust_layer_root": null, "attested_commit": null}`,
			`{"reset_attestation_mark":true,"trust_layer_root":"","trust_mode":"","trust_require_types":[],"trust_requirements":[]}`},
		{"local layer with a commit", "notes", `{"id": "notes", "source_type": "local", "trust_mode": "warn", "trust_require_types": ["skill"],
  "trust_layer_root": "skills", "attested_commit": "` + strings.Repeat("B", 40) + `"}`,
			`{"reset_attestation_mark":true,"trust_layer_root":"skills","trust_mode":"warn","trust_require_types":["skill"],"trust_requirements":[]}`},
	} {
		reg := newCredentialFlagsRegistry(t)
		if code, stderr := runLayerCommand(t, layerUpdate, "--id", c.id, "--restore-trust-from", writeLayerFile(t, c.file)); code != 0 {
			t.Fatalf("%s: restore exit %d: %s", c.name, code, stderr)
		}
		if got := bodyJSON(t, reg.onlyBody(t)); got != c.want {
			t.Errorf("%s: body\n%s\nwant\n%s", c.name, got, c.want)
		}
	}
}

// Spec: §7.3.1 (Layer CLI) — `podium layer update --restore-trust-from`
// reads only a layer object of the layer --id names, recognized by a string
// id equal to --id and a non-empty string source_type. It exits 1 before any
// request, with a message that names the problem, for content that is not
// one JSON object, an object it does not recognize, a member of the wrong
// type, and an attested_commit it would send that is not 40 or 64 lowercase
// hexadecimal digits. These cover an empty object, the output of `podium
// layer list`, a requirements file, and the object of another layer.
func TestLayerUpdateCmd_RestoreTrustFromRefusals(t *testing.T) {
	reg := newCredentialFlagsRegistry(t)
	for _, c := range []struct {
		name, file, msg string
	}{
		{"empty file", ``, "holds no single JSON object"},
		{"invalid JSON", `not json`, "holds no single JSON object"},
		{"array", `[{"id": "finance", "source_type": "git"}]`, "holds no single JSON object"},
		{"null", `null`, "holds null"},
		{"trailing data", `{"id": "finance", "source_type": "git"} {}`, "holds no single JSON object"},
		{"empty object", `{}`, "has no id"},
		{"layer list output", `{"layers": [{"id": "finance", "source_type": "git"}]}`, "has no id"},
		{"requirements file", `{"trust_requirements": [{"signers": [{"issuer": "i", "identity": "alice@acme.com"}]}]}`, "has no id"},
		{"another layer", `{"id": "other", "source_type": "git"}`, `layer object of "other", and --id names "finance"`},
		{"id of another case", `{"id": "Finance", "source_type": "git"}`, `layer object of "Finance"`},
		{"non-string id", `{"id": 7, "source_type": "git"}`, "id is not a string"},
		{"no source_type", `{"id": "finance"}`, "has no source_type"},
		{"empty source_type", `{"id": "finance", "source_type": ""}`, "has no source_type"},
		{"non-string source_type", `{"id": "finance", "source_type": 1}`, "source_type is not a string"},
		{"non-string trust_mode", `{"id": "finance", "source_type": "git", "trust_mode": 3}`, "trust_mode is not a string"},
		{"non-array requirements", `{"id": "finance", "source_type": "git", "trust_requirements": "x"}`, "trust_requirements is not of the type"},
		{"non-string types", `{"id": "finance", "source_type": "git", "trust_require_types": [1]}`, "trust_require_types is not of the type"},
		{"non-string commit", `{"id": "finance", "source_type": "git", "attested_commit": true}`, "attested_commit is not a string"},
		{"upper-case commit", `{"id": "finance", "source_type": "git", "attested_commit": "` + strings.Repeat("A", 40) + `"}`, "40 or 64 lowercase"},
		{"short commit", `{"id": "finance", "source_type": "git", "attested_commit": "abc123"}`, "40 or 64 lowercase"},
	} {
		code, stderr := runLayerCommand(t, layerUpdate, "--id", "finance", "--restore-trust-from", writeLayerFile(t, c.file))
		if code != 1 || !strings.Contains(stderr, c.msg) {
			t.Errorf("%s: exit %d, stderr %q", c.name, code, stderr)
		}
	}
	if got := reg.requests(); len(got) != 0 {
		t.Errorf("refused files sent %v", got)
	}
}

// Spec: §7.3.1 (Layer CLI), §4.7.11 (Mark reset) — `podium layer update
// --reset-attestation-mark --to-commit <sha>` sends both members beside the
// policy flags. A misuse of the flags exits 2 before any flag reads a file:
// --to-commit alone, --restore-trust-from with no file, and
// --restore-trust-from beside a trust flag or a reset flag, a
// --trust-public-key whose file is missing included. A file the command
// cannot read exits 1. No refused invocation sends a request.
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
	saved := writeLayerFile(t, `{"id": "finance", "source_type": "git"}`)
	absent := filepath.Join(t.TempDir(), "absent")
	for _, c := range []struct {
		args []string
		code int
		msg  string
	}{
		{[]string{"--to-commit", commit}, 2, "--to-commit is only valid with --reset-attestation-mark"},
		{[]string{"--reset-attestation-mark=false", "--to-commit", commit}, 2, "--to-commit is only valid with --reset-attestation-mark"},
		{[]string{"--restore-trust-from", ""}, 2, "--restore-trust-from names no file"},
		{[]string{"--restore-trust-from", saved, "--trust", "warn", "--clear-trust-require-types"}, 2,
			"cannot be combined with --clear-trust-require-types, --trust"},
		{[]string{"--restore-trust-from", saved, "--reset-attestation-mark", "--to-commit", commit}, 2,
			"cannot be combined with --reset-attestation-mark, --to-commit"},
		{[]string{"--restore-trust-from", saved, "--trust-public-key", absent + ".pem"}, 2, "cannot be combined with --trust-public-key"},
		{[]string{"--restore-trust-from", absent + ".json"}, 1, "read the --restore-trust-from file"},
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
