//go:build unix

package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/sync"
)

// machineInputs returns loader inputs whose machine file lies in a
// directory of the test, checked with the test user as a trusted owner,
// because a test cannot create files that root owns.
func machineInputs(t *testing.T, env map[string]string, home, body string, mode os.FileMode, stderr *bytes.Buffer) syncAttestationInputs {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "podium")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, sync.MachineConfigName)
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	in := syncInputs(env, home, "", stderr)
	in.machine = sync.MachineFileOptions{Dir: dir, TrustedUIDs: []uint32{uint32(os.Getuid())}, AllowSticky: true}
	return in
}

// writeUserSync writes ~/.podium/sync.yaml under a new home.
func writeUserSync(t *testing.T, body string) string {
	t.Helper()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".podium"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".podium", "sync.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

// Spec: §7.5 (Author attestation), §4.7.11 (Machine file) — podium sync
// reads the checked machine file as a user source: its default mode is a
// floor that the environment does not lower, its policy file applies, and
// its user-only keys combine with the user's file: the stricter overlay
// and the layer roots of both.
func TestLoadSyncAttestation_MachineFileIsAUserSource(t *testing.T) {
	h := sh.New(t)
	policyDir := t.TempDir()
	machinePolicy := writePolicyDir(t, h, policyDir, "machine.json", syncPolicyText(syncRule("finance/**", "require", sh.DefaultSAN, "github")))
	home := writeUserSync(t, "defaults:\n  attestation:\n    overlay: allow\n    layer_roots:\n      team: a\n")
	var stderr bytes.Buffer
	in := machineInputs(t, map[string]string{attestPolicyEnv: "none"}, home,
		"defaults:\n  attestation:\n    policy: warn\n    policy_file: "+machinePolicy+"\n    overlay: deny\n    pin_signers: true\n    layer_roots:\n      other: o\n", 0o644, &stderr)
	att, err := loadSyncAttestation(in)
	if err != nil {
		t.Fatal(err)
	}
	if r := att.Policy.Resolve("finance/x"); r.Mode != attest.ModeRequire || r.UserMode != attest.ModeRequire {
		t.Errorf("finance/x = %s, want the machine file's require rule as a user rule", r)
	}
	if r := att.Policy.Resolve("ops/x"); r.Mode != attest.ModeWarn {
		t.Errorf("ops/x = %s, want the machine default of warn", r)
	}
	if att.Overlay != sync.OverlayDeny || !att.PinSigners || !att.UserLayerRoots || att.LayerRoots["team"] != "a" || att.LayerRoots["other"] != "o" {
		t.Errorf("attestation = %+v", att)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q", stderr.String())
	}
}

// Spec: §7.5 (Author attestation) — the overlay value of the two user files
// is the stricter one, and a file that leaves it unset takes no part.
func TestLoadSyncAttestation_MachineOverlayCombination(t *testing.T) {
	for _, tc := range []struct{ user, machine, want string }{
		{"", "allow", "allow"}, {"deny", "allow", "deny"}, {"allow", "deny", "deny"}, {"allow", "", "allow"}, {"", "", ""},
	} {
		block := func(v string) string {
			if v == "" {
				return "defaults:\n  attestation:\n    policy: none\n"
			}
			return "defaults:\n  attestation:\n    overlay: " + v + "\n"
		}
		att, err := loadSyncAttestation(machineInputs(t, nil, writeUserSync(t, block(tc.user)), block(tc.machine), 0o644, &bytes.Buffer{}))
		if err != nil || att.Overlay != tc.want {
			t.Errorf("user %q, machine %q: overlay %q, %v; want %q", tc.user, tc.machine, att.Overlay, err, tc.want)
		}
	}
}

// Spec: §7.5 (Author attestation), §4.7.11 (Machine file) — a machine file
// that fails its check is ignored and reported with the machine_file
// warning text; one that passes and does not parse refuses the invocation,
// and so does a layer that the two user files map to different roots.
func TestLoadSyncAttestation_MachineFileRefusals(t *testing.T) {
	var stderr bytes.Buffer
	att, err := loadSyncAttestation(machineInputs(t, nil, "", "defaults:\n  attestation:\n    policy: require\n", 0o666, &stderr))
	if err != nil || att.Policy.AboveNone() {
		t.Fatalf("a writable machine file: %+v, %v", att, err)
	}
	if !strings.Contains(stderr.String(), attest.CodePolicyUnavailable+" (constraint machine_file)") {
		t.Errorf("stderr = %q, want the machine_file warning", stderr.String())
	}
	for name, in := range map[string]syncAttestationInputs{
		"parse":       machineInputs(t, nil, "", "defaults: [\n", 0o644, &bytes.Buffer{}),
		"block":       machineInputs(t, nil, "", "defaults:\n  attestation:\n    policy: strict\n", 0o644, &bytes.Buffer{}),
		"layer roots": machineInputs(t, nil, writeUserSync(t, "defaults:\n  attestation:\n    layer_roots: {team: a}\n"), "defaults:\n  attestation:\n    layer_roots: {team: b}\n", 0o644, &bytes.Buffer{}),
	} {
		if _, err := loadSyncAttestation(in); err == nil || !strings.Contains(err.Error(), attest.CodePolicyUnavailable) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	same := machineInputs(t, nil, writeUserSync(t, "defaults:\n  attestation:\n    layer_roots: {team: a}\n"), "defaults:\n  attestation:\n    layer_roots: {team: a}\n", 0o644, &bytes.Buffer{})
	if _, err := loadSyncAttestation(same); err != nil {
		t.Errorf("one root in both files: %v", err)
	}
}

// Spec: §7.5 (Author attestation), §4.7.11 (Machine file) — a rule of the
// machine file verifies public-good under the machine's trusted_root_file,
// and PODIUM_ATTESTATION_TRUSTED_ROOT_FILE does not replace it: a machine
// root that does not load refuses the invocation although the environment
// names one that does.
func TestLoadSyncAttestation_MachineRootIgnoresTheEnvironment(t *testing.T) {
	h := sh.New(t)
	pgRoot := writePolicyDir(t, h, t.TempDir(), "pg-root.json", string(h.TrustedRootJSON(sh.WithCTLogKey())))
	pg := writePolicyDir(t, h, t.TempDir(), "pg.json", syncPolicyText(syncRule("**", "require", sh.DefaultSAN, "public-good")))
	env := map[string]string{attestRootFileEnv: pgRoot}
	if _, err := loadSyncAttestation(machineInputs(t, env, "", "defaults:\n  attestation:\n    policy_file: "+pg+"\n    trusted_root_file: "+pgRoot+"\n", 0o644, &bytes.Buffer{})); err != nil {
		t.Fatalf("the machine's own root: %v", err)
	}
	_, err := loadSyncAttestation(machineInputs(t, env, "", "defaults:\n  attestation:\n    policy_file: "+pg+"\n    trusted_root_file: /nonexistent/root.json\n", 0o644, &bytes.Buffer{}))
	if err == nil || !strings.Contains(err.Error(), "/nonexistent/root.json") {
		t.Fatalf("a machine root that does not load = %v, want a refusal naming it", err)
	}
}

// Spec: §7.5 (Author attestation), §4.7.11 (Machine file, Maximum age) — a
// rule of the machine file with no trusted_root_file verifies public-good
// under the refreshed root with the machine's root_max_age, and the root
// file of the environment does not replace it.
func TestLoadSyncAttestation_MachineRefreshedRoot(t *testing.T) {
	h := sh.New(t)
	prev := attestTUFMirror
	attestTUFMirror = "http://127.0.0.1:1"
	t.Cleanup(func() { attestTUFMirror = prev })
	pgRoot := writePolicyDir(t, h, t.TempDir(), "pg-root.json", string(h.TrustedRootJSON(sh.WithCTLogKey())))
	pg := writePolicyDir(t, h, t.TempDir(), "pg.json", syncPolicyText(syncRule("**", "require", sh.DefaultSAN, "public-good")))
	for _, block := range []string{"    root_max_age: 1h\n", ""} {
		in := machineInputs(t, map[string]string{attestRootFileEnv: pgRoot, attestRootTimeoutEnv: "2s"}, "",
			"defaults:\n  attestation:\n    policy_file: "+pg+"\n"+block, 0o644, &bytes.Buffer{})
		in.home = t.TempDir()
		att, err := loadSyncAttestation(in)
		if err != nil {
			t.Fatal(err)
		}
		inst, ok := att.Policy.Resolve("x").Matches[0].File.Instance(sign.PublicGoodInstance)
		if !ok {
			t.Fatal("no public-good instance")
		}
		// The embedded copy of a source build has no root time, so it is
		// older than the 1h limit and than the default of 90 days. The
		// environment's root file, which loads, is not the root in use.
		if _, err := inst.Root.AttestationRoot(context.Background()); !errors.Is(err, sign.ErrAttestationRootStale) {
			t.Errorf("%q: root = %v, want the refreshed root, stale", block, err)
		}
	}
}

// Spec: §7.5 (Author attestation) — review round 1 of #271 (F3): a
// workspace that is the home directory is the user's own file, so podium
// sync reads no ~/.podium/sync.local.yaml as a repository source, as
// podium-mcp does.
func TestLoadSyncAttestation_HomeWorkspaceLocalFileNotRead(t *testing.T) {
	home := writeUserSync(t, "defaults:\n  attestation:\n    policy: warn\n")
	if err := os.WriteFile(filepath.Join(home, ".podium", "sync.local.yaml"), []byte("defaults:\n  attestation:\n    policy: require\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	att, err := loadSyncAttestation(syncInputs(nil, home, home, &bytes.Buffer{}))
	if err != nil {
		t.Fatal(err)
	}
	if got := att.Policy.Resolve("x").Mode; got != attest.ModeWarn {
		t.Errorf("mode = %s, want warn from the user's file alone", got)
	}
}

// Spec: §7.5 (Author attestation), §4.7.11 (Root copy) — review round 1 of
// #271 (F4): with no home directory, a rule of the machine file that names
// public-good and sets no trusted_root_file loads, with the refreshed TUF
// state kept in memory.
func TestLoadSyncAttestation_MachinePublicGoodNoHome(t *testing.T) {
	h := sh.New(t)
	pg := writePolicyDir(t, h, t.TempDir(), "pg.json", syncPolicyText(syncRule("**", "require", sh.DefaultSAN, "public-good")))
	prev := attestTUFMirror
	attestTUFMirror = "http://127.0.0.1:1"
	t.Cleanup(func() { attestTUFMirror = prev })
	in := machineInputs(t, map[string]string{attestRootTimeoutEnv: "1s"}, "", "defaults:\n  attestation:\n    policy_file: "+pg+"\n", 0o644, &bytes.Buffer{})
	att, err := loadSyncAttestation(in)
	if err != nil {
		t.Fatalf("no home: %v", err)
	}
	if _, ok := att.Policy.Resolve("x").Matches[0].File.Instance(sign.PublicGoodInstance); !ok {
		t.Fatal("no public-good instance")
	}
}
