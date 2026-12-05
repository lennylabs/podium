package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/layer/source"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
)

// resetMark is the mark the update tests seed into a layer's record.
var resetMark = time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)

// seedRecord writes an attestation record with the mark resetMark and the
// commit commit for layer id, as a cycle that passed the layer step does.
func seedRecord(t *testing.T, st store.Store, id, commit string) {
	t.Helper()
	ctx := context.Background()
	claimed, _, err := st.ClaimLayerIngest(ctx, "t", id, "seed")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteLayerAttestation(ctx, "t", id, "seed", store.AttestationWrite{Status: "ok", CheckedAt: resetMark, Advance: true, Mark: resetMark, Commit: commit,
		ReadMark: claimed.Mark, ReadCommit: claimed.Commit, ReadPolicy: store.PolicyOf(claimed)}); err != nil {
		t.Fatal(err)
	}
}

// auditEvents returns the type and the context of each audit record of sink.
func auditEvents(t *testing.T, h *trustHarness) []struct {
	Type    string            `json:"type"`
	Context map[string]string `json:"context"`
} {
	t.Helper()
	var out []struct {
		Type    string            `json:"type"`
		Context map[string]string `json:"context"`
	}
	for _, line := range auditLines(t, h.sink) {
		var ev struct {
			Type    string            `json:"type"`
			Context map[string]string `json:"context"`
		}
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("decode audit record: %v", err)
		}
		out = append(out, ev)
	}
	return out
}

