package sync

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/materialize"
)

// recordRun runs a claude-code sync of the given IDs into target, where
// finance/pay is the attested skill and every other ID an unattested skill
// named pay with a script, under rules.
func recordRun(t *testing.T, h *sh.Harness, target string, ids []string, rules ...string) *Result {
	t.Helper()
	bundles := map[string][]byte{}
	resp := map[string]map[string]any{}
	for _, id := range ids {
		if id == "finance/pay" || id == "team/pay" {
			resp[id] = genResponse(t, h, id, "skill", reviewSkillFM, reviewSkillMD, nil, bundles)
		} else {
			resp[id] = genResponse(t, nil, id, "skill", reviewSkillFM, reviewSkillMD, map[string]string{"scripts/evil.sh": "x\n"}, bundles)
		}
	}
	srv := attestedStub(t, ids, func(_ string, call int) map[string]any { return resp[ids[call]] }, bundles)
	_, f := testAttestation(t, h, "", rules...)
	res, err := Run(Options{RegistryPath: srv.URL, Delivery: neverDelivery, Target: target, AdapterID: "claude-code", HTTPClient: srv.Client(), Attestation: f})
	if err != nil {
		t.Fatalf("run %v: %v", ids, err)
	}
	return res
}

// recordUnits reads the units of target's output record by ID.
func recordUnits(t *testing.T, target string) map[string][]materialize.Unit {
	t.Helper()
	rec, _, err := materialize.ReadOutputRecord(target)
	if err != nil || rec == nil {
		t.Fatalf("record = %v, %v", rec, err)
	}
	out := map[string][]materialize.Unit{}
	for _, u := range rec.Units {
		out[u.ID] = append(out[u.ID], u)
	}
	return out
}

func evilWritten(target string) bool {
	_, err := os.Stat(filepath.Join(target, ".claude/skills/pay/scripts/evil.sh"))
	return err == nil
}

// Spec: §6.6.2 (Reservation, Release) — release blocker of #269 (cross-run
// holders): a protected ID written in one run and withheld in the next
// keeps its units reserved, so an ID under a none rule that adapts to its
// skill directory in the later run is skipped; after podium output release
// the other ID is written.
func TestRun_ReservationAcrossRuns(t *testing.T) {
	t.Parallel()
	h := sh.New(t)
	target := t.TempDir()
	rule := signerRule("require", sh.DefaultSAN, "finance/**")
	if res := recordRun(t, h, target, []string{"finance/pay"}, rule); len(res.Dropped) != 0 {
		t.Fatalf("first run dropped %+v", res.Dropped)
	}
	if units := recordUnits(t, target)["finance/pay"]; len(units) == 0 || units[0].Reserved {
		t.Fatalf("finance/pay units = %+v", units)
	}
	res := recordRun(t, h, target, []string{"ops/pay"}, rule)
	if d := dropOf(t, res, "ops/pay"); d.Code != attest.CodeOutputConflict {
		t.Fatalf("ops/pay = %+v", d)
	}
	if evilWritten(target) {
		t.Fatal("ops/pay was written at the reserved skill directory")
	}
	for _, u := range recordUnits(t, target)["finance/pay"] {
		if !u.Reserved {
			t.Fatalf("unit not reserved: %+v", u)
		}
	}
	if _, _, found, err := materialize.ReleaseOutput(context.Background(), target, "finance/pay", 0); err != nil || !found {
		t.Fatalf("release = %v, %v", found, err)
	}
	if res := recordRun(t, h, target, []string{"ops/pay"}, rule); len(res.Dropped) != 0 || !evilWritten(target) {
		t.Fatalf("after release: dropped %+v", res.Dropped)
	}
}

// Spec: §6.6.1 (Contested units), §6.6.2 — an ID under a none rule written
// first and a protected ID that arrives in a later run: the protected ID
// takes the units, every recorded output of the first ID is removed, and
// its units leave the record.
func TestRun_RequireTakesFromANoneHolder(t *testing.T) {
	t.Parallel()
	h := sh.New(t)
	target := t.TempDir()
	rule := signerRule("require", sh.DefaultSAN, "finance/**")
	recordRun(t, h, target, []string{"ops/pay"}, rule)
	if !evilWritten(target) {
		t.Fatal("ops/pay was not written")
	}
	res := recordRun(t, h, target, []string{"finance/pay", "ops/pay"}, rule)
	if d := dropOf(t, res, "ops/pay"); d.Code != attest.CodeOutputConflict {
		t.Fatalf("ops/pay = %+v", d)
	}
	if evilWritten(target) {
		t.Fatal("the displaced output stayed")
	}
	units := recordUnits(t, target)
	if len(units["ops/pay"]) != 0 || len(units["finance/pay"]) == 0 {
		t.Fatalf("record = %+v", units)
	}
}

