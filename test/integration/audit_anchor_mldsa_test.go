package integration

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/sign"
)

// Spec: §8.6 (Local chain-head anchoring), §8.4, §4.7.9 — an ML-DSA-87 anchor
// key anchors the chain head under the podium/audit-anchor/v1 context, a
// retention pass that drops an event moves the head, and the re-anchor signs
// the new head under the same key. Every audit.anchored record in the
// rewritten file verifies over the head it names under the anchor context, and
// none verifies under the artifact context.
func TestAuditRetention_MLDSA87AnchorKeyReanchorsTheNewHead(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "audit.log")
	sink, err := audit.OpenFile(path, audit.OpenOptions{})
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	t.Cleanup(sink.Shutdown)
	seed, err := sign.GenerateKey(sign.AlgorithmMLDSA87)
	if err != nil {
		t.Fatal(err)
	}
	signer := sign.RegistryManagedKey{PrivateKey: seed, PublicKey: seed.Public(), Context: sign.ContextAuditAnchor}

	ctx := context.Background()
	now := time.Now().UTC()
	for _, ts := range []time.Time{now.Add(-400 * 24 * time.Hour), now.Add(-time.Hour)} {
		if err := sink.Append(ctx, audit.Event{Type: audit.EventArtifactLoaded, Timestamp: ts, Caller: "alice@acme.com"}); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}
	if _, err := audit.Anchor(ctx, sink, signer); err != nil {
		t.Fatalf("initial Anchor: %v", err)
	}
	res, err := audit.Enforce(ctx, sink, now, []audit.Policy{{Type: audit.EventArtifactLoaded, MaxAge: 365 * 24 * time.Hour}}, nil)
	if err != nil || res.Dropped != 1 {
		t.Fatalf("Enforce = (%+v, %v), want one dropped event", res, err)
	}
	headAfterRetention := lastEventHash(t, path)
	if _, err := audit.Anchor(ctx, sink, signer); err != nil {
		t.Fatalf("re-anchor: %v", err)
	}

	verifier := sign.RegistryManagedKey{PublicKey: seed.Public(), Context: sign.ContextAuditAnchor}
	artifact := sign.RegistryManagedKey{PublicKey: seed.Public(), Context: sign.ContextArtifact}
	var targets []string
	for _, rec := range anchoredRecords(t, path) {
		targets = append(targets, rec.Target)
		value := "sha256:" + rec.Target
		if err := verifier.Verify(ctx, value, rec.Context["envelope"]); err != nil {
			t.Errorf("anchor of %s does not verify under the anchor context: %v", rec.Target, err)
		}
		if err := artifact.Verify(ctx, value, rec.Context["envelope"]); err == nil {
			t.Errorf("anchor of %s verified under the artifact context", rec.Target)
		}
	}
	if len(targets) != 2 || targets[1] != headAfterRetention {
		t.Errorf("anchored heads = %v, want two with the second naming the post-retention head %s", targets, headAfterRetention)
	}
	if err := sink.Verify(ctx); err != nil {
		t.Errorf("chain invalid after retention and re-anchor: %v", err)
	}
}

// anchoredRecord is the part of an audit.anchored record an anchor check reads.
type anchoredRecord struct {
	Type    string            `json:"type"`
	Target  string            `json:"target"`
	Context map[string]string `json:"context"`
}

// anchoredRecords returns the audit.anchored records of the file at path in
// file order.
func anchoredRecords(t *testing.T, path string) []anchoredRecord {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []anchoredRecord
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var rec anchoredRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("parse %q: %v", line, err)
		}
		if rec.Type == string(audit.EventAuditAnchored) {
			out = append(out, rec)
		}
	}
	return out
}
