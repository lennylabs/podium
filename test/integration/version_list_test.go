package integration

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/clock"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
)

// The version list world. lwID has a copy in org-defaults, which carol is
// served, with five servable versions, a soft-deleted one, and a retired one;
// team-finance holds a copy that serves alice; bob-personal holds bob's own
// copy; old-ap is a soft-deleted layer that held a copy; and org-tools holds
// no copy of lwID. vlSecret is held by team-finance alone, and vlOld is an
// org-defaults artifact whose every version is deprecated.
const (
	vlSecret = "finance/ap/secret-terms"
	vlOld    = "tools/old-export"
	vlLegacy = "tools/legacy"
)

var vlBase = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// vlCallers resolves each request's identity. scoped is an acme-finance
// member whose token reads vlOld alone, and public is a public-mode caller,
// whose bypass view admits the empty layer.
var vlCallers = map[string]layer.Identity{
	"alice":  {Sub: "alice", Groups: []string{lwFinance}, IsAuthenticated: true},
	"bob":    {Sub: "bob", Groups: []string{lwFinance}, IsAuthenticated: true},
	"carol":  {Sub: "carol", IsAuthenticated: true},
	"scoped": {Sub: "scoped", Groups: []string{lwFinance}, IsAuthenticated: true, Scopes: []string{"podium:read:" + vlOld}},
	"public": {IsPublic: true},
}

// vlFactory opens one store the version list cases run against.
type vlFactory struct {
	name string
	open func(t *testing.T) store.Store
}

// vlStores returns a memory store, a SQLite store, and, when
// PODIUM_POSTGRES_DSN is set, a Postgres store reset for the test.
func vlStores() []vlFactory {
	out := []vlFactory{
		{"memory", func(t *testing.T) store.Store { return store.NewMemory() }},
		{"sqlite", func(t *testing.T) store.Store {
			st, err := store.OpenSQLite(filepath.Join(t.TempDir(), "registry.db"))
			if err != nil {
				t.Fatalf("OpenSQLite: %v", err)
			}
			t.Cleanup(func() { _ = st.Close() })
			return st
		}},
	}
	if dsn := os.Getenv("PODIUM_POSTGRES_DSN"); dsn != "" {
		out = append(out, vlFactory{"postgres", func(t *testing.T) store.Store {
			lockPostgresReset(t)
			pg, err := store.OpenPostgres(dsn)
			if err != nil {
				t.Skipf("OpenPostgres: %v (database unreachable)", err)
			}
			t.Cleanup(func() { _ = pg.Close() })
			if err := pg.ResetForTest(context.Background()); err != nil {
				t.Fatalf("ResetForTest: %v", err)
			}
			return pg
		}})
	}
	return out
}

// vlRow is one stored version. A deprecated row states the flag in its
// manifest as well as in its column, because a load serves the value its
// bytes resolve to.
func vlRow(id, layerID, ver, typ string, at time.Time, deprecated bool) store.ManifestRecord {
	fm := "---\ntype: " + typ + "\nname: x\ndescription: Pay an invoice.\n"
	if deprecated {
		fm += "deprecated: true\n"
	}
	body := id + "@" + ver + " in " + layerID + "\n"
	return store.ManifestRecord{
		TenantID: lwTenant, ArtifactID: id, Version: ver, Type: typ, Layer: layerID,
		Description: "Pay an invoice.", IngestedAt: at, Deprecated: deprecated,
		Frontmatter: []byte(fm + "---\n" + body), Body: []byte(body),
	}
}

// vlOrgVersions is the servable versions of org-defaults' copy of lwID. 1.0.1
// and 1.0.2 share an ingest time, 1.0.1 is a backport ingested after 1.1.0,
// and 2.0.0, the most recent, is deprecated, so latest is 1.0.2.
func vlOrgVersions() []store.ManifestRecord {
	verified := vlRow(lwID, "org-defaults", "1.1.0", "agent", vlBase.Add(time.Hour), false)
	verified.AttestationOutcome = store.OutcomeVerified
	failed := vlRow(lwID, "org-defaults", "1.0.0", "agent", vlBase, false)
	failed.AttestationOutcome = store.OutcomeFailed
	failed.AttestationFailure = &store.AttestationFailure{Code: "ingest.attestation_missing", Scope: "artifact"}
	return []store.ManifestRecord{
		failed,
		verified,
		vlRow(lwID, "org-defaults", "1.0.1", "agent", vlBase.Add(2*time.Hour), false),
		vlRow(lwID, "org-defaults", "1.0.2", "agent", vlBase.Add(2*time.Hour), false),
		vlRow(lwID, "org-defaults", "2.0.0", "agent", vlBase.Add(3*time.Hour), true),
	}
}

