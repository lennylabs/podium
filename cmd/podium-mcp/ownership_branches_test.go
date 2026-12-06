//go:build unix

package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/materialize"
	"github.com/lennylabs/podium/pkg/sign"
)

// plantRecord writes the output record of root.
func plantRecord(t *testing.T, root, body string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(materialize.OutputRecordPath))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Spec: §6.6.1, §6.6.2 — branches of the podium-mcp write: a nil policy
// resolves every ID to none; a lock that is a symbolic link fails the load
// with the constraint record; a contest whose stricter mode is warn is a
// warning; a write that fails is returned; a displaced holder whose
// recorded file is a symbolic link keeps it, with a warning; and units of
// the record that break the rule for recorded paths are warnings, also for
// a server with no policy, which reports an unreadable record as a warning.
func TestWriteOwned_Branches(t *testing.T) {
	t.Parallel()
	if m, rule := resolveRule(nil)("x"); m != attest.ModeNone || rule != "default" {
		t.Errorf("nil policy = %s %s", m, rule)
	}
	req := ownershipServer(t, attest.ModeRequire)
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".podium"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", filepath.Join(root, filepath.FromSlash(materialize.OutputLockPath))); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSkill(t, req, root, "finance/pay", nil); err == nil {
		t.Fatal("a linked lock was accepted")
	}

	warn := ownershipServer(t, attest.ModeWarn)
	root = t.TempDir()
	if _, err := loadSkill(t, warn, root, "finance/pay", nil); err != nil {
		t.Fatal(err)
	}
	if w, err := loadSkill(t, warn, root, "ops/pay", nil); err != nil || !strings.Contains(strings.Join(w, ";"), attest.CodeOutputConflict) {
		t.Fatalf("warn contest = %v, %v", w, err)
	}

	root = t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".claude/skills/pay/SKILL.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSkill(t, req, root, "finance/pay", nil); err == nil {
		t.Fatal("a write over a directory succeeded")
	}

	root = t.TempDir()
	if _, err := loadSkill(t, req, root, "ops/pay", map[string][]byte{"scripts/x.sh": []byte("x")}); err != nil {
		t.Fatal(err)
	}
	x := filepath.Join(root, ".claude/skills/pay/scripts/x.sh")
	if err := os.Remove(x); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", x); err != nil {
		t.Fatal(err)
	}
	if w, err := loadSkill(t, req, root, "finance/pay", nil); err != nil || !strings.Contains(strings.Join(w, ";"), attest.ConstraintRecordedPath) {
		t.Fatalf("displacement of a linked file = %v, %v", w, err)
	}

	none := &mcpServer{cfg: &config{}}
	root = t.TempDir()
	plantRecord(t, root, `{"version":1,"units":[{"kind":"file","path":"GIT~1/x","id":"a","reserved":false}]}`)
	if w, err := loadSkill(t, none, root, "ops/pay", nil); err != nil || !strings.Contains(strings.Join(w, ";"), attest.ConstraintRecordedPath) {
		t.Fatalf("invalid unit = %v, %v", w, err)
	}
	root = t.TempDir()
	plantRecord(t, root, "{")
	if w, err := loadSkill(t, none, root, "ops/pay", nil); err != nil || !strings.Contains(strings.Join(w, ";"), attest.ConstraintRecord) {
		t.Fatalf("unreadable record with no policy = %v, %v", w, err)
	}
}

// Spec: §6.6 step 5, §6.6.2 (A consumer with no policy) — a load_artifact
// whose output would touch a unit of the destination's record is refused
// with materialize.output_conflict and writes nothing.
func TestLoadArtifact_RefusedByTheOutputRecord(t *testing.T) {
	t.Parallel()
	respBody := loadArtifactJSON(t, map[string]any{
		"id": "acme/widget", "type": "agent", "version": "1.0.0",
		"manifest_body": "body", "frontmatter": "---\ntype: agent\n---\n",
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(respBody))
	}))
	defer srv.Close()
	dest := t.TempDir()
	s := newTestServer(t, &config{registry: srv.URL, harness: "none", materializeRoot: dest, verifyPolicy: sign.PolicyNever})
	plantRecord(t, dest, `{"version":1,"units":[{"kind":"directory","path":"acme/widget","id":"acme/widget","reserved":true}]}`)
	got := s.loadArtifact(map[string]any{"id": "acme/widget"})
	m, _ := got.(map[string]any)
	if m["code"] != attest.CodeOutputConflict {
		t.Fatalf("load = %v", got)
	}
	if _, err := os.Stat(filepath.Join(dest, "acme", "widget", "ARTIFACT.md")); err == nil {
		t.Fatal("the refused load wrote its output")
	}
}