// Spec: §4.7.11 (Mark reset, Re-evaluation), §7.3.1 (Patch semantics on the
// update body), §8.1 — an update that carries the mark reset beside the trust
// policy members stores the policy, the cleared mark, and the recorded commit
// in lower case in one write, keeps the rest of the record, records
// layer.config_changed and layer.attestation_mark_reset with the replaced
// record, runs the re-evaluation of the policy change, and answers the layer
// as stored. An update whose only member is the reset stores the reset
// although the layer is otherwise unchanged, records the reset alone, and
// runs no re-evaluation. A reset beside a visibility member answers the
// record it stored, and a refused expected_trust_requirements stores nothing.
func TestLayerUpdate_MarkResetWithThePolicy(t *testing.T) {
	t.Parallel()
	var reevaluated []string
	h := newTrustHarness(t, layer.Identity{Sub: "admin", Email: "admin@acme.com", IsAuthenticated: true}, true, func(e *server.LayerEndpoint) *server.LayerEndpoint {
		return e.WithTrustPolicyChange(func(_ context.Context, cfg store.LayerConfig, _ string) {
			reevaluated = append(reevaluated, cfg.ID+" "+cfg.TrustMode)
		})
	})
	ctx := context.Background()
	if err := h.st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "finance", SourceType: "git", Repo: trustRepo, Ref: "main"}); err != nil {
		t.Fatal(err)
	}
	seedRecord(t, h.st, "finance", strings.Repeat("a", 40))
	commit := strings.Repeat("B", 40)
	resp, out := mustPut(t, h.base, "/v1/layers/update?id=finance", map[string]any{
		"trust_mode": "warn", "trust_requirements": requirement(ownSigner()), "trust_require_types": []string{"skill"},
		"reset_attestation_mark": true, "to_commit": commit,
	})
	var answered struct {
		Layer map[string]any `json:"layer"`
	}
	_ = json.Unmarshal(out, &answered)
	cfg := h.stored(t, "finance")
	if resp.StatusCode != http.StatusOK || answered.Layer["attested_commit"] != strings.ToLower(commit) || answered.Layer["attestation_mark"] != nil ||
		cfg.Mark != nil || cfg.Commit != strings.ToLower(commit) || cfg.Status != "ok" || cfg.CheckedAt == nil ||
		cfg.TrustMode != "warn" || len(cfg.TrustRequirements) != 1 || strings.Join(cfg.TrustRequireTypes, ",") != "skill" {
		t.Fatalf("update with the reset: %d %s, stored %+v", resp.StatusCode, out, cfg)
	}
	events := auditEvents(t, h)
	if len(events) != 2 || events[0].Type != "layer.config_changed" || events[1].Type != "layer.attestation_mark_reset" ||
		events[1].Context["previous_mark"] != resetMark.Format(time.RFC3339Nano) || events[1].Context["previous_commit"] != strings.Repeat("a", 40) ||
		events[1].Context["to_commit"] != strings.ToLower(commit) || events[1].Context["caller"] != "admin@acme.com" {
		t.Fatalf("events %+v", events)
	}

	// The reset alone is a write of its own.
	seedRecord(t, h.st, "finance", strings.Repeat("c", 40))
	resp, out = mustPut(t, h.base, "/v1/layers/update?id=finance", map[string]any{"reset_attestation_mark": true})
	cfg = h.stored(t, "finance")
	events = auditEvents(t, h)
	if resp.StatusCode != http.StatusOK || cfg.Mark != nil || cfg.Commit != "" || len(events) != 3 || events[2].Type != "layer.attestation_mark_reset" ||
		events[2].Context["previous_commit"] != strings.Repeat("c", 40) || events[2].Context["to_commit"] != "" {
		t.Fatalf("reset alone: %d %s, stored %+v, events %+v", resp.StatusCode, out, cfg.AttestationRecord, events)
	}

	// Beside a visibility member, the response reports the stored record.
	seedRecord(t, h.st, "finance", strings.Repeat("d", 40))
	resp, out = mustPut(t, h.base, "/v1/layers/update?id=finance", map[string]any{"public": true, "reset_attestation_mark": true, "to_commit": commit})
	answered.Layer = nil
	_ = json.Unmarshal(out, &answered)
	cfg = h.stored(t, "finance")
	if resp.StatusCode != http.StatusOK || !cfg.Public || cfg.Mark != nil || cfg.Commit != strings.ToLower(commit) ||
		answered.Layer["attestation_mark"] != nil || answered.Layer["attested_commit"] != strings.ToLower(commit) {
		t.Fatalf("reset with visibility: %d %s, stored %+v", resp.StatusCode, out, cfg.AttestationRecord)
	}

	// A refused precondition stores neither the policy nor the reset.
	seedRecord(t, h.st, "finance", strings.Repeat("e", 40))
	resp, out = mustPut(t, h.base, "/v1/layers/update?id=finance", map[string]any{"trust_mode": "none", "reset_attestation_mark": true,
		"expected_trust_requirements": []any{}})
	cfg = h.stored(t, "finance")
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(out), "trust_requirements_changed") || cfg.Mark == nil ||
		cfg.Commit != strings.Repeat("e", 40) || cfg.TrustMode != "warn" {
		t.Fatalf("refused precondition: %d %s, stored %+v", resp.StatusCode, out, cfg)
	}
	if strings.Join(reevaluated, ",") != "finance warn" {
		t.Errorf("re-evaluations %v", reevaluated)
	}
}