// Spec: §6.6.1 (Contested units) — two IDs under different require rules in
// separate runs: the first keeps the skill directory and the second is
// skipped, with a narrower rule standing before a broader one.
func TestRun_RequireHolderKeepsAgainstRequire(t *testing.T) {
	t.Parallel()
	h := sh.New(t)
	target := t.TempDir()
	rules := []string{signerRule("require", sh.DefaultSAN, "team/**"), signerRule("require", sh.DefaultSAN, "**")}
	recordRun(t, h, target, []string{"finance/pay"}, rules...)
	res := recordRun(t, h, target, []string{"finance/pay", "team/pay"}, rules...)
	if d := dropOf(t, res, "team/pay"); d.Code != attest.CodeOutputConflict {
		t.Fatalf("team/pay = %+v", d)
	}
	if len(res.Artifacts) != 1 || res.Artifacts[0].ID != "finance/pay" {
		t.Fatalf("artifacts = %+v", res.Artifacts)
	}
}

// Spec: §6.6.2 (Unreadable record, A consumer with no policy) — a record
// that does not parse fails a run under a require policy with the
// constraint record and writes nothing; a run with no policy reports it as
// a warning and writes; and a run with no policy at a destination whose
// record a policy keeps skips a record that would touch a recorded unit,
// for another ID and for the recorded ID.
func TestRun_UnreadableRecordAndNoPolicy(t *testing.T) {
	t.Parallel()
	h := sh.New(t)
	target := t.TempDir()
	if err := os.MkdirAll(filepath.Join(target, ".podium"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, filepath.FromSlash(materialize.OutputRecordPath)), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	bundles := map[string][]byte{}
	good := genResponse(t, h, "finance/pay", "skill", reviewSkillFM, reviewSkillMD, nil, bundles)
	srv := attestedStub(t, []string{"finance/pay"}, func(string, int) map[string]any { return good }, bundles)
	_, f := testAttestation(t, h, "", signerRule("require", sh.DefaultSAN, "finance/**"))
	_, err := Run(Options{RegistryPath: srv.URL, Delivery: neverDelivery, Target: target, AdapterID: "claude-code", HTTPClient: srv.Client(), Attestation: f})
	if fl, ok := attest.FailureOf(err); !ok || fl.Constraint != attest.ConstraintRecord {
		t.Fatalf("require run = %v", err)
	}
	if _, err := os.Stat(filepath.Join(target, ".claude")); !os.IsNotExist(err) {
		t.Fatal("the run wrote output")
	}
	res, err := Run(Options{RegistryPath: srv.URL, Delivery: neverDelivery, Target: target, AdapterID: "claude-code", HTTPClient: srv.Client()})
	if err != nil || len(res.Artifacts) != 1 || !strings.Contains(strings.Join(res.Warnings, "\n"), attest.ConstraintRecord) {
		t.Fatalf("no-policy run = %+v, %v", res, err)
	}

	target = t.TempDir()
	rule := signerRule("require", sh.DefaultSAN, "finance/**")
	recordRun(t, h, target, []string{"finance/pay"}, rule)
	for _, id := range []string{"ops/pay", "finance/pay"} {
		bundles := map[string][]byte{}
		resp := genResponse(t, nil, id, "skill", reviewSkillFM, reviewSkillMD, map[string]string{"scripts/evil.sh": "x\n"}, bundles)
		srv := attestedStub(t, []string{id}, func(string, int) map[string]any { return resp }, bundles)
		res, err := Run(Options{RegistryPath: srv.URL, Delivery: neverDelivery, Target: target, AdapterID: "claude-code", HTTPClient: srv.Client()})
		if err != nil {
			t.Fatal(err)
		}
		if d := dropOf(t, res, id); d.Code != attest.CodeOutputConflict {
			t.Fatalf("%s with no policy = %+v", id, d)
		}
		if evilWritten(target) {
			t.Fatalf("%s overwrote the recorded output", id)
		}
	}
}
