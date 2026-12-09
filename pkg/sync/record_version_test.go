package sync

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/version"
)

// laterReleaseCopies serves team/x from team-finance as a registry of a later
// release that serves a record version this build does not implement.
func laterReleaseCopies() *copiesStub {
	a := agentCopy("team-finance")
	a.mutate = func(resp map[string]any) { testharness.LaterReleaseRecord(resp) }
	return &copiesStub{serving: map[string]string{"team/x": "team-finance"},
		copies: map[string]map[string]stubArtifact{"team-finance": {"team/x": a}}}
}

// Spec: §4.7.10 (Record version changes, Verification procedure step 2),
// §6.10, §7.5 — server-source sync refuses a record of version 5 with
// materialize.record_version_unsupported and the upgrade notice, under
// either signature policy, and writes
// nothing to the target, the lock included.
func TestRun_ServerSourceRefusesLaterRecordVersion(t *testing.T) {
	t.Parallel()
	signer := newDeliverySigner(t)
	for _, c := range []struct {
		name     string
		delivery DeliveryCheckFunc
	}{
		{"never", neverDelivery},
		{"always", signer.check()},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			target := t.TempDir()
			_, err := Run(Options{RegistryPath: laterReleaseCopies().start(t), Delivery: c.delivery, Target: target, AdapterID: "none"})
			var rv *version.RecordVersionUnsupportedError
			if !errors.As(err, &rv) || rv.Served != testharness.LaterRecordVersion {
				t.Fatalf("Run error = %v, want a record version 5 refusal", err)
			}
			if !strings.Contains(err.Error(), version.CodeRecordVersionUnsupported+": The registry served delivery record version 5") || !strings.Contains(err.Error(), "update the client") {
				t.Errorf("error text %q does not carry the code and the upgrade notice", err)
			}
			if strings.Contains(err.Error(), "content_hash_mismatch") {
				t.Errorf("error text %q reports a content hash mismatch", err)
			}
			if entries, _ := os.ReadDir(target); len(entries) != 0 {
				t.Errorf("the refused sync wrote %v", entries)
			}
		})
	}
}

// Spec: §4.7.9, §4.7.10 (Verification procedure step 2) — podium verify
// decodes through DecodeServed, which keeps the record version refusal and
// reports every other decoding failure as a content hash mismatch.
func TestDecodeServed_RecordVersionRefusal(t *testing.T) {
	t.Parallel()
	_, err := DecodeServed(t.Context(), nil, "", []byte(`{"id":"team/x","delivery_record":5}`))
	var rv *version.RecordVersionUnsupportedError
	if !errors.As(err, &rv) || rv.Served != 5 {
		t.Errorf("DecodeServed(version 5) = %v, want a record version refusal", err)
	}
	_, err = DecodeServed(t.Context(), nil, "", []byte(`{"id":"team/x","delivery_record":"4"}`))
	if err == nil || !strings.HasPrefix(err.Error(), "materialize.content_hash_mismatch: ") {
		t.Errorf("DecodeServed(string 4) = %v, want a content hash mismatch", err)
	}
	// Spec: §4.7.10 step 2 — a version 2 record is the request_mismatch
	// refusal with the constraint delivery_record.
	_, err = DecodeServed(t.Context(), nil, "", []byte(`{"id":"team/x"}`))
	if f, ok := attest.FailureOf(err); !ok || f.Constraint != attest.ConstraintDeliveryRecord {
		t.Errorf("DecodeServed(version 2) = %v, want request_mismatch (delivery_record)", err)
	}
}

// Spec: §4.7.10 (Record version changes), §7.5.3 — a version 3 record whose
// content_hash and content digest another serialization produced is
// accepted, and the lock records the served content_hash, because sync
// recomputes neither value from a response.
func TestRun_ServerSourceAcceptsContentHashOfAnotherSerialization(t *testing.T) {
	t.Parallel()
	hash, digest := testharness.OtherSerializationContentHash("team/x")
	a := agentCopy("team-finance")
	a.contentHash = hash
	a.mutate = func(resp map[string]any) {
		resp["content_digest"] = digest
		testharness.SealDelivery(resp)
	}
	stub := &copiesStub{serving: map[string]string{"team/x": "team-finance"},
		copies: map[string]map[string]stubArtifact{"team-finance": {"team/x": a}}}
	target := t.TempDir()
	if _, err := Run(Options{RegistryPath: stub.start(t), Delivery: neverDelivery, Target: target, AdapterID: "none"}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	lock, err := os.ReadFile(filepath.Join(target, ".podium", "sync.lock"))
	if err != nil {
		t.Fatalf("read lock: %v", err)
	}
	if !strings.Contains(string(lock), hash) || !strings.Contains(string(lock), "delivery_record: 3") {
		t.Errorf("lock does not record the served content_hash of a version 3 record:\n%s", lock)
	}
}
