package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/clock"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/lint"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// The per-copy report world. lwID has a copy in org-defaults, which carol is
// served, and a copy in team-finance, which ranks above it and serves alice
// and every other acme-finance member. org-tools is visible to every member
// and holds no copy of lwID. bob-personal is bob's own layer, and old-ap is
// a soft-deleted layer that held a copy of lwID.
const (
	rrApprove = "finance/ap/approve-invoice"
	rrRemit   = "finance/ap/remit"
	rrTool    = "tools/ledger-export"
	rrDay     = "2026-11-20"
)

var rrNow = time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)

// rrCallers resolves each request's identity. scoped is an acme-finance
// member whose token reads the approval artifact alone.
var rrCallers = map[string]layer.Identity{
	"alice":  {Sub: "alice", Groups: []string{lwFinance}, IsAuthenticated: true},
	"carol":  {Sub: "carol", IsAuthenticated: true},
	"scoped": {Sub: "scoped", Groups: []string{lwFinance}, IsAuthenticated: true, Scopes: []string{"podium:read:" + rrApprove}},
}

// rrWorld selects whether bob-personal, a layer only bob sees, holds a copy
// of lwID.
type rrWorld struct {
	bobCopy bool
}

func rrRow(id, layerID, ver, typ, desc string) store.ManifestRecord {
	name := id[strings.LastIndex(id, "/")+1:]
	fm := "---\ntype: " + typ + "\nname: " + name + "\ndescription: " + desc + "\n---\n"
	return store.ManifestRecord{
		TenantID: lwTenant, ArtifactID: id, Version: ver, Type: typ, Layer: layerID,
		Description: desc, IngestedAt: rrNow, Frontmatter: []byte(fm + "body\n"), Body: []byte("body\n"),
	}
}