// vlOrgOrder is the list order of vlOrgVersions.
var vlOrgOrder = []string{"2.0.0", "1.0.2", "1.0.1", "1.1.0", "1.0.0"}

// newVLEnv stores the version list world over st and serves it, recording the
// core audit events and counting uses on a frozen clock.
func newVLEnv(t *testing.T, st store.Store, opts ...server.Option) *lwEnv {
	t.Helper()
	ctx := context.Background()
	if err := st.CreateTenant(ctx, store.Tenant{ID: lwTenant, Name: lwTenant}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	rlvLayer(t, st, store.LayerConfig{TenantID: lwTenant, ID: "org-defaults", Order: 1, Organization: true})
	rlvLayer(t, st, store.LayerConfig{TenantID: lwTenant, ID: "team-finance", Order: 2, Groups: []string{lwFinance}})
	rlvLayer(t, st, store.LayerConfig{TenantID: lwTenant, ID: "org-tools", Order: 3, Organization: true})
	rlvLayer(t, st, store.LayerConfig{TenantID: lwTenant, ID: "old-ap", Order: 4, Organization: true})
	rlvLayer(t, st, store.LayerConfig{TenantID: lwTenant, ID: "bob-personal", Order: 1, UserDefined: true, Owner: "bob", Users: []string{"bob"}})
	// 0.5.0 is stored with the servable versions and then soft-deleted: the
	// layer's removal tombstones every version, and storing the rest again
	// restores them alone.
	org := vlOrgVersions()
	for _, m := range append(org, vlRow(lwID, "org-defaults", "0.5.0", "agent", vlBase.Add(-time.Hour), false)) {
		rlvManifest(t, st, m)
	}
	if err := st.SoftDeleteArtifacts(ctx, lwTenant, "org-defaults", []string{lwID}, vlBase.Add(4*time.Hour), ""); err != nil {
		t.Fatalf("SoftDeleteArtifacts: %v", err)
	}
	for _, m := range org {
		rlvManifest(t, st, m)
	}
	// 0.9.0 is a row of a removed type, which the §4.1 rule retires.
	rlvManifest(t, st, vlRow(lwID, "org-defaults", "0.9.0", "command", vlBase.Add(5*time.Hour), false))
	rlvManifest(t, st, vlRow(lwID, "team-finance", "1.2.0", "agent", vlBase.Add(time.Hour), false))
	rlvManifest(t, st, vlRow(lwID, "bob-personal", "1.4.0", "agent", vlBase.Add(time.Hour), false))
	rlvManifest(t, st, vlRow(lwID, "old-ap", "1.3.0", "agent", vlBase.Add(time.Hour), false))
	rlvManifest(t, st, vlRow(rrTool, "org-tools", "1.0.0", "agent", vlBase, false))
	rlvManifest(t, st, vlRow(vlSecret, "team-finance", "1.0.0", "agent", vlBase, false))
	rlvManifest(t, st, vlRow(vlOld, "org-defaults", "1.0.0", "agent", vlBase, true))
	rlvManifest(t, st, vlRow(vlOld, "org-defaults", "1.1.0", "agent", vlBase.Add(time.Hour), true))
	if err := st.DeleteLayerConfig(ctx, lwTenant, "old-ap"); err != nil {
		t.Fatalf("DeleteLayerConfig: %v", err)
	}
	e := &lwEnv{st: st}
	reg := core.New(st, lwTenant, nil).WithAudit(e.record).
		WithUsageCounts(core.NewUsageCounter(clock.NewFrozen(vlBase.Add(24 * time.Hour))))
	opts = append(opts, server.WithIdentityResolver(func(r *http.Request) layer.Identity {
		return vlCallers[r.Header.Get(lwUser)]
	}))
	srv := httptest.NewServer(server.New(reg, opts...).Handler())
	t.Cleanup(srv.Close)
	e.url = srv.URL
	return e
}

// vlList is the decoded version list response.
type vlList struct {
	ID           string            `json:"id"`
	Layer        *string           `json:"layer"`
	Latest       string            `json:"latest"`
	VersionCount int               `json:"version_count"`
	Versions     []json.RawMessage `json:"versions"`
	NextCursor   *string           `json:"next_cursor"`
}

// vlEntry is one decoded element of versions.
type vlEntry struct {
	Version            string          `json:"version"`
	IngestedAt         string          `json:"ingested_at"`
	Deprecated         *bool           `json:"deprecated"`
	AttestationOutcome json.RawMessage `json:"attestation_outcome"`
}

func vlPath(kv ...string) string {
	q := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		q.Set(kv[i], kv[i+1])
	}
	return "/v1/artifact_versions?" + q.Encode()
}