// Spec: §4.7.11 (Mark reset), §7.3.1 — a to_commit on an update is refused
// as on a reingest: without reset_attestation_mark, on a layer whose source
// answers no lineage query, longer than 128 bytes, and when it is not a full
// hexadecimal commit name, each with 400 registry.invalid_argument and
// nothing stored. A reset with no commit on a local layer stores the whole
// policy, trust_layer_root and trust_require_types included, on a registry
// that runs no ingest pipeline, because the update stores the reset itself.
//
// Matrix: §6.10 (registry.invalid_argument)
func TestLayerUpdate_MarkResetRefusals(t *testing.T) {
	t.Parallel()
	h := newTrustHarness(t, layer.Identity{Sub: "admin", IsAuthenticated: true}, true, nil)
	ctx := context.Background()
	for _, lc := range []store.LayerConfig{
		{TenantID: "t", ID: "git-layer", SourceType: "git", Repo: trustRepo, Ref: "main"},
		{TenantID: "t", ID: "local-layer", SourceType: "local", LocalPath: "/tmp/x"},
	} {
		if err := h.st.PutLayerConfig(ctx, lc); err != nil {
			t.Fatal(err)
		}
		seedRecord(t, h.st, lc.ID, strings.Repeat("a", 40))
	}
	commit := strings.Repeat("A", 40)
	for _, tc := range []struct{ id, body string }{
		{"git-layer", `{"trust_mode":"none","to_commit":"` + commit + `"}`},
		{"local-layer", `{"reset_attestation_mark":true,"to_commit":"` + commit + `"}`},
		{"git-layer", `{"reset_attestation_mark":true,"to_commit":"` + strings.Repeat("a", 129) + `"}`},
		{"git-layer", `{"reset_attestation_mark":true,"to_commit":"abc123"}`},
		{"git-layer", `{"reset_attestation_mark":true,"to_commit":"` + strings.Repeat("g", 40) + `"}`},
		{"git-layer", `{"reset_attestation_mark":"yes"}`},
	} {
		resp, out := mustPut(t, h.base, "/v1/layers/update?id="+tc.id, json.RawMessage(tc.body))
		cfg := h.stored(t, tc.id)
		if resp.StatusCode != http.StatusBadRequest || errCode(t, out) != "registry.invalid_argument" || cfg.Mark == nil || cfg.TrustMode != "" {
			t.Errorf("%s %s: %d %s, stored %+v", tc.id, tc.body, resp.StatusCode, out, cfg)
		}
	}
	resp, out := mustPut(t, h.base, "/v1/layers/update?id=local-layer", map[string]any{"trust_mode": "warn",
		"trust_requirements":  requirement(map[string]any{"issuer": trustIssuer, "identity": "alice@acme.com", "any_source": true, "any_ref": true}),
		"trust_require_types": []string{"skill"}, "trust_layer_root": "skills", "reset_attestation_mark": true})
	cfg := h.stored(t, "local-layer")
	if resp.StatusCode != http.StatusOK || cfg.Mark != nil || cfg.Commit != "" || cfg.TrustMode != "warn" || cfg.TrustLayerRoot != "skills" ||
		strings.Join(cfg.TrustRequireTypes, ",") != "skill" || len(cfg.TrustRequirements) != 1 {
		t.Errorf("local reset: %d %s, stored %+v", resp.StatusCode, out, cfg)
	}
}

// Spec: §4.7.11 (Mark reset), §7.3.1 (Layer write authorization) — an update
// that carries the mark reset is authorized as the reset of a reingest: on a
// user-defined layer to the stored owner and to a tenant admin, and on an
// admin-defined layer to a tenant admin alone. A caller who cannot see the
// layer is answered 404 registry.not_found, a caller who sees it and is not
// authorized 403 auth.forbidden, and a refused update stores no reset.
func TestLayerWriteAuth_UpdateMarkReset(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		layer store.LayerConfig
		id    layer.Identity
		admin bool
		want  int
	}{
		{"owner", store.LayerConfig{ID: "own", UserDefined: true, Owner: "alice", Users: []string{"alice"}}, aliceID, false, http.StatusOK},
		{"other-subject", store.LayerConfig{ID: "own", UserDefined: true, Owner: "alice", Users: []string{"alice"}}, bobID, false, http.StatusNotFound},
		{"no-subject", store.LayerConfig{ID: "own", UserDefined: true, Owner: "alice", Users: []string{"alice"}}, noSubject, false, http.StatusNotFound},
		{"admin-on-user-defined", store.LayerConfig{ID: "own", UserDefined: true, Owner: "alice", Users: []string{"alice"}}, bobID, true, http.StatusOK},
		{"non-admin-on-admin-defined", store.LayerConfig{ID: "own", Public: true}, bobID, false, http.StatusForbidden},
		{"admin-on-admin-defined", store.LayerConfig{ID: "own", Public: true}, bobID, true, http.StatusOK},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			st := newLayerWriteStore(t)
			cfg := c.layer
			gitSource(&cfg)
			seedLayer(t, st, cfg)
			seedRecord(t, st, "own", strings.Repeat("a", 40))
			base := newLayerWriteServer(t, st, c.admin, c.id, nil)
			resp, body := mustPut(t, base, "/v1/layers/update?id=own", map[string]any{"reset_attestation_mark": true, "to_commit": strings.Repeat("b", 40)})
			if resp.StatusCode != c.want {
				t.Fatalf("status %d, want %d: %s", resp.StatusCode, c.want, body)
			}
			wantRefusalCode(t, "update", c.want, body)
			stored, err := st.GetLayerConfig(context.Background(), "t", "own")
			if err != nil {
				t.Fatal(err)
			}
			if reset := stored.Mark == nil && stored.Commit == strings.Repeat("b", 40); reset != (c.want == http.StatusOK) {
				t.Errorf("stored record %+v after status %d", stored.AttestationRecord, resp.StatusCode)
			}
		})
	}
}

