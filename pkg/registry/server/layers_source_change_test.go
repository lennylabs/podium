package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// ingestedAt is the last_ingested_at the source-change tests record.
var ingestedAt = time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)

// recordIngest records a completed cycle of layer id on mem at reference ref.
func recordIngest(t *testing.T, mem *store.Memory, id, ref string) {
	t.Helper()
	ctx := context.Background()
	if _, _, err := mem.ClaimLayerIngest(ctx, "t", id, "cycle-"+id); err != nil {
		t.Fatal(err)
	}
	if err := mem.RecordLayerIngest(ctx, "t", id, "cycle-"+id, ref, &ingestedAt); err != nil {
		t.Fatal(err)
	}
}

// ingestLine renders the ref and the ingest record of a stored layer.
func ingestLine(t *testing.T, mem *store.Memory, id string) string {
	t.Helper()
	cfg, err := mem.GetLayerConfig(context.Background(), "t", id)
	if err != nil {
		return id + ": " + err.Error()
	}
	return fmt.Sprintf("%s: ref=%s ingested_ref=%q ingested_at=%v ord=%d", id, cfg.Ref, cfg.LastIngestedRef,
		cfg.LastIngestedAt != nil && cfg.LastIngestedAt.Equal(ingestedAt), cfg.Order)
}

// responseIngestedRef returns the last_ingested_ref of the layer object an
// update answered with.
func responseIngestedRef(t *testing.T, body []byte) string {
	t.Helper()
	var resp struct {
		Layer struct {
			LastIngestedRef string `json:"last_ingested_ref"`
		} `json:"layer"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return resp.Layer.LastIngestedRef
}

// Spec: §7.3.1 (Patch semantics on the update body) — an update that
// changes the ref of a git layer empties last_ingested_ref and keeps
// last_ingested_at, whether its body carries a visibility member or not, and
// its response reports the emptied reference. An update that changes only the
// force-push policy, or the visibility, keeps the reference.
func TestLayerUpdate_RefChangeEmptiesTheIngestedRef(t *testing.T) {
	t.Parallel()
	mem, serve := concurrentFixture(t)
	if err := mem.PutLayerConfig(context.Background(), store.LayerConfig{TenantID: "t", ID: "ops", SourceType: "git",
		Repo: "https://git.acme.com/acme/ops.git", Ref: "main", Order: 30, Public: true, TrustMode: "none"}); err != nil {
		t.Fatal(err)
	}
	recordIngest(t, mem, "team", "r1")
	recordIngest(t, mem, "ops", "r1")
	ts := serve(&interleavedStore{Store: mem})
	update := func(id string, body map[string]any) string {
		code, resp := doAs(t, http.MethodPut, ts.URL+"/v1/layers/update?id="+id, "admin", body)
		return fmt.Sprintf("status=%d response_ingested_ref=%q %s", code, responseIngestedRef(t, resp), ingestLine(t, mem, id))
	}
	got := strings.Join([]string{
		update("team", map[string]any{"force_push_policy": "strict"}),
		update("ops", map[string]any{"public": false}),
		update("team", map[string]any{"ref": "release"}),
		update("ops", map[string]any{"ref": "release", "public": true}),
	}, "\n")
	want := strings.Join([]string{
		`status=200 response_ingested_ref="r1" team: ref=main ingested_ref="r1" ingested_at=true ord=10`,
		`status=200 response_ingested_ref="r1" ops: ref=main ingested_ref="r1" ingested_at=true ord=30`,
		`status=200 response_ingested_ref="" team: ref=release ingested_ref="" ingested_at=true ord=10`,
		`status=200 response_ingested_ref="" ops: ref=release ingested_ref="" ingested_at=true ord=30`,
	}, "\n")
	if got != want {
		t.Errorf("updates:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §7.3.1 (Concurrent writes of a layer, Patch semantics on the update
// body) — the write of an update that changes a git layer's ref and empties
// its reference counts as a concurrent write: an update and a reorder that
// read the layer before it store nothing, read the layer again, and apply
// themselves to the fresh values, so neither puts back the earlier ref or
// reference. The update reads the layer three times: its first attempt, its
// second attempt after the refused write, and the read back of the row.
func TestLayerWrites_ReapplyAfterARefChange(t *testing.T) {
	t.Parallel()
	mem, serve := concurrentFixture(t)
	recordIngest(t, mem, "team", "r1")
	st := &interleavedStore{Store: mem, on: "get", hooks: []func(){otherWrite(t, mem, "team", "release")}}
	code, body := doAs(t, http.MethodPut, serve(st).URL+"/v1/layers/update?id=team", "admin", map[string]any{"rotate_webhook_secret": true})
	got := fmt.Sprintf("update status=%d reads=%d %s", code, st.readCount(), ingestLine(t, mem, "team"))

	mem2, serve2 := concurrentFixture(t)
	recordIngest(t, mem2, "team", "r1")
	st2 := &interleavedStore{Store: mem2, on: "list", hooks: []func(){otherWrite(t, mem2, "team", "release")}}
	code2, body2 := doAs(t, http.MethodPost, serve2(st2).URL+"/v1/layers/reorder", "admin", map[string]any{"order": []string{"other", "team"}})
	got += fmt.Sprintf("\nreorder status=%d %s", code2, ingestLine(t, mem2, "team"))

	want := "update status=200 reads=3 team: ref=release ingested_ref=\"\" ingested_at=true ord=10\n" +
		"reorder status=200 team: ref=release ingested_ref=\"\" ingested_at=true ord=20"
	if got != want {
		t.Errorf("writes across a ref change:\n%s\nwant:\n%s\nbodies: %s | %s", got, want, body, body2)
	}
}

// Spec: §7.3.1 (Patch semantics on the update body, Removed artifacts),
// §4.7.11 (Mark reset) — an update that changes the ref of a git layer and
// carries the mark reset stores the new ref, empties last_ingested_ref,
// clears the ingest claim, and applies the reset in one write, with or
// without a visibility member, and its response reports the emptied
// reference. A cycle that held the claim before the update fails its claim
// check afterwards.
func TestLayerUpdate_RefChangeWithMarkReset(t *testing.T) {
	t.Parallel()
	for _, body := range []map[string]any{
		{"ref": "release", "reset_attestation_mark": true},
		{"ref": "release", "reset_attestation_mark": true, "organization": true},
	} {
		mem, serve := concurrentFixture(t)
		ctx := context.Background()
		seedRecord(t, mem, "team", "aaa")
		recordIngest(t, mem, "team", "r1")
		if _, _, err := mem.ClaimLayerIngest(ctx, "t", "team", "in-flight"); err != nil {
			t.Fatal(err)
		}
		ts := serve(&interleavedStore{Store: mem})
		code, resp := doAs(t, http.MethodPut, ts.URL+"/v1/layers/update?id=team", "admin", body)
		cfg, err := mem.GetLayerConfig(ctx, "t", "team")
		if err != nil {
			t.Fatal(err)
		}
		recordErr := mem.RecordLayerIngest(ctx, "t", "team", "in-flight", "r2", &ingestedAt)
		got := fmt.Sprintf("status=%d %s response_ref=%q mark=%v commit=%q in_flight_superseded=%v", code, ingestLine(t, mem, "team"),
			responseIngestedRef(t, resp), cfg.Mark, cfg.Commit, recordErr != nil)
		want := `status=200 team: ref=release ingested_ref="" ingested_at=true ord=10 response_ref="" mark=<nil> commit="" in_flight_superseded=true`
		if got != want {
			t.Errorf("body %v:\n%s\nwant:\n%s\nbody: %s", body, got, want, resp)
		}
	}
}