// vlGet requests path as user, requires status want, and decodes a 200 body.
func (e *lwEnv) vlGet(t *testing.T, path, user string, want int) (lwResponse, vlList) {
	t.Helper()
	r := e.do(t, http.MethodGet, path, user, nil, nil)
	if r.status != want {
		t.Fatalf("%s as %s = %d %s, want %d", path, user, r.status, r.body, want)
	}
	var out vlList
	if want == http.StatusOK {
		if err := json.Unmarshal(r.body, &out); err != nil {
			t.Fatalf("decode %s: %v", r.body, err)
		}
	}
	return r, out
}

func vlEntries(t *testing.T, l vlList) []vlEntry {
	t.Helper()
	out := make([]vlEntry, len(l.Versions))
	for i, raw := range l.Versions {
		if err := json.Unmarshal(raw, &out[i]); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
	}
	return out
}

func vlVersions(t *testing.T, l vlList) []string {
	t.Helper()
	var out []string
	for _, v := range vlEntries(t, l) {
		out = append(out, v.Version)
	}
	return out
}

// vlEach runs body against a fresh world on every store.
func vlEach(t *testing.T, body func(t *testing.T, e *lwEnv)) {
	t.Helper()
	for _, f := range vlStores() {
		t.Run(f.name, func(t *testing.T) {
			body(t, newVLEnv(t, f.open(t)))
		})
	}
}

// Spec: §7.3.6 (Version list), §4.6 (Same-ID copies), §4.7.6, §4.1, §8.4 —
// the list holds every servable version of the caller's serving copy, and of
// a named layer's copy, deprecated versions included and marked, a
// soft-deleted and a retired row absent, in descending ingest time with ties
// in descending semver precedence; latest names the version a load naming no
// version serves; ingested_at is in the artifact_revision form; and the layer
// member names the copy listed.
func TestVersionList_ListsTheServingCopyNewestFirst(t *testing.T) {
	vlEach(t, func(t *testing.T, e *lwEnv) {
		_, l := e.vlGet(t, vlPath("id", lwID), "carol", http.StatusOK)
		if got := strings.Join(vlVersions(t, l), ","); got != strings.Join(vlOrgOrder, ",") {
			t.Errorf("carol's versions = %s, want %s", got, strings.Join(vlOrgOrder, ","))
		}
		if l.ID != lwID || l.Layer == nil || *l.Layer != "org-defaults" || l.VersionCount != 5 || l.NextCursor != nil {
			t.Errorf("carol's list = %+v, want id %s, layer org-defaults, 5 versions, no cursor", l, lwID)
		}
		load := lwDecode(t, e.do(t, http.MethodGet, lwLoadPath(lwQuery()), "carol", nil, nil))
		if l.Latest != "1.0.2" || l.Latest != load.Version {
			t.Errorf("latest = %s, plain load serves %s, want 1.0.2 for both", l.Latest, load.Version)
		}
		for _, v := range vlEntries(t, l) {
			wantDep := v.Version == "2.0.0"
			if (v.Deprecated != nil) != wantDep || (v.Deprecated != nil && !*v.Deprecated) {
				t.Errorf("%s deprecated = %v, want present and true only on 2.0.0", v.Version, v.Deprecated)
			}
			if _, err := time.Parse("2006-01-02T15:04:05.000000Z", v.IngestedAt); err != nil {
				t.Errorf("%s ingested_at %q is not in the artifact_revision form: %v", v.Version, v.IngestedAt, err)
			}
		}
		if got := vlEntries(t, l)[0].IngestedAt; got != "2026-01-01T03:00:00.000000Z" {
			t.Errorf("2.0.0 ingested_at = %s, want 2026-01-01T03:00:00.000000Z", got)
		}

		_, alice := e.vlGet(t, vlPath("id", lwID), "alice", http.StatusOK)
		if alice.Layer == nil || *alice.Layer != "team-finance" || strings.Join(vlVersions(t, alice), ",") != "1.2.0" || alice.Latest != "1.2.0" {
			t.Errorf("alice's list = %+v, want team-finance's copy at 1.2.0", alice)
		}
		_, named := e.vlGet(t, vlPath("id", lwID, "layer", "org-defaults"), "alice", http.StatusOK)
		if named.Layer == nil || *named.Layer != "org-defaults" || strings.Join(vlVersions(t, named), ",") != strings.Join(vlOrgOrder, ",") || named.Latest != "1.0.2" {
			t.Errorf("alice's org-defaults list = %+v, want the org-defaults copy", named)
		}
		_, bob := e.vlGet(t, vlPath("id", lwID, "layer", ""), "bob", http.StatusOK)
		if bob.Layer == nil || *bob.Layer != "bob-personal" {
			t.Errorf("bob's list with an empty layer = %+v, want his serving copy in bob-personal", bob)
		}
	})
}