// Spec: §4.7.11 (Mark reset), §7.3.1 (Local-source authorization) — a reset
// on an update needs the authorization of a reset on a reingest, so on a
// layer whose source is a filesystem path on the registry host, a local
// layer or a git layer with a file:// repository, the owner of a
// user-defined layer who is no tenant admin is refused with 403
// auth.forbidden and the constraint local_source, and nothing is stored,
// also when the body carries a member that a later rule of the evaluation
// order refuses, such as an owner patch or an invalid trust mode. A tenant
// admin is admitted. The same refusal answers the owner's update that changes
// the trust policy without a reset, while an update that restates the stored
// policy, and a policy change of a layer of a network repository, are
// admitted.
func TestLayerUpdate_MarkResetLocalSource(t *testing.T) {
	t.Parallel()
	keep := func(*store.LayerConfig) {}
	for _, c := range []struct {
		name  string
		src   func(*store.LayerConfig)
		body  map[string]any
		admin bool
		want  int
	}{
		{"local owner reset", keep, map[string]any{"reset_attestation_mark": true}, false, http.StatusForbidden},
		{"file-repo owner reset", fileRepo, map[string]any{"reset_attestation_mark": true, "to_commit": strings.Repeat("b", 40)}, false, http.StatusForbidden},
		{"local admin reset", keep, map[string]any{"reset_attestation_mark": true}, true, http.StatusOK},
		{"file-repo admin reset", fileRepo, map[string]any{"reset_attestation_mark": true, "to_commit": strings.Repeat("b", 40)}, true, http.StatusOK},
		// Spec: §7.3.1 (Local-source authorization) — a policy change
		// requests a cycle that re-reads the host path, so it is on the arm;
		// a restatement of the stored policy requests none.
		{"local owner policy change", keep, map[string]any{"trust_mode": "none"}, false, http.StatusForbidden},
		{"file-repo owner policy change", fileRepo, map[string]any{"trust_mode": "warn"}, false, http.StatusForbidden},
		{"local owner restates the policy", keep, map[string]any{"trust_mode": ""}, false, http.StatusOK},
		{"local admin policy change", keep, map[string]any{"trust_mode": "none"}, true, http.StatusOK},
		{"network git owner policy change", networkRepo, map[string]any{"trust_mode": "none"}, false, http.StatusOK},
		// The rule runs at the place of local-source authorization in the
		// evaluation order, before the immutable visibility rule and the
		// trust policy check.
		{"local owner reset beside an owner patch", keep, map[string]any{"owner": "bob", "reset_attestation_mark": true}, false, http.StatusForbidden},
		{"local owner reset beside an invalid mode", keep, map[string]any{"trust_mode": "bogus", "reset_attestation_mark": true}, false, http.StatusForbidden},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			st := newLayerWriteStore(t)
			cfg := store.LayerConfig{ID: "own", UserDefined: true, Owner: "alice", Users: []string{"alice"}}
			c.src(&cfg)
			seedLayer(t, st, cfg)
			seedRecord(t, st, "own", strings.Repeat("a", 40))
			base := newLayerWriteServer(t, st, c.admin, aliceID, nil)
			resp, body := mustPut(t, base, "/v1/layers/update?id=own", c.body)
			stored, err := st.GetLayerConfig(context.Background(), "t", "own")
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != c.want || (c.want == http.StatusForbidden && (!strings.Contains(string(body), "local_source") || !strings.Contains(string(body), "trust policy") || stored.Mark == nil || stored.TrustMode != "")) {
				t.Fatalf("status %d, want %d: %s; stored record %+v", resp.StatusCode, c.want, body, stored.AttestationRecord)
			}
		})
	}
}

