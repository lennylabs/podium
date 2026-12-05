package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/version"
)

// recordVersionFields is the load_artifact response the record version stubs
// serve for team/x before they seal it.
func recordVersionFields(contentHash, contentDigest string) map[string]any {
	return map[string]any{
		"id":             "team/x",
		"type":           "rule",
		"version":        "1.0.0",
		"content_hash":   contentHash,
		"content_digest": contentDigest,
		"frontmatter":    "---\ntype: rule\nversion: 1.0.0\n---\nbody of team/x\n",
		"manifest_body":  "body of team/x\n",
	}
}

// laterReleaseStub serves every load_artifact request as a registry of a
// later release that serves a record version this build does not implement.
func laterReleaseStub(t *testing.T) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hash, digest := testharness.OtherSerializationContentHash("team/x")
		fields := testharness.NegotiateDelivery(r.Header, recordVersionFields(hash, digest), "team-finance")
		body, err := json.Marshal(testharness.LaterReleaseRecord(testharness.SealDelivery(fields)))
		if err != nil {
			t.Errorf("marshal: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(ts.Close)
	return ts
}

// wantRecordVersionRefusal fails unless out is the §6.10 envelope of a record
// of version 4.
func wantRecordVersionRefusal(t *testing.T, out any) {
	t.Helper()
	m := envelope(t, out)
	if m["code"] != version.CodeRecordVersionUnsupported {
		t.Fatalf("code = %v, want %s: %v", m["code"], version.CodeRecordVersionUnsupported, m)
	}
	d, _ := m["details"].(map[string]any)
	if d["served"] != testharness.LaterRecordVersion || d["implemented"] != version.DeliveryRecordImplemented {
		t.Errorf("details = %v, want served 4 and implemented 3", d)
	}
	if m["retryable"] != false {
		t.Errorf("retryable = %v, want false", m["retryable"])
	}
	want := "The registry served delivery record version 4, which this release of the Podium client does not implement; update the client."
	if m["message"] != want {
		t.Errorf("message = %q, want %q", m["message"], want)
	}
	if s, _ := m["suggested_action"].(string); !strings.Contains(s, "delivery record version 4") {
		t.Errorf("suggested_action = %q, want the update remedy", s)
	}
}

// Spec: §4.7.10 (Record version changes, Verification procedure step 2),
// §6.9, §6.10 — a registry of a later release that serves delivery record
// version 4, with a delivery hash tag and a member no record version of this
// build defines, is refused with materialize.record_version_unsupported, the
// served and implemented versions, and the upgrade notice, under every
// signature policy and either layer verification setting, on a load_artifact
// call, a layer-qualified call, and resources/read. Nothing is cached or
// written.
// Matrix: §6.10 (materialize.record_version_unsupported)
func TestLoadArtifact_LaterRecordVersionIsAnUpgradeNotice(t *testing.T) {
	t.Parallel()
	ts := laterReleaseStub(t)
	verifier, err := sign.ResolveVerifier(sign.PolicyAlways, testVerifyKey(t), "")
	if err != nil {
		t.Fatalf("ResolveVerifier: %v", err)
	}
	for _, c := range []struct {
		name     string
		policy   sign.VerificationPolicy
		verifier sign.Provider
		strict   bool
	}{
		{"never", sign.PolicyNever, nil, false},
		{"always", sign.PolicyAlways, verifier, false},
		{"never with layer verification", sign.PolicyNever, nil, true},
		{"always with layer verification", sign.PolicyAlways, verifier, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir, dest := t.TempDir(), t.TempDir()
			s := freshBridge(t, dir, ts.URL, "")
			s.cfg.verifyPolicy, s.cfg.verifier, s.cfg.requireLayerVerification = c.policy, c.verifier, c.strict
			wantRecordVersionRefusal(t, s.loadArtifact(map[string]any{"id": "team/x", "destination": dest}))
			wantRecordVersionRefusal(t, s.loadArtifact(map[string]any{"id": "team/x", "layer": "team-finance", "destination": dest}))
			wantRecordVersionRefusal(t, s.handleResourcesRead(json.RawMessage(`{"uri":"podium://artifact/team/x"}`)))
			if entries, _ := os.ReadDir(dest); len(entries) != 0 {
				t.Errorf("the refused load wrote %v", entries)
			}
			hash, _ := testharness.OtherSerializationContentHash("team/x")
			if _, err := os.Stat(filepath.Join(dir, sanitizeHash(hash))); !os.IsNotExist(err) {
				t.Errorf("the refused load cached a bucket: %v", err)
			}
		})
	}
}

// Spec: §4.7.10 (Record version changes) — a record frames content_hash and
// the content digest as served strings, so a version 3 record whose values a
// different canonical serialization produced, sealed over those strings, is
// accepted: no consumer recomputes either value from a response.
func TestLoadArtifact_ContentHashOfAnotherSerializationIsAccepted(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hash, digest := testharness.OtherSerializationContentHash("team/x")
		fields := testharness.NegotiateDelivery(r.Header, recordVersionFields(hash, digest), "team-finance")
		body, _ := json.Marshal(testharness.SealDelivery(fields))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(ts.Close)
	s := freshBridge(t, t.TempDir(), ts.URL, "")
	out := envelope(t, s.loadArtifact(map[string]any{"id": "team/x", "layer": "team-finance"}))
	if out["manifest_body"] != "body of team/x\n" || out["layer"] != "team-finance" {
		t.Errorf("load = %v, want the version 3 record delivered", out)
	}
}
