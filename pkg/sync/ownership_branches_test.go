package sync

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/adapter"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/materialize"
)

// pathAdapter writes one file per artifact at the path that paths names for
// its ID, and fails for an ID that paths maps to "".
type pathAdapter struct{ paths map[string]string }

func (pathAdapter) ID() string { return "paths" }

func (a pathAdapter) Adapt(_ context.Context, src adapter.Source) ([]adapter.File, error) {
	p := a.paths[src.ArtifactID]
	if p == "" {
		return nil, errors.New("no path")
	}
	return []adapter.File{{Path: p, Content: []byte("x")}}, nil
}

func (pathAdapter) Units(context.Context, adapter.Source, []adapter.File) adapter.Units {
	return adapter.Units{}
}

// Spec: §6.6.1 (Reserved paths) — a record whose output would lie under
// .podium/ outside its own resource tree is skipped whole with
// reserved_path, and the other records are written; an adapter that fails
// fails the run.
func TestRun_ReservedPathSkipsTheRecord(t *testing.T) {
	t.Parallel()
	reg := adapter.NewRegistry()
	if err := reg.Register(pathAdapter{paths: map[string]string{"team/ok": "out/ok.txt", "team/bad": ".podium/sync.yaml"}}); err != nil {
		t.Fatal(err)
	}
	opts := Options{RegistryPath: agentRegistry(t, "team/ok", "team/bad"), Target: t.TempDir(), AdapterID: "paths", AdapterRegistry: reg}
	res, err := Run(opts)
	if err != nil {
		t.Fatal(err)
	}
	if d := dropOf(t, res, "team/bad"); d.Code != attest.CodeOutputConflict || d.Details["constraint"] != attest.ConstraintReservedPath {
		t.Fatalf("team/bad = %+v", d)
	}
	if len(res.Artifacts) != 1 || res.Artifacts[0].ID != "team/ok" {
		t.Fatalf("artifacts = %+v", res.Artifacts)
	}
	opts.RegistryPath = agentRegistry(t, "team/none")
	if _, err := Run(opts); err == nil || !strings.Contains(err.Error(), "no path") {
		t.Fatalf("a failing adapter = %v", err)
	}
}

// Spec: §6.6.1 (Contested units) — a contest whose stricter mode is warn is
// a warning of the run, and both records are written; an ID of the prior
// lock under a none rule that leaves the run leaves the record.
func TestRun_WarnContestAndANoneIDLeaving(t *testing.T) {
	t.Parallel()
	h := sh.New(t)
	target := t.TempDir()
	res := recordRun(t, h, target, []string{"finance/pay", "ops/pay"}, signerRule("warn", sh.DefaultSAN, "finance/**"))
	if len(res.Dropped) != 0 || !strings.Contains(strings.Join(res.Warnings, "\n"), attest.CodeOutputConflict) {
		t.Fatalf("warn contest: dropped %+v warnings %v", res.Dropped, res.Warnings)
	}
	recordRun(t, h, target, []string{"finance/pay"}, signerRule("warn", sh.DefaultSAN, "finance/**"))
	if units := recordUnits(t, target); len(units["ops/pay"]) != 0 {
		t.Fatalf("ops/pay stayed in the record: %+v", units)
	}
}

