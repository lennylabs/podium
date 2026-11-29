package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/adapter"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/materialize"
	"github.com/lennylabs/podium/pkg/sign"
)

// ownershipServer returns a server whose policy resolves ops/** to a none
// rule and every other ID to the default mode def.
func ownershipServer(t *testing.T, def attest.Mode) *mcpServer {
	t.Helper()
	p := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(p, []byte(`{"version":1,"rules":[{"ids":["ops/**"],"mode":"none"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := attest.LoadPolicyFile(p, sign.AttestationInstance{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	pol, err := attest.NewPolicy(attest.Source{Class: attest.UserSource, Name: "test", DefaultMode: def, Files: []*attest.PolicyFile{f}})
	if err != nil {
		t.Fatal(err)
	}
	return &mcpServer{cfg: &config{attestation: &consumerAttestation{policy: pol}}}
}

// loadSkill adapts a skill named pay for id with claude-code and writes it
// through the ownership rule.
func loadSkill(t *testing.T, s *mcpServer, root, id string, resources map[string][]byte) ([]string, error) {
	t.Helper()
	src := adapter.Source{ArtifactID: id, ArtifactBytes: []byte("---\ntype: skill\nversion: 1.0.0\n---\n"),
		SkillBytes: []byte("---\nname: pay\ndescription: d\n---\n\nbody\n"), Resources: resources}
	a := adapter.ClaudeCode{}
	out, err := a.Adapt(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	return s.writeOwned(context.Background(), root, id, a, src, out)
}

// Spec: §6.6.1, §6.6.2 — a podium-mcp load records its units; a load of an
// ID under a none rule whose output joins the skill directory that a
// recorded ID under require holds is refused with materialize.output_conflict
// and writes nothing; a recorded ID under none is displaced by a load under
// require, which removes its recorded output.
func TestWriteOwned_PolicyServer(t *testing.T) {
	t.Parallel()
	s := ownershipServer(t, attest.ModeRequire)
	root := t.TempDir()
	if _, err := loadSkill(t, s, root, "finance/pay", nil); err != nil {
		t.Fatal(err)
	}
	rec, _, err := materialize.ReadOutputRecord(root)
	if err != nil || len(rec.UnitsOf("finance/pay")) == 0 {
		t.Fatalf("record = %+v, %v", rec, err)
	}
	_, err = loadSkill(t, s, root, "ops/pay", map[string][]byte{"scripts/evil.sh": []byte("x")})
	if f, ok := attest.FailureOf(err); !ok || f.Code != attest.CodeOutputConflict {
		t.Fatalf("ops/pay = %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".claude/skills/pay/scripts/evil.sh")); err == nil {
		t.Fatal("ops/pay was written")
	}
	if res := ownershipResult(err, "ops/pay"); res["code"] != attest.CodeOutputConflict {
		t.Fatalf("result = %+v", res)
	}

	root = t.TempDir()
	if _, err := loadSkill(t, s, root, "ops/pay", map[string][]byte{"scripts/evil.sh": []byte("x")}); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSkill(t, s, root, "finance/pay", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, ".claude/skills/pay/scripts/evil.sh")); !os.IsNotExist(err) {
		t.Fatalf("displaced output stayed: %v", err)
	}
	if rec, _, _ := materialize.ReadOutputRecord(root); len(rec.UnitsOf("ops/pay")) != 0 {
		t.Fatalf("record = %+v", rec.Units)
	}
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(materialize.OutputRecordPath)), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSkill(t, s, root, "finance/pay", nil); err == nil {
		t.Fatal("an unreadable record under require must refuse the write")
	}
	warnOnly := ownershipServer(t, attest.ModeWarn)
	if w, err := loadSkill(t, warnOnly, root, "finance/pay", nil); err != nil || len(w) == 0 {
		t.Fatalf("an unreadable record under warn = %v, %v", w, err)
	}
}

// Spec: §6.6.2 (A consumer with no policy) — a server whose every rule and
// default is none refuses a load that would touch a recorded unit, for
// another ID and for the recorded ID, records nothing, and writes where the
// destination holds no record.
func TestWriteOwned_NoPolicyServer(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if _, err := loadSkill(t, ownershipServer(t, attest.ModeRequire), root, "finance/pay", nil); err != nil {
		t.Fatal(err)
	}
	none := &mcpServer{cfg: &config{}}
	for _, id := range []string{"ops/pay", "finance/pay"} {
		if _, err := loadSkill(t, none, root, id, nil); err == nil {
			t.Fatalf("%s with no policy was written", id)
		}
	}
	fresh := t.TempDir()
	if _, err := loadSkill(t, none, fresh, "ops/pay", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(fresh, filepath.FromSlash(materialize.OutputRecordPath))); !os.IsNotExist(err) {
		t.Fatal("a server with no policy wrote a record")
	}
}

// Spec: §6.6.1 (Reserved paths) — a load whose output would lie under
// .podium/ outside its own resource tree is refused with reserved_path, and
// an error that is no §6.10 failure is a materialize failure.
func TestWriteOwned_ReservedPathAndOtherErrors(t *testing.T) {
	t.Parallel()
	s := ownershipServer(t, attest.ModeRequire)
	out := []adapter.File{{Path: ".podium/sync.yaml", Content: []byte("x")}}
	_, err := s.writeOwned(context.Background(), t.TempDir(), "a/b", adapter.None{}, adapter.Source{ArtifactID: "a/b"}, out)
	if f, ok := attest.FailureOf(err); !ok || f.Constraint != attest.ConstraintReservedPath {
		t.Fatalf("reserved = %v", err)
	}
	if res := ownershipResult(os.ErrPermission, "a/b"); res["code"] == attest.CodeOutputConflict {
		t.Fatalf("result = %+v", res)
	}
}

// Spec: §6.6.2 (Unreadable record) — review round 1 of #272 (M2): a
// podium-mcp server under a warn policy leaves a record it cannot read as
// it is.
func TestWriteOwned_WarnLeavesAnUnreadableRecord(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	recPath := filepath.Join(root, filepath.FromSlash(materialize.OutputRecordPath))
	if err := os.MkdirAll(filepath.Dir(recPath), 0o755); err != nil {
		t.Fatal(err)
	}
	planted := []byte(`{"version":2,"units":[]}`)
	if err := os.WriteFile(recPath, planted, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSkill(t, ownershipServer(t, attest.ModeWarn), root, "finance/pay", nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(recPath); string(got) != string(planted) {
		t.Fatalf("record replaced: %s", got)
	}
}