// Spec: §4.7.11 (Mark reset), §7.3.1 (Local-source authorization) — the
// update and the reingest refuse one reset request alike: a reset with a
// to_commit on a local layer is refused to its non-admin owner with 403
// auth.forbidden and the constraint local_source on both paths, because the
// local-source rule runs before the to_commit refusals, and to a tenant
// admin with 400 registry.invalid_argument on both paths, because a local
// source answers no lineage query. Neither refusal stores a reset.
func TestLayerUpdate_LocalResetWithACommitRefusedAsOnAReingest(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		admin bool
		want  int
		code  string
	}{
		{"owner", false, http.StatusForbidden, "auth.forbidden"},
		{"admin", true, http.StatusBadRequest, "registry.invalid_argument"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			st := newLayerWriteStore(t)
			seedLayer(t, st, store.LayerConfig{ID: "own", UserDefined: true, Owner: "alice", Users: []string{"alice"}})
			seedRecord(t, st, "own", strings.Repeat("a", 40))
			runner := func(context.Context, store.LayerConfig, *server.BreakGlass) (*ingest.Result, error) {
				return &ingest.Result{Removed: []string{}}, nil
			}
			base := newLayerWriteServer(t, st, c.admin, aliceID, runner)
			body := map[string]any{"reset_attestation_mark": true, "to_commit": strings.Repeat("b", 40)}
			update, updateBody := mustPut(t, base, "/v1/layers/update?id=own", body)
			reingest, reingestBody := mustPost(t, base, "/v1/layers/reingest?id=own", body)
			stored, err := st.GetLayerConfig(context.Background(), "t", "own")
			if err != nil {
				t.Fatal(err)
			}
			for _, got := range []struct {
				path   string
				status int
				body   []byte
			}{{"update", update.StatusCode, updateBody}, {"reingest", reingest.StatusCode, reingestBody}} {
				if got.status != c.want || errCode(t, got.body) != c.code ||
					(c.want == http.StatusForbidden && !strings.Contains(string(got.body), "local_source")) {
					t.Errorf("%s: status %d, want %d %s: %s", got.path, got.status, c.want, c.code, got.body)
				}
			}
			if stored.Mark == nil || stored.Commit != strings.Repeat("a", 40) {
				t.Errorf("a refused reset stored %+v", stored.AttestationRecord)
			}
		})
	}
}

// networkRepo makes cfg a git layer of a network repository, which the
// local-source rule does not reach.
func networkRepo(cfg *store.LayerConfig) {
	cfg.SourceType = "git"
	cfg.Repo = "https://github.com/acme/own.git"
	cfg.Ref = "main"
}

// fileRepo seeds a git layer whose repository is a file:// path on the
// registry host, which the local-source rule reaches.
func fileRepo(cfg *store.LayerConfig) {
	cfg.SourceType = "git"
	cfg.Repo = "file:///srv/repos/own.git"
}

// lineageDeclaring is a source provider whose lineage declaration a test
// sets.
type lineageDeclaring struct {
	source.Local
	answers bool
}

func (p lineageDeclaring) AnswersLineage() bool { return p.answers }

func (lineageDeclaring) Lineage(context.Context, source.LayerConfig, string, string, []string) ([]source.LineageAnswer, error) {
	return nil, nil
}