// Spec: §7.3.6 (Version list), §7.2 (Attestation members) — each element's
// attestation_outcome equals the member a load of that version of the copy
// carries, and an element whose outcome is not_evaluated carries none.
func TestVersionList_OutcomeMatchesTheLoad(t *testing.T) {
	vlEach(t, func(t *testing.T, e *lwEnv) {
		_, l := e.vlGet(t, vlPath("id", lwID, "layer", "org-defaults"), "carol", http.StatusOK)
		seen := map[string]bool{}
		for _, v := range vlEntries(t, l) {
			r := e.do(t, http.MethodGet, lwLoadPath(lwQuery("version", v.Version, "layer", "org-defaults")), "carol", nil, nil)
			var load struct {
				AttestationOutcome json.RawMessage `json:"attestation_outcome"`
			}
			if err := json.Unmarshal(r.body, &load); err != nil {
				t.Fatalf("decode load of %s: %v", v.Version, err)
			}
			if !bytes.Equal(compactJSON(t, v.AttestationOutcome), compactJSON(t, load.AttestationOutcome)) {
				t.Errorf("%s outcome = %s, the load carries %s", v.Version, v.AttestationOutcome, load.AttestationOutcome)
			}
			if len(v.AttestationOutcome) > 0 {
				var o struct {
					Outcome string `json:"outcome"`
				}
				_ = json.Unmarshal(v.AttestationOutcome, &o)
				seen[v.Version+"="+o.Outcome] = true
			}
		}
		if !seen["1.1.0=verified"] || !seen["1.0.0=failed"] || len(seen) != 2 {
			t.Errorf("outcomes seen = %v, want 1.1.0 verified and 1.0.0 failed alone", seen)
		}
	})
}

// vlForgedCursor encodes body as a cursor the registry did not issue.
func vlForgedCursor(t *testing.T, body string) string {
	t.Helper()
	return base64.RawURLEncoding.EncodeToString([]byte(body))
}

// compactJSON returns raw compacted, or nil for an absent member.
func compactJSON(t *testing.T, raw json.RawMessage) []byte {
	t.Helper()
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		t.Fatalf("compact %s: %v", raw, err)
	}
	return b.Bytes()
}