// newRREnv stores the per-copy world over a SQLite store, with overlap
// records and usage rows for each copy, and serves it with the semantic
// overlap check on. Every copy of lwID holds its own version, so the store's
// transitional index admits it.
func newRREnv(t *testing.T, w rrWorld) *lwEnv {
	t.Helper()
	ctx := context.Background()
	st, err := store.OpenSQLite(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.CreateTenant(ctx, store.Tenant{ID: lwTenant, Name: lwTenant}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	rlvLayer(t, st, store.LayerConfig{TenantID: lwTenant, ID: "org-defaults", Order: 1, Organization: true})
	rlvLayer(t, st, store.LayerConfig{TenantID: lwTenant, ID: "team-finance", Order: 2, Groups: []string{lwFinance}})
	rlvLayer(t, st, store.LayerConfig{TenantID: lwTenant, ID: "org-tools", Order: 3, Organization: true})
	rlvLayer(t, st, store.LayerConfig{TenantID: lwTenant, ID: "old-ap", Order: 4, Organization: true})
	rlvLayer(t, st, store.LayerConfig{TenantID: lwTenant, ID: "bob-personal", Order: 1, UserDefined: true, Owner: "bob", Users: []string{"bob"}})
	rlvManifest(t, st, rrRow(lwID, "org-defaults", "1.0.0", "agent", "Pay."))
	rlvManifest(t, st, rrRow(lwID, "team-finance", "1.2.0", "rule", "Pay a vendor invoice through the accounts payable queue."))
	rlvManifest(t, st, rrRow(lwID, "old-ap", "1.1.0", "agent", "Pay an invoice from the retired queue."))
	rlvManifest(t, st, rrRow(rrApprove, "org-defaults", "1.0.0", "agent", "Approve a vendor invoice through the accounts payable queue."))
	rlvManifest(t, st, rrRow(rrRemit, "org-defaults", "1.0.0", "agent", "Send remittance advice to suppliers after payment."))
	rlvManifest(t, st, rrRow(rrTool, "org-tools", "1.0.0", "agent", "Format a ledger export for the audit team."))
	bobArtifact := "bob/notes"
	if w.bobCopy {
		bobArtifact = lwID
		rlvManifest(t, st, rrRow(lwID, "bob-personal", "1.4.0", "agent", "Pay bob's invoices from his own queue."))
	} else {
		rlvManifest(t, st, rrRow(bobArtifact, "bob-personal", "0.1.0", "agent", "Notes bob keeps for himself."))
	}
	rrOverlap(t, st, "org-defaults", lwID, "1.0.0", rrRemit, 0.93)
	rrOverlap(t, st, "team-finance", lwID, "1.2.0", rrApprove, 0.91)
	rrOverlap(t, st, "old-ap", lwID, "1.1.0", rrRemit, 0.99)
	if w.bobCopy {
		rrOverlap(t, st, "bob-personal", lwID, "1.4.0", rrApprove, 0.97)
	}
	rrUsage(t, st, []store.UsageCount{
		{Layer: "org-defaults", ArtifactID: lwID, Loads: 5, Client: "mcp", Harness: "claude-code"},
		{Layer: "team-finance", ArtifactID: lwID, Loads: 7, Syncs: 1, Client: "cli", Harness: "cursor"},
		{Layer: "old-ap", ArtifactID: lwID, Loads: 13, Client: "mcp", Harness: "claude-code"},
		{Layer: "bob-personal", ArtifactID: bobArtifact, Loads: 11, Client: "mcp", Harness: "claude-code"},
		{Layer: "org-defaults", ArtifactID: rrApprove, Loads: 2, Client: "mcp", Harness: "claude-code"},
		{Layer: "org-defaults", ArtifactID: rrRemit, SearchHits: 4, Client: "sdk", Harness: "unknown"},
		{Layer: "org-tools", ArtifactID: rrTool, Loads: 3, Client: "mcp", Harness: "claude-code"},
	})
	if err := st.DeleteLayerConfig(ctx, lwTenant, "old-ap"); err != nil {
		t.Fatalf("DeleteLayerConfig: %v", err)
	}
	reg := core.New(st, lwTenant, nil).
		WithVectorSearch(&countingIndex{Memory: vector.NewMemory(4)}, overlapEmbedder{model: "m1"}).
		WithOverlapChecks(lint.Thresholds{}, lint.SemanticConfig{Enabled: true}).
		WithUsageCounts(core.NewUsageCounter(clock.NewFrozen(rrNow)))
	srv := httptest.NewServer(server.New(reg, server.WithIdentityResolver(func(r *http.Request) layer.Identity {
		return rrCallers[r.Header.Get(lwUser)]
	})).Handler())
	t.Cleanup(srv.Close)
	return &lwEnv{url: srv.URL, st: st}
}

// rrOverlap stores the overlap record of one copy, owned by that copy, with
// its computation entry at the copy's version.
func rrOverlap(t *testing.T, st store.Store, layerID, owner, version, peer string, sim float64) {
	t.Helper()
	rec := store.OverlapRecord{OwnerLayer: layerID, Owner: owner, OwnerVersion: version, PeerLayer: "org-defaults",
		Peer: peer, PeerVersion: "1.0.0", Similarity: sim, ModelID: "m1", ComputedAt: rrNow}
	comp := store.OverlapComputation{Layer: layerID, ArtifactID: owner, Version: version, ModelID: "m1", ComputedAt: rrNow}
	if err := st.ReplaceOverlapRecords(context.Background(), lwTenant, comp, []store.OverlapRecord{rec}); err != nil {
		t.Fatalf("ReplaceOverlapRecords: %v", err)
	}
}

func rrUsage(t *testing.T, st store.Store, counts []store.UsageCount) {
	t.Helper()
	for i := range counts {
		counts[i].TenantID, counts[i].Day = lwTenant, rrDay
	}
	if err := st.AddUsageCounts(context.Background(), lwTenant, counts); err != nil {
		t.Fatalf("AddUsageCounts: %v", err)
	}
}

// rrGet reads path as user and fails the test on a status other than want.
func (e *lwEnv) rrGet(t *testing.T, path, user string, want int) lwResponse {
	t.Helper()
	r := e.do(t, http.MethodGet, path, user, nil, nil)
	if r.status != want {
		t.Fatalf("GET %s as %s: %d %s, want %d", path, user, r.status, r.body, want)
	}
	return r
}

func rrPath(endpoint string, kv ...string) string {
	q := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		q.Add(kv[i], kv[i+1])
	}
	return endpoint + "?" + q.Encode()
}

func rrOverlapReport(t *testing.T, r lwResponse) core.OverlapReport {
	t.Helper()
	var rep core.OverlapReport
	if err := json.Unmarshal(r.body, &rep); err != nil {
		t.Fatalf("decode overlap report: %v\n%s", err, r.body)
	}
	return rep
}

// rrDiagnostics renders each diagnostic as code@layer>peer@layer(similarity).
func rrDiagnostics(rep core.OverlapReport) string {
	var parts []string
	for _, d := range rep.Diagnostics {
		s := d.ArtifactID + "@" + d.Layer + " " + d.Code + " [" + d.Description + "]"
		for _, p := range d.Peers {
			s += " >" + p.ArtifactID + "@" + p.Layer
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, "\n")
}

// rrState renders the semantic_overlap member.
func rrState(t *testing.T, rep core.OverlapReport) string {
	t.Helper()
	b, err := json.Marshal(rep.SemanticOverlap)
	if err != nil {
		t.Fatalf("encode state: %v", err)
	}
	return string(b)
}

// Spec: §7.3.1 (Catalog overlap report), §4.6 (Same-ID copies) — under
// artifact with layer, GET /v1/overlap describes that layer's copy in place
// of the caller's serving copy: alice is served team-finance's copy, whose
// description collides with the approval artifact and whose record names it,
// and naming org-defaults reports that copy's thin description and its own
// semantic record instead, each diagnostic carrying the named layer, each
// peer the caller's serving layer of the peer, and semantic_overlap the
// computed and total counts of alice's serving copies. Naming the serving
// layer answers byte for byte as naming no layer, for alice and for carol,
// and an empty layer counts as absent.
func TestOverlapReport_LayerDescribesTheNamedCopy(t *testing.T) {
	t.Parallel()
	e := newRREnv(t, rrWorld{})
	serving := e.rrGet(t, rrPath("/v1/overlap", "artifact", lwID), "alice", http.StatusOK)
	named := e.rrGet(t, rrPath("/v1/overlap", "artifact", lwID, "layer", "org-defaults"), "alice", http.StatusOK)
	servingRep, namedRep := rrOverlapReport(t, serving), rrOverlapReport(t, named)
	wantServing := lwID + "@team-finance lint.colliding_descriptions [Pay a vendor invoice through the accounts payable queue.] >" + rrApprove + "@org-defaults\n" +
		lwID + "@team-finance lint.semantic_overlap [Pay a vendor invoice through the accounts payable queue.] >" + rrApprove + "@org-defaults"
	if got := rrDiagnostics(servingRep); got != wantServing {
		t.Errorf("alice's serving copy:\n got  %s\n want %s", got, wantServing)
	}
	wantNamed := lwID + "@org-defaults lint.semantic_overlap [Pay.] >" + rrRemit + "@org-defaults\n" +
		lwID + "@org-defaults lint.thin_description [Pay.]"
	if got := rrDiagnostics(namedRep); got != wantNamed {
		t.Errorf("org-defaults copy for alice:\n got  %s\n want %s", got, wantNamed)
	}
	if namedRep.Counts.Warning+namedRep.Counts.Info+namedRep.Counts.Error != 2 {
		t.Errorf("org-defaults copy counts = %+v, want two diagnostics", namedRep.Counts)
	}
	want := `{"state":"on","threshold":0.85,"model":"m1","computed":1,"total":4}`
	if got := rrState(t, namedRep); got != want || rrState(t, servingRep) != want {
		t.Errorf("semantic_overlap = %s and %s, want %s for both", got, rrState(t, servingRep), want)
	}
	for _, c := range []struct{ user, layerID string }{{"alice", "team-finance"}, {"carol", "org-defaults"}, {"alice", ""}} {
		bare := e.rrGet(t, rrPath("/v1/overlap", "artifact", lwID), c.user, http.StatusOK)
		withLayer := e.rrGet(t, rrPath("/v1/overlap", "artifact", lwID, "layer", c.layerID), c.user, http.StatusOK)
		if bare.comparable() != withLayer.comparable() {
			t.Errorf("%s with layer %q:\n%s\nwithout layer:\n%s", c.user, c.layerID, withLayer.comparable(), bare.comparable())
		}
	}
	// The threshold applies to the named copy's records as it does without
	// layer, and semantic_overlap reports the threshold the read applied.
	strict := rrOverlapReport(t, e.rrGet(t, rrPath("/v1/overlap", "artifact", lwID, "layer", "org-defaults", "threshold", "0.95"), "alice", http.StatusOK))
	if got := rrDiagnostics(strict); got != lwID+"@org-defaults lint.thin_description [Pay.]" || *strict.SemanticOverlap.Threshold != 0.95 {
		t.Errorf("threshold 0.95 on the org-defaults copy: %s, threshold %v", got, *strict.SemanticOverlap.Threshold)
	}
}

// Spec: §7.3.1 (Catalog overlap report), §4.6 (Same-ID copies, Layer-qualified
// reads), §6.3.1 — a named layer that does not exist, that carol cannot see,
// that is soft-deleted, or that she sees and that holds no copy of the ID
// answers with no diagnostic, counts of zero, and the semantic_overlap of
// the request without layer, byte for byte alike, in two worlds that differ
// only in whether bob-personal, which carol cannot see, holds a copy of the
// ID. team-finance holds a copy and is hidden from carol in both. A caller
// whose read scopes exclude the ID receives the same answer for every layer,
// the copy's own layer included.
func TestOverlapReport_HiddenAndMissingLayersAnswerAlike(t *testing.T) {
	t.Parallel()
	var first string
	for _, w := range []rrWorld{{bobCopy: false}, {bobCopy: true}} {
		e := newRREnv(t, w)
		bare := rrOverlapReport(t, e.rrGet(t, rrPath("/v1/overlap", "artifact", lwID), "carol", http.StatusOK))
		for _, l := range []string{"no-such-layer", "team-finance", "bob-personal", "old-ap", "org-tools"} {
			r := e.rrGet(t, rrPath("/v1/overlap", "artifact", lwID, "layer", l), "carol", http.StatusOK)
			rep := rrOverlapReport(t, r)
			if len(rep.Diagnostics) != 0 || rep.Counts != (core.OverlapReportCounts{}) || rrState(t, rep) != rrState(t, bare) {
				t.Errorf("world %+v, layer %s: %s, want no diagnostic and the state %s", w, l, r.body, rrState(t, bare))
			}
			if first == "" {
				first = r.comparable()
			} else if r.comparable() != first {
				t.Errorf("world %+v, layer %s answered differently:\n%s\nfirst answer:\n%s", w, l, r.comparable(), first)
			}
		}
		scopedFirst := ""
		for _, l := range []string{"org-defaults", "team-finance", "no-such-layer"} {
			r := e.rrGet(t, rrPath("/v1/overlap", "artifact", lwID, "layer", l), "scoped", http.StatusOK)
			if rep := rrOverlapReport(t, r); len(rep.Diagnostics) != 0 || rep.Counts != (core.OverlapReportCounts{}) {
				t.Errorf("world %+v, scoped caller, layer %s: %s, want no diagnostic", w, l, r.body)
			}
			if scopedFirst == "" {
				scopedFirst = r.comparable()
			} else if r.comparable() != scopedFirst {
				t.Errorf("world %+v, scoped caller, layer %s answered differently:\n%s\nfirst:\n%s", w, l, r.comparable(), scopedFirst)
			}
		}
	}
}

// Spec: §7.3.1 (Catalog overlap report), §6.10 — layer is accepted only
// together with artifact, and a request that carries it without artifact,
// or with an empty artifact, is rejected with registry.invalid_argument.
//
// Matrix: §6.10 (registry.invalid_argument)
func TestOverlapReport_LayerWithoutArtifactIsRefused(t *testing.T) {
	t.Parallel()
	e := newRREnv(t, rrWorld{})
	for _, path := range []string{
		rrPath("/v1/overlap", "layer", "org-defaults"),
		rrPath("/v1/overlap", "layer", "org-defaults", "artifact", ""),
		rrPath("/v1/overlap", "layer", "no-such-layer", "threshold", "0.9"),
	} {
		r := e.rrGet(t, path, "alice", http.StatusBadRequest)
		if rrCode(r) != "registry.invalid_argument" {
			t.Errorf("GET %s: %s, want registry.invalid_argument", path, r.body)
		}
	}
}

func rrUsageReport(t *testing.T, r lwResponse) core.UsageReport {
	t.Helper()
	var rep core.UsageReport
	if err := json.Unmarshal(r.body, &rep); err != nil {
		t.Fatalf("decode usage report: %v\n%s", err, r.body)
	}
	return rep
}

// rrUsageSummary renders the report's covered layers, totals, and artifact
// entries.
func rrUsageSummary(rep core.UsageReport) string {
	var b strings.Builder
	b.WriteString("layers:")
	for _, l := range rep.Layers {
		b.WriteString(" " + l.Layer + "=" + countsOf(l.UsageCounts))
	}
	b.WriteString(" totals=" + countsOf(rep.Totals.UsageCounts) + " artifacts:")
	for _, a := range rep.Artifacts {
		b.WriteString(" " + a.ArtifactID + "@" + a.Layer + "/" + a.Type + "=" + countsOf(a.UsageCounts))
	}
	return b.String()
}

func countsOf(c core.UsageCounts) string {
	b, _ := json.Marshal(c)
	return string(b)
}

// Spec: §8.7 (The report), §4.6 (Same-ID copies) — under copy_layer with one
// artifact, the usage report covers the named layer alone and lists that
// layer's copy whether or not the layer serves the caller, with the named
// layer, the copy's type, and counts that sum only the rows recorded under
// that layer for the ID. Without copy_layer the entry is the serving copy,
// whose counts sum the ID's rows in every covered layer. Naming the serving
// layer answers as layer naming it does, an empty copy_layer counts as
// absent, and POST answers as GET.
func TestUsageReport_CopyLayerCountsTheNamedCopy(t *testing.T) {
	t.Parallel()
	e := newRREnv(t, rrWorld{bobCopy: true})
	named := e.rrGet(t, rrPath("/v1/usage", "artifact", lwID, "copy_layer", "org-defaults", "granularity", "day", "days", "1"), "alice", http.StatusOK)
	rep := rrUsageReport(t, named)
	want := `layers: org-defaults={"loads":7,"syncs":0,"search_hits":4} totals={"loads":7,"syncs":0,"search_hits":4} ` +
		`artifacts: ` + lwID + `@org-defaults/agent={"loads":5,"syncs":0,"search_hits":0}`
	if got := rrUsageSummary(rep); got != want {
		t.Errorf("alice's report on the org-defaults copy:\n got  %s\n want %s", got, want)
	}
	if a := rep.Artifacts; len(a) != 1 || len(a[0].ByClient) != 1 || a[0].ByClient["mcp"].Loads != 5 ||
		len(a[0].Series) != 1 || a[0].Series[0].Loads != 5 || rep.ArtifactCount != 1 || rep.NextCursor != nil {
		t.Errorf("the copy's breakdown and series count the org-defaults rows alone: %s", named.body)
	}
	serving := rrUsageReport(t, e.rrGet(t, rrPath("/v1/usage", "artifact", lwID), "alice", http.StatusOK))
	if a := serving.Artifacts; len(a) != 1 || a[0].Layer != "team-finance" || a[0].Type != "rule" || a[0].Loads != 12 || len(serving.Layers) != 3 {
		t.Errorf("alice's serving copy without copy_layer: %s", rrUsageSummary(serving))
	}
	for _, c := range []struct{ a, b string }{
		{rrPath("/v1/usage", "artifact", lwID, "copy_layer", "team-finance"), rrPath("/v1/usage", "artifact", lwID, "layer", "team-finance")},
		{rrPath("/v1/usage", "artifact", lwID, "copy_layer", ""), rrPath("/v1/usage", "artifact", lwID)},
		{rrPath("/v1/usage", "copy_layer", ""), rrPath("/v1/usage")},
	} {
		if a, b := e.rrGet(t, c.a, "alice", http.StatusOK), e.rrGet(t, c.b, "alice", http.StatusOK); a.comparable() != b.comparable() {
			t.Errorf("GET %s:\n%s\nGET %s:\n%s", c.a, a.comparable(), c.b, b.comparable())
		}
	}
	for _, c := range []struct{ body, get string }{
		{`{"artifacts":["` + lwID + `"],"copy_layer":"org-defaults","granularity":"day","days":1}`, named.comparable()},
		{`{"artifacts":["` + lwID + `"],"copy_layer":""}`, e.rrGet(t, rrPath("/v1/usage", "artifact", lwID), "alice", http.StatusOK).comparable()},
	} {
		if r := e.do(t, http.MethodPost, "/v1/usage", "alice", nil, []byte(c.body)); r.comparable() != c.get {
			t.Errorf("POST %s:\n%s\nGET:\n%s", c.body, r.comparable(), c.get)
		}
	}
}

// Spec: §8.7 (The report), §4.6 (Same-ID copies, Layer-qualified reads),
// §6.3.1 — a copy_layer that names a layer carol cannot see, that does not
// exist, or that is soft-deleted covers no layer: layers and artifacts are
// empty and every total is zero, byte for byte alike in two worlds that
// differ only in whether bob-personal, which carol cannot see, holds the ID.
// A visible layer without the copy covers that layer and lists nothing, and
// for a caller whose read scopes exclude the ID, the copy's own layer covers
// the layer's allowed rows and lists nothing.
func TestUsageReport_HiddenCopyLayerAnswersAsNoLayer(t *testing.T) {
	t.Parallel()
	var first string
	for _, w := range []rrWorld{{bobCopy: false}, {bobCopy: true}} {
		e := newRREnv(t, w)
		for _, l := range []string{"no-such-layer", "team-finance", "bob-personal", "old-ap"} {
			r := e.rrGet(t, rrPath("/v1/usage", "artifact", lwID, "copy_layer", l), "carol", http.StatusOK)
			if got, want := rrUsageSummary(rrUsageReport(t, r)), `layers: totals={"loads":0,"syncs":0,"search_hits":0} artifacts:`; got != want {
				t.Errorf("world %+v, copy_layer %s: %s, want %s", w, l, got, want)
			}
			if first == "" {
				first = r.comparable()
			} else if r.comparable() != first {
				t.Errorf("world %+v, copy_layer %s answered differently:\n%s\nfirst:\n%s", w, l, r.comparable(), first)
			}
		}
		empty := rrUsageReport(t, e.rrGet(t, rrPath("/v1/usage", "artifact", lwID, "copy_layer", "org-tools"), "carol", http.StatusOK))
		if got, want := rrUsageSummary(empty), `layers: org-tools={"loads":3,"syncs":0,"search_hits":0} totals={"loads":3,"syncs":0,"search_hits":0} artifacts:`; got != want {
			t.Errorf("world %+v, a visible layer without the copy: %s, want %s", w, got, want)
		}
		scoped := rrUsageReport(t, e.rrGet(t, rrPath("/v1/usage", "artifact", lwID, "copy_layer", "org-defaults"), "scoped", http.StatusOK))
		if got, want := rrUsageSummary(scoped), `layers: org-defaults={"loads":2,"syncs":0,"search_hits":0} totals={"loads":2,"syncs":0,"search_hits":0} artifacts:`; got != want {
			t.Errorf("world %+v, a scoped caller on the copy's layer: %s, want %s", w, got, want)
		}
	}
}

// Spec: §8.7 (The report) — type, query, sort, order, limit, and cursor
// apply to the list of at most one entry that copy_layer selects: a type or
// a query the copy does not match leaves it empty, each sort and order list
// it, a cursor continues after its position, so the entry appears after a
// position it follows and not after one it precedes, and a cursor issued
// under another sort is rejected.
func TestUsageReport_CopyLayerWithListParameters(t *testing.T) {
	t.Parallel()
	e := newRREnv(t, rrWorld{})
	copyOf := func(kv ...string) core.UsageReport {
		t.Helper()
		args := append([]string{"artifact", lwID, "copy_layer", "org-defaults"}, kv...)
		return rrUsageReport(t, e.rrGet(t, rrPath("/v1/usage", args...), "alice", http.StatusOK))
	}
	cursorOf := func(kv ...string) string {
		t.Helper()
		rep := rrUsageReport(t, e.rrGet(t, rrPath("/v1/usage", kv...), "alice", http.StatusOK))
		if rep.NextCursor == nil {
			t.Fatalf("no next_cursor for %v", kv)
		}
		return *rep.NextCursor
	}
	listed := func(rep core.UsageReport) string {
		ids := make([]string, 0, len(rep.Artifacts))
		for _, a := range rep.Artifacts {
			ids = append(ids, a.Layer+"/"+a.ArtifactID)
		}
		return strings.Join(ids, ",")
	}
	copyEntry := "org-defaults/" + lwID
	afterHigher := cursorOf("artifact", lwID, "artifact", rrApprove, "limit", "1")
	afterLower := cursorOf("artifact", rrApprove, "artifact", rrRemit, "limit", "1")
	for _, c := range []struct {
		name string
		rep  core.UsageReport
		want string
	}{
		{"type of the serving copy", copyOf("type", "rule"), ""},
		{"type of the named copy", copyOf("type", "agent"), copyEntry},
		{"query it does not match", copyOf("query", "remit"), ""},
		{"query in another case", copyOf("query", "PAY-INVOICE"), copyEntry},
		{"sort by syncs ascending", copyOf("sort", "syncs", "order", "asc"), copyEntry},
		{"sort by last_loaded", copyOf("sort", "last_loaded", "limit", "1"), copyEntry},
		{"cursor before the entry", copyOf("cursor", afterHigher), copyEntry},
		{"cursor after the entry", copyOf("cursor", afterLower), ""},
	} {
		if got := listed(c.rep); got != c.want {
			t.Errorf("%s: artifacts %q, want %q", c.name, got, c.want)
		}
	}
	if rep := copyOf("cursor", afterLower); rep.ArtifactCount != 1 || len(rep.Layers) != 1 {
		t.Errorf("a page past the entry keeps artifact_count 1 and the layer: %+v", rep)
	}
	other := cursorOf("artifact", lwID, "artifact", rrApprove, "limit", "1", "sort", "syncs")
	r := e.rrGet(t, rrPath("/v1/usage", "artifact", lwID, "copy_layer", "org-defaults", "cursor", other), "alice", http.StatusBadRequest)
	if rrCode(r) != "registry.invalid_argument" {
		t.Errorf("a cursor of another sort: %s", r.body)
	}
}

// Spec: §8.7 (The report), §6.10 — a copy_layer that repeats, that comes
// without exactly one artifact, or that comes with layer is rejected with
// registry.invalid_argument, on GET and on POST.
//
// Matrix: §6.10 (registry.invalid_argument)
func TestUsageReport_CopyLayerRefusals(t *testing.T) {
	t.Parallel()
	e := newRREnv(t, rrWorld{})
	refused := func(r lwResponse, what string) {
		t.Helper()
		if r.status != http.StatusBadRequest || rrCode(r) != "registry.invalid_argument" {
			t.Errorf("%s: %d %s, want registry.invalid_argument", what, r.status, r.body)
		}
	}
	for _, path := range []string{
		rrPath("/v1/usage", "artifact", lwID, "copy_layer", "org-defaults", "copy_layer", "team-finance"),
		rrPath("/v1/usage", "artifact", lwID, "copy_layer", "org-defaults", "copy_layer", "org-defaults"),
		rrPath("/v1/usage", "copy_layer", "org-defaults"),
		rrPath("/v1/usage", "artifact", lwID, "artifact", rrApprove, "copy_layer", "org-defaults"),
		rrPath("/v1/usage", "artifact", lwID, "copy_layer", "org-defaults", "layer", "org-defaults"),
		rrPath("/v1/usage", "artifact", lwID, "copy_layer", "no-such-layer", "layer", ""),
	} {
		refused(e.do(t, http.MethodGet, path, "carol", nil, nil), "GET "+path)
	}
	for _, body := range []string{
		`{"copy_layer":"org-defaults"}`,
		`{"artifacts":["` + lwID + `","` + rrApprove + `"],"copy_layer":"org-defaults"}`,
		`{"artifacts":["` + lwID + `"],"layers":["org-defaults"],"copy_layer":"org-defaults"}`,
	} {
		refused(e.do(t, http.MethodPost, "/v1/usage", "carol", nil, []byte(body)), "POST "+body)
	}
}

// rrCode returns the code of the §6.10 error envelope r carries.
func rrCode(r lwResponse) string {
	var env struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(r.body, &env)
	return env.Code
}