// Spec: §4.7.11 (Mark reset), §9.1 (Lineage query) — a to_commit on an
// update and on a reingest is decided by the lineage declaration of the
// layer's source provider: a custom source type whose provider answers
// lineage queries takes it, and a type whose provider declares none, or
// that no provider resolves, is refused with registry.invalid_argument.
//
// Matrix: §6.10 (registry.invalid_argument)
func TestLayerUpdate_ToCommitFollowsTheLineageDeclaration(t *testing.T) {
	t.Parallel()
	st := newLayerWriteStore(t)
	for _, id := range []string{"svn-layer", "hg-layer", "cvs-layer"} {
		seedLayer(t, st, store.LayerConfig{ID: id, SourceType: strings.TrimSuffix(id, "-layer"), Repo: "https://code.acme.com/" + id})
	}
	providers := func(sourceType string) (source.Provider, error) {
		switch sourceType {
		case "svn":
			return lineageDeclaring{answers: true}, nil
		case "hg":
			return lineageDeclaring{answers: false}, nil
		}
		return nil, source.ErrInvalidConfig
	}
	ts := httptest.NewServer(server.NewLayerEndpoint(st, "t", server.NewModeTracker()).WithSourceProviders(providers).
		WithReingestRunner(func(context.Context, store.LayerConfig, *server.BreakGlass) (*ingest.Result, error) {
			return &ingest.Result{Removed: []string{}}, nil
		}).Handler())
	t.Cleanup(ts.Close)
	commit := strings.Repeat("c", 40)
	for _, id := range []string{"svn-layer", "hg-layer", "cvs-layer"} {
		want := map[string]int{"svn-layer": http.StatusOK}[id]
		if want == 0 {
			want = http.StatusBadRequest
		}
		resp, body := mustPut(t, ts.URL, "/v1/layers/update?id="+id, map[string]any{"reset_attestation_mark": true, "to_commit": commit})
		stored, err := st.GetLayerConfig(context.Background(), "t", id)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != want || (want == http.StatusOK) != (stored.Commit == commit) {
			t.Errorf("update %s: status %d, want %d: %s; stored commit %q", id, resp.StatusCode, want, body, stored.Commit)
		}
		if resp, body := mustPost(t, ts.URL, "/v1/layers/reingest?id="+id, map[string]any{"reset_attestation_mark": true, "to_commit": commit}); resp.StatusCode != want {
			t.Errorf("reingest %s: status %d, want %d: %s", id, resp.StatusCode, want, body)
		}
	}
}

// Spec: §7.3.1 (The layer lifecycle event follows what the write changed),
// §4.7.11 (Mark reset), §8.1 — the attestation record lies outside the
// layer's configuration: an update whose only change is a mark reset
// records layer.attestation_mark_reset alone, on an admin-defined layer and
// on a user-defined one, and an update that also changes the trust policy
// records the class event, layer.config_changed or layer.user_registered,
// and the reset event.
func TestLayerUpdate_MarkResetEvents(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, class string
		cfg         store.LayerConfig
	}{
		{"admin-defined", "layer.config_changed", store.LayerConfig{TenantID: "t", ID: "L", SourceType: "git", Repo: trustRepo, Ref: "main", Public: true}},
		{"user-defined", "layer.user_registered", store.LayerConfig{TenantID: "t", ID: "L", SourceType: "git", Repo: trustRepo, Ref: "main",
			UserDefined: true, Owner: "alice", Users: []string{"alice"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := newTrustHarness(t, layer.Identity{Sub: "alice", Email: "alice@acme.com", IsAuthenticated: true}, true, nil)
			if err := h.st.PutLayerConfig(context.Background(), c.cfg); err != nil {
				t.Fatal(err)
			}
			seedRecord(t, h.st, "L", strings.Repeat("a", 40))
			var got []string
			seen := 0
			for _, body := range []map[string]any{
				{"reset_attestation_mark": true},
				{"trust_mode": "none", "reset_attestation_mark": true},
			} {
				if resp, out := mustPut(t, h.base, "/v1/layers/update?id=L", body); resp.StatusCode != http.StatusOK {
					t.Fatalf("%v: %d %s", body, resp.StatusCode, out)
				}
				events := auditEvents(t, h)
				var types []string
				for _, ev := range events[seen:] {
					types = append(types, ev.Type)
				}
				seen = len(events)
				got = append(got, strings.Join(types, "+"))
			}
			want := "layer.attestation_mark_reset|" + c.class + "+layer.attestation_mark_reset"
			if strings.Join(got, "|") != want {
				t.Errorf("events %s, want %s", strings.Join(got, "|"), want)
			}
		})
	}
}