// Spec: §7.3.6 (Version list), §4.7.6 — latest is the version a load naming no
// version serves whatever query and the page hold: the most recently ingested
// non-deprecated version, or the most recently ingested one when every
// version is deprecated. query narrows the list by containment, byte for byte,
// and version_count counts the matches; a query that matches nothing is an
// empty list.
func TestVersionList_QueryAndLatest(t *testing.T) {
	vlEach(t, func(t *testing.T, e *lwEnv) {
		for _, c := range []struct {
			query, want string
		}{
			{"1.0", "1.0.2,1.0.1,1.1.0,1.0.0"},
			{"1.0.", "1.0.2,1.0.1,1.0.0"},
			{"2.0", "2.0.0"},
			{".1.", "1.1.0"},
			{"9", ""},
		} {
			_, l := e.vlGet(t, vlPath("id", lwID, "query", c.query), "carol", http.StatusOK)
			if got := strings.Join(vlVersions(t, l), ","); got != c.want || l.VersionCount != len(vlVersions(t, l)) || l.Latest != "1.0.2" {
				t.Errorf("query %q = %s (count %d, latest %s), want %s with latest 1.0.2", c.query, got, l.VersionCount, l.Latest, c.want)
			}
			if l.Versions == nil {
				t.Errorf("query %q: versions is null, want an array", c.query)
			}
		}
		// Spec: §7.3.6 (Version list) — an empty cursor is treated as absent.
		_, page := e.vlGet(t, vlPath("id", lwID, "limit", "1", "cursor", ""), "carol", http.StatusOK)
		if page.Latest != "1.0.2" || strings.Join(vlVersions(t, page), ",") != "2.0.0" || page.VersionCount != 5 {
			t.Errorf("first page of one = %+v, want 2.0.0 with latest 1.0.2 and 5 versions", page)
		}
		_, old := e.vlGet(t, vlPath("id", vlOld), "carol", http.StatusOK)
		load := lwDecode(t, e.do(t, http.MethodGet, lwLoadPath(url.Values{"id": {vlOld}}), "carol", nil, nil))
		if old.Latest != "1.1.0" || old.Latest != load.Version || old.VersionCount != 2 {
			t.Errorf("every version deprecated: latest %s, load %s, count %d; want 1.1.0 for both and 2 versions", old.Latest, load.Version, old.VersionCount)
		}
	})
}

// Spec: §7.3.6 (Version list) — following next_cursor lists every version
// once, the cursor is null after the last page, and a version ingested after
// the first page was read lies before the position and appears on no later
// page.
func TestVersionList_CursorListsEveryVersionOnce(t *testing.T) {
	vlEach(t, func(t *testing.T, e *lwEnv) {
		var got []string
		path := vlPath("id", lwID, "limit", "2")
		for pages := 0; ; pages++ {
			if pages > 5 {
				t.Fatal("the cursor does not end")
			}
			_, l := e.vlGet(t, path, "carol", http.StatusOK)
			got = append(got, vlVersions(t, l)...)
			if pages == 0 {
				if l.VersionCount != 5 || l.Latest != "1.0.2" {
					t.Errorf("first page: count %d, latest %s, want 5 and 1.0.2", l.VersionCount, l.Latest)
				}
				rlvManifest(t, e.st, vlRow(lwID, "org-defaults", "3.0.0", "agent", vlBase.Add(10*time.Hour), false))
			}
			if l.NextCursor == nil {
				break
			}
			path = vlPath("id", lwID, "limit", "2", "cursor", *l.NextCursor)
		}
		if strings.Join(got, ",") != strings.Join(vlOrgOrder, ",") {
			t.Errorf("paged versions = %v, want %v once each", got, vlOrgOrder)
		}
	})
}

