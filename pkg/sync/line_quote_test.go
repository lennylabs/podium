package sync

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/clock"
	"github.com/lennylabs/podium/internal/testharness"
	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/adapter"
	"github.com/lennylabs/podium/pkg/attest"
)

// zwSyncID holds U+200B, a Cf character the §4.2 ID rule admits.
const (
	zwSyncID     = "finance/close/zw\u200bbooks"
	zwSyncQuoted = `"finance/close/zw\u200bbooks"`
)

// Spec: §4.2 (Artifact IDs in command output), §7.5.3 (Signer changes) — a
// signer change line quotes an ID that needs it and writes an ordinary ID as
// itself.
func TestSignerChangeString_QuotesID(t *testing.T) {
	if got := (SignerChange{ID: zwSyncID}).String(); got != zwSyncQuoted+": signers added [], removed []" {
		t.Errorf("String() = %q", got)
	}
	if got := (SignerChange{ID: "finance/a"}).String(); got != "finance/a: signers added [], removed []" {
		t.Errorf("String() = %q", got)
	}
}

// Spec: §4.2 (Artifact IDs in command output), §7.5.3 — the stale-file and
// refused-path lines write an ordinary ID as itself and quote an ID that
// needs it, and always quote the path, which comes from the lock or the
// package and is never written.
//
// Not parallel: the test swaps the process-wide os.Stderr.
func TestLockLines_QuoteIDsAndPaths(t *testing.T) {
	lock := &LockFile{Artifacts: []LockArtifact{
		{ID: zwSyncID, MaterializedPath: "../x"},
		{ID: "ops/lf", MaterializedPath: "../a\nb"},
		{MaterializedPath: "../noid"},
	}}
	stderr := captureStderr(t, func() { dropUnsafeLockPaths(lock) })
	for _, want := range []string{
		`skipping lock entry "../x" (id ` + zwSyncQuoted + "):",
		`skipping lock entry "../a\nb" (id ops/lf):`,
		`skipping lock entry "../noid": `,
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr = %q, want %q", stderr, want)
		}
	}
	stderr = captureStderr(t, func() {
		dropUnrecordablePaths(zwSyncID, []adapter.File{{Path: zwSyncID + `\x.md`}})
	})
	if want := `refusing to write "finance/close/zw\u200bbooks\\x.md" for ` + zwSyncQuoted + ":"; !strings.Contains(stderr, want) {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
	if strings.Contains(stderr, "\u200b") {
		t.Errorf("stderr holds a raw U+200B: %q", stderr)
	}
}

// Spec: §4.2 (Artifact IDs in command output), §7.5.5 — the redundant --add
// warning writes an ordinary reference as itself and quotes one that needs
// it.
func TestOverride_RedundantAddWarningQuotesTheReference(t *testing.T) {
	t.Parallel()
	target := t.TempDir()
	if err := WriteLock(target, &LockFile{Version: 1, Target: target,
		Artifacts: []LockArtifact{{ID: "finance/a", Version: "1.0.0"}, {ID: zwSyncID, Version: "1.0.0"}}}); err != nil {
		t.Fatalf("WriteLock: %v", err)
	}
	res, err := Override(OverrideOptions{Target: target, Add: []string{"finance/a", zwSyncID}, Clock: clock.NewFrozen(time.Date(2026, 5, 8, 12, 0, 0, 0, time.UTC))})
	if err != nil {
		t.Fatalf("Override: %v", err)
	}
	got := strings.Join(res.Warnings, "\n")
	for _, want := range []string{"finance/a is already materialized", zwSyncQuoted + " is already materialized"} {
		if !strings.Contains(got, want) {
			t.Errorf("warnings = %q, want %q", got, want)
		}
	}
}

// Spec: §4.2 (Artifact IDs in command output), §7.5 (Author attestation) —
// under warn, the attestation warning of an artifact whose ID holds U+200B
// begins with the quoted ID. A file system that refuses the name skips it.
func TestRun_AttestationWarningQuotesTheID(t *testing.T) {
	t.Parallel()
	h := sh.New(t)
	dir := filepath.Join(t.TempDir(), "team")
	if err := os.MkdirAll(filepath.Join(dir, filepath.FromSlash(zwSyncID)), 0o755); err != nil {
		t.Skipf("the file system refuses %q: %v", zwSyncID, err)
	}
	testharness.WriteTree(t, dir,
		testharness.WriteTreeOption{Path: "finance/ap/pay/ARTIFACT.md", Content: agentArtifactSrc},
		testharness.WriteTreeOption{Path: zwSyncID + "/ARTIFACT.md", Content: agentArtifactSrc},
	)
	signLayer(t, h, dir, ".podium/layer")
	_, warn := testAttestation(t, h, "", signerRule("warn", "bob@acme.com", "finance/close/**"))
	res, err := Run(Options{RegistryPath: dir, Target: t.TempDir(), Attestation: warn})
	if err != nil {
		t.Fatal(err)
	}
	want := zwSyncQuoted + ": " + attest.CodeAttestationUntrusted + " (constraint signer)"
	if len(res.Warnings) != 1 || res.Warnings[0] != want {
		t.Fatalf("warnings = %q, want [%q]", res.Warnings, want)
	}
}