// Spec: §6.6.2 (Locking, Valid units, Recorded paths and removal) — a
// target whose lock is a symbolic link fails the run with the constraint
// record; units of the record that break the rule for recorded paths are
// warnings; and a displaced holder whose recorded file is a symbolic link
// keeps it, with a warning.
func TestRun_RecordLockAndInvalidUnits(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links")
	}
	h := sh.New(t)
	rule := signerRule("require", sh.DefaultSAN, "finance/**")
	target := t.TempDir()
	if err := os.MkdirAll(filepath.Join(target, ".podium"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", filepath.Join(target, filepath.FromSlash(materialize.OutputLockPath))); err != nil {
		t.Fatal(err)
	}
	bundles := map[string][]byte{}
	good := genResponse(t, h, "finance/pay", "skill", reviewSkillFM, reviewSkillMD, nil, bundles)
	srv := attestedStub(t, []string{"finance/pay"}, func(string, int) map[string]any { return good }, bundles)
	_, f := testAttestation(t, h, "", rule)
	_, err := Run(Options{RegistryPath: srv.URL, Delivery: neverDelivery, Target: target, AdapterID: "claude-code", HTTPClient: srv.Client(), Attestation: f})
	if fl, ok := attest.FailureOf(err); !ok || fl.Constraint != attest.ConstraintRecord {
		t.Fatalf("a linked lock = %v", err)
	}

	target = t.TempDir()
	recordRun(t, h, target, []string{"ops/pay"}, rule)
	evil := filepath.Join(target, ".claude/skills/pay/scripts/evil.sh")
	if err := os.Remove(evil); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", evil); err != nil {
		t.Fatal(err)
	}
	rec, _, err := materialize.ReadOutputRecord(target)
	if err != nil {
		t.Fatal(err)
	}
	rec.Units = append(rec.Units, materialize.Unit{Kind: materialize.UnitFile, Path: "GIT~1/index", ID: "ops/pay"})
	if err := materialize.WriteOutputRecord(target, rec); err != nil {
		t.Fatal(err)
	}
	res := recordRun(t, h, target, []string{"finance/pay"}, rule)
	warn := strings.Join(res.Warnings, "\n")
	if strings.Count(warn, attest.ConstraintRecordedPath) < 2 {
		t.Fatalf("warnings = %v", res.Warnings)
	}
	if _, err := os.Lstat(evil); err != nil {
		t.Fatalf("the linked file was removed: %v", err)
	}
}

// Spec: §6.6.2 (Locking) — a holder that lost the lock removes no
// displaced output, replaces no record, and fails with the constraint
// record.
func TestTargetRecord_LostLock(t *testing.T) {
	t.Parallel()
	target := t.TempDir()
	l, err := materialize.LockOutputRecord(context.Background(), target, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
	if err := os.Remove(filepath.Join(target, filepath.FromSlash(materialize.OutputLockPath))); err != nil {
		t.Fatal(err)
	}
	tr := &targetRecord{keep: true, lock: l, rec: &materialize.OutputRecord{Units: []materialize.Unit{{Kind: materialize.UnitFile, Path: "x", ID: "a"}}}}
	isRecord := func(err error) bool {
		f, ok := attest.FailureOf(err)
		return ok && f.Constraint == attest.ConstraintRecord
	}
	if err := tr.check(); !isRecord(err) {
		t.Fatalf("check = %v", err)
	}
	if err := tr.removeDisplaced(target, map[string]materialize.Conflict{"a": {}}, &Result{}); !isRecord(err) {
		t.Fatalf("removeDisplaced = %v", err)
	}
	if err := tr.update(target, nil, map[string]bool{}, nil, nil, map[string]bool{}, nil); !isRecord(err) {
		t.Fatalf("update = %v", err)
	}
}

// Spec: §6.6.1 (Contested units) — a record the attestation check refused
// under require that does not target the adapter blocks nothing, so an ID
// under none at its skill directory is written.
func TestRun_RefusedRecordOutsideTheAdapterBlocksNothing(t *testing.T) {
	t.Parallel()
	h := sh.New(t)
	bundles := map[string][]byte{}
	fm := "---\ntype: skill\nversion: 1.0.0\ndescription: lint the tree\ntarget_harnesses: [cursor]\n---\n"
	refused := genResponse(t, nil, "finance/pay", "skill", fm, reviewSkillMD, nil, bundles)
	other := genResponse(t, nil, "ops/pay", "skill", reviewSkillFM, reviewSkillMD, nil, bundles)
	opts := pairStub(t, []string{"finance/pay", "ops/pay"}, "finance/pay", refused, other, bundles)
	_, opts.Attestation = testAttestation(t, h, "", signerRule("require", sh.DefaultSAN, "finance/**"))
	opts.Target, opts.AdapterID = t.TempDir(), "claude-code"
	res, err := Run(*opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Artifacts) != 1 || res.Artifacts[0].ID != "ops/pay" {
		t.Fatalf("artifacts = %+v dropped %+v", res.Artifacts, res.Dropped)
	}
}