// Spec: §7.3.6 (Version list), §6.10 — an id that is absent, empty, or holds
// @, a limit outside 1 to 200, a query over 200 characters, and a cursor that
// does not parse or that names another id, layer, or query are refused with
// registry.invalid_argument, also on a request that names a layer the caller
// cannot see, before anything is resolved.
func TestVersionList_RefusesParametersOutsideTheirValues(t *testing.T) {
	vlEach(t, func(t *testing.T, e *lwEnv) {
		_, first := e.vlGet(t, vlPath("id", lwID, "limit", "1"), "carol", http.StatusOK)
		if first.NextCursor == nil {
			t.Fatal("a page of one carries no cursor")
		}
		cursor := *first.NextCursor
		long := strings.Repeat("é", 201)
		for _, path := range []string{
			"/v1/artifact_versions",
			vlPath("id", ""),
			vlPath("id", lwID+"@1.0.0"),
			vlPath("id", lwID+"@layer:org-defaults"),
			vlPath("id", lwID, "limit", "0"),
			vlPath("id", lwID, "limit", "201"),
			vlPath("id", lwID, "limit", "-1"),
			vlPath("id", lwID, "limit", "two"),
			vlPath("id", lwID, "limit", ""),
			vlPath("id", lwID, "query", long),
			vlPath("id", lwID, "cursor", "not-a-cursor"),
			vlPath("id", lwID, "cursor", "e30"),
			// Spec: §7.3.6 (Version list) — a cursor without its position,
			// the ingest time or the version, does not parse.
			vlPath("id", lwID, "cursor", vlForgedCursor(t, `{"id":"`+lwID+`","v":"1.0.2"}`)),
			vlPath("id", lwID, "cursor", vlForgedCursor(t, `{"id":"`+lwID+`","t":"2026-01-01T02:00:00Z"}`)),
			vlPath("id", vlOld, "cursor", cursor),
			vlPath("id", lwID, "layer", "org-defaults", "cursor", cursor),
			vlPath("id", lwID, "query", "1", "cursor", cursor),
			vlPath("id", lwID, "layer", "team-finance", "limit", "0"),
			vlPath("id", lwID, "layer", "no-such-layer", "query", long),
		} {
			r := e.do(t, http.MethodGet, path, "carol", nil, nil)
			if r.status != http.StatusBadRequest || !strings.Contains(string(r.body), `"registry.invalid_argument"`) {
				t.Errorf("%s = %d %s, want 400 registry.invalid_argument", path, r.status, r.body)
			}
		}
		if _, l := e.vlGet(t, vlPath("id", lwID, "limit", "200", "query", strings.Repeat("é", 200)), "carol", http.StatusOK); l.VersionCount != 0 {
			t.Errorf("a 200-character query matched %d versions", l.VersionCount)
		}
		if r := e.do(t, http.MethodPost, vlPath("id", lwID), "carol", nil, nil); r.status != http.StatusMethodNotAllowed {
			t.Errorf("POST = %d, want 405", r.status)
		}
	})
}

// Spec: §7.3.6 (Version list), §4.6 (Layer-qualified reads, What a caller
// learns about other layers), §6.3.1 — a layer the caller cannot see, a layer
// that does not exist, a soft-deleted layer, a layer that holds no servable
// row of the ID, and a read scope that excludes the ID receive one
// registry.not_found answer, byte for byte, and so do an ID the caller cannot
// see and an ID that does not exist.
func TestVersionList_OneNotFoundForEveryHiddenCase(t *testing.T) {
	vlEach(t, func(t *testing.T, e *lwEnv) {
		canon := e.do(t, http.MethodGet, vlPath("id", lwID, "layer", "no-such-layer"), "carol", nil, nil)
		if canon.status != http.StatusNotFound || !strings.Contains(string(canon.body), `"registry.not_found"`) {
			t.Fatalf("missing layer = %d %s, want 404 registry.not_found", canon.status, canon.body)
		}
		for _, c := range []struct{ user, path string }{
			{"carol", vlPath("id", lwID, "layer", "team-finance")},
			{"carol", vlPath("id", lwID, "layer", "bob-personal")},
			{"carol", vlPath("id", lwID, "layer", "old-ap")},
			{"carol", vlPath("id", lwID, "layer", "org-tools")},
			{"alice", vlPath("id", lwID, "layer", "old-ap")},
			{"scoped", vlPath("id", lwID)},
			{"scoped", vlPath("id", lwID, "layer", "org-defaults")},
		} {
			if r := e.do(t, http.MethodGet, c.path, c.user, nil, nil); r.comparable() != canon.comparable() {
				t.Errorf("%s as %s answers\n%s\nwant the missing-layer answer\n%s", c.path, c.user, r.comparable(), canon.comparable())
			}
		}
		missing := e.do(t, http.MethodGet, vlPath("id", vlSecret, "layer", "no-such-layer"), "carol", nil, nil)
		for _, path := range []string{vlPath("id", vlSecret), vlPath("id", vlSecret, "layer", "team-finance")} {
			if r := e.do(t, http.MethodGet, path, "carol", nil, nil); r.comparable() != missing.comparable() {
				t.Errorf("%s as carol answers\n%s\nwant\n%s", path, r.comparable(), missing.comparable())
			}
		}
		absent := e.do(t, http.MethodGet, vlPath("id", "finance/ap/no-such"), "carol", nil, nil)
		// The two IDs differ in length, so the bodies differ in their length
		// header as well as in the ID they name.
		absent.header.Del("Content-Length")
		missing.header.Del("Content-Length")
		want := strings.ReplaceAll(missing.comparable(), vlSecret, "finance/ap/no-such")
		if absent.comparable() != want {
			t.Errorf("an ID that does not exist answers\n%s\nwant the hidden-ID answer\n%s", absent.comparable(), want)
		}
		if _, l := e.vlGet(t, vlPath("id", vlOld), "scoped", http.StatusOK); l.VersionCount != 2 {
			t.Errorf("scoped caller's list of the ID its scope reads holds %d versions, want 2", l.VersionCount)
		}
	})
}

// Spec: §7.3.6 (Version list), §8.7, §8.1, §4.7.8, §4.7.6, §13.2.1 — the read
// changes no usage count, records no audit event, a not-found answer
// included, is charged to no quota, neither records nor reuses a session pin,
// and a read-only registry serves it.
func TestVersionList_LoadsNothing(t *testing.T) {
	for _, f := range vlStores() {
		t.Run(f.name, func(t *testing.T) {
			mode := server.NewModeTracker()
			mode.Set(server.ModeReadOnly)
			limits := server.NewQuotaLimiter(server.QuotaLimits{SearchQPS: 1, MaterializeRate: 1})
			e := newVLEnv(t, f.open(t), server.WithMode(mode), server.WithQuotaLimiter(limits))
			usage := e.do(t, http.MethodGet, "/v1/usage", "carol", nil, nil)
			e.takeEvents(t)
			for i := 0; i < 5; i++ {
				e.vlGet(t, vlPath("id", lwID, "session_id", "s-1"), "carol", http.StatusOK)
				e.vlGet(t, vlPath("id", lwID, "layer", "team-finance"), "carol", http.StatusNotFound)
				e.vlGet(t, vlPath("id", "finance/ap/no-such"), "carol", http.StatusNotFound)
			}
			if got := e.takeEvents(t); string(got) != "null" {
				t.Errorf("the version list recorded audit events: %s", got)
			}
			if again := e.do(t, http.MethodGet, "/v1/usage", "carol", nil, nil); string(again.body) != string(usage.body) {
				t.Errorf("usage changed across version lists:\n%s\nwant\n%s", again.body, usage.body)
			}
			// s-1 was named only on the lists. After a newer version is ingested,
			// a load in s-1 serves it, so the lists recorded no pin, and the
			// materialization budget of one admits that load, as the search
			// budget of one admits the search, so the lists drew from neither.
			rlvManifest(t, e.st, vlRow(lwID, "org-defaults", "3.0.0", "agent", vlBase.Add(10*time.Hour), false))
			if r := e.do(t, http.MethodGet, lwLoadPath(lwQuery("session_id", "s-1")), "carol", nil, nil); r.status != http.StatusOK || lwDecode(t, r).Version != "3.0.0" {
				t.Errorf("load in s-1 after the lists = %d %s, want 200 at 3.0.0", r.status, r.body)
			}
			if r := e.do(t, http.MethodGet, "/v1/search_artifacts?query=invoice", "carol", nil, nil); r.status != http.StatusOK {
				t.Errorf("search after the lists = %d %s, want 200", r.status, r.body)
			}
		})
	}
	// A list in a session whose load pinned 1.0.2 names the newer version as
	// latest, so the list reused no pin, while a load in that session still
	// serves the pinned version.
	t.Run("pinned session", func(t *testing.T) {
		vlEach(t, func(t *testing.T, e *lwEnv) {
			if v := lwDecode(t, e.do(t, http.MethodGet, lwLoadPath(lwQuery("session_id", "s-2")), "carol", nil, nil)).Version; v != "1.0.2" {
				t.Fatalf("load in s-2 = %s, want 1.0.2", v)
			}
			rlvManifest(t, e.st, vlRow(lwID, "org-defaults", "3.0.0", "agent", vlBase.Add(10*time.Hour), false))
			if _, l := e.vlGet(t, vlPath("id", lwID, "session_id", "s-2"), "carol", http.StatusOK); l.Latest != "3.0.0" {
				t.Errorf("list in a pinned session names latest %s, want 3.0.0", l.Latest)
			}
			if v := lwDecode(t, e.do(t, http.MethodGet, lwLoadPath(lwQuery("session_id", "s-2")), "carol", nil, nil)).Version; v != "1.0.2" {
				t.Errorf("load in s-2 after the list = %s, want the pinned 1.0.2", v)
			}
		})
	})
}

// Spec: §7.3.6 (Version list), §4.6 — a copy of rows that an earlier release
// stored with no layer is listed without a layer member.
func TestVersionList_EmptyLayerCopyHasNoLayerMember(t *testing.T) {
	vlEach(t, func(t *testing.T, e *lwEnv) {
		rlvManifest(t, e.st, vlRow(vlLegacy, "", "1.0.0", "agent", vlBase, false))
		r, l := e.vlGet(t, vlPath("id", vlLegacy), "public", http.StatusOK)
		if l.Layer != nil || strings.Contains(string(r.body), `"layer"`) || l.Latest != "1.0.0" {
			t.Errorf("empty-layer copy = %s, want no layer member and latest 1.0.0", r.body)
		}
	})
}

// Spec: §7.3.6 (Version list), §7.2 (Deprecation members), §4.7.6, §13.4 — a
// skill row that an earlier release stored with a deprecation flag its
// SKILL.md metadata contradicts is marked deprecated as a load of it is,
// while latest reads the stored flag as resolution does.
func TestVersionList_DeprecatedFollowsTheLoad(t *testing.T) {
	const skill = "---\nname: plain\ndescription: A plain skill.\nmetadata:\n  version: \"1.0.0\"\n  deprecated: \"true\"\n---\n\nSkill prose.\n"
	vlEach(t, func(t *testing.T, e *lwEnv) {
		rlvManifest(t, e.st, store.ManifestRecord{
			TenantID: lwTenant, ArtifactID: "ops/plain", Version: "1.0.0", Type: "skill", Layer: "org-defaults",
			Description: "A plain skill.", IngestedAt: vlBase, SkillRaw: []byte(skill), Body: []byte("Skill prose.\n"),
		})
		load := lwDecode(t, e.do(t, http.MethodGet, lwLoadPath(url.Values{"id": {"ops/plain"}}), "carol", nil, nil))
		_, l := e.vlGet(t, vlPath("id", "ops/plain"), "carol", http.StatusOK)
		entries := vlEntries(t, l)
		if !load.Deprecated || len(entries) != 1 || entries[0].Deprecated == nil || !*entries[0].Deprecated || l.Latest != "1.0.0" {
			t.Errorf("load deprecated=%v; list %s; want deprecated true on both and latest 1.0.0", load.Deprecated, l.Versions)
		}
	})
}

// Spec: §7.3.6 (Version list) — a cursor issued after a version stored with no
// ingest time carries that zero time as its position, and it continues the
// list, so only a cursor that carries no time at all fails to parse.
func TestVersionList_CursorAfterAZeroIngestTime(t *testing.T) {
	vlEach(t, func(t *testing.T, e *lwEnv) {
		rlvManifest(t, e.st, vlRow("tools/untimed", "org-defaults", "1.0.0", "agent", time.Time{}, false))
		rlvManifest(t, e.st, vlRow("tools/untimed", "org-defaults", "1.1.0", "agent", time.Time{}, false))
		_, first := e.vlGet(t, vlPath("id", "tools/untimed", "limit", "1"), "carol", http.StatusOK)
		if first.NextCursor == nil || strings.Join(vlVersions(t, first), ",") != "1.1.0" {
			t.Fatalf("first page = %v, want 1.1.0 and a cursor", vlVersions(t, first))
		}
		_, next := e.vlGet(t, vlPath("id", "tools/untimed", "limit", "1", "cursor", *first.NextCursor), "carol", http.StatusOK)
		if strings.Join(vlVersions(t, next), ",") != "1.0.0" || next.NextCursor != nil {
			t.Errorf("second page = %v, want 1.0.0 and no cursor", vlVersions(t, next))
		}
	})
}
