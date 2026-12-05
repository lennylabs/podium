package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/version"
)

// The §4.6 example tenant: alice and bob are members of acme-finance, carol is
// a verified member outside that group, dave sends no credential, and erin is
// a tenant admin with no group membership.
const (
	lwID      = "finance/ap/pay-invoice"
	lwUser    = "X-Test-User"
	lwRev1    = "2026-01-01T00:00:00Z"
	lwTenant  = "default"
	lwFinance = "acme-finance"
	// lwRecordHeader is the §7.2 request header that selects the delivery
	// record version.
	lwRecordHeader = "X-Podium-Delivery-Record"
)

var lwCallers = map[string]layer.Identity{
	"alice": {Sub: "alice", Groups: []string{lwFinance}, IsAuthenticated: true},
	"bob":   {Sub: "bob", Groups: []string{lwFinance}, IsAuthenticated: true},
	"carol": {Sub: "carol", IsAuthenticated: true},
	"dave":  {},
	"erin":  {Sub: "erin", IsAuthenticated: true},
}

// lwWorld selects what the store holds besides the admin layers.
type lwWorld struct {
	// personal is the state of alice-personal: "holds" stores it with a copy
	// of lwID, "empty" stores it with another artifact only, "deleted"
	// stores it with a copy and then unregisters it, and "" stores no layer.
	personal string
}

// lwEnv is one registry over a SQLite store, served over HTTP, with the core
// audit events it records.
type lwEnv struct {
	url    string
	st     store.Store
	mu     sync.Mutex
	events []core.AuditEvent
}

func (e *lwEnv) record(_ context.Context, ev core.AuditEvent) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.events = append(e.events, ev)
}

// takeEvents returns the JSON encoding of every event recorded since the last
// call, in order, and clears the record.
func (e *lwEnv) takeEvents(t *testing.T) []byte {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	b, err := json.Marshal(e.events)
	if err != nil {
		t.Fatalf("encode events: %v", err)
	}
	e.events = nil
	return b
}

func lwRow(id, layerID, ver, body string, at time.Time) store.ManifestRecord {
	return store.ManifestRecord{
		TenantID: lwTenant, ArtifactID: id, Version: ver, Type: "agent", Layer: layerID,
		Description: "Pay an invoice.", IngestedAt: at,
		Frontmatter: []byte("---\ntype: agent\nname: pay-invoice\ndescription: Pay an invoice.\n---\n" + body),
		Body:        []byte(body),
	}
}

func newLWEnv(t *testing.T, w lwWorld) *lwEnv {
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
	if err := st.GrantAdmin(ctx, store.AdminGrant{UserID: "erin", OrgID: lwTenant}); err != nil {
		t.Fatalf("GrantAdmin: %v", err)
	}
	base, _ := time.Parse(time.RFC3339, lwRev1)
	rlvLayer(t, st, store.LayerConfig{TenantID: lwTenant, ID: "org-defaults", Order: 1, Organization: true})
	rlvLayer(t, st, store.LayerConfig{TenantID: lwTenant, ID: "team-finance", Order: 2, Groups: []string{lwFinance}})
	rlvLayer(t, st, store.LayerConfig{TenantID: lwTenant, ID: "bob-personal", Order: 1, UserDefined: true, Owner: "bob", Users: []string{"bob"}})
	rlvManifest(t, st, lwRow(lwID, "org-defaults", "1.0.0", "org\n", base))
	rlvManifest(t, st, lwRow(lwID, "team-finance", "1.2.0", "team\n", base.Add(time.Hour)))
	if w.personal != "" {
		rlvLayer(t, st, store.LayerConfig{TenantID: lwTenant, ID: "alice-personal", Order: 2, UserDefined: true, Owner: "alice", Users: []string{"alice"}})
		if w.personal == "empty" {
			rlvManifest(t, st, lwRow("alice/notes", "alice-personal", "0.1.0", "notes\n", base))
		} else {
			rlvManifest(t, st, lwRow(lwID, "alice-personal", "1.3.0", "alice\n", base.Add(2*time.Hour)))
		}
	}
	if w.personal == "deleted" {
		if err := st.DeleteLayerConfig(ctx, lwTenant, "alice-personal"); err != nil {
			t.Fatalf("DeleteLayerConfig: %v", err)
		}
	}
	return serveLW(t, st)
}

// serveLW serves a registry over st over HTTP, resolving each request's
// identity from lwCallers and recording the core audit events.
func serveLW(t *testing.T, st store.Store) *lwEnv {
	t.Helper()
	return serveLWWith(t, st, func(r *core.Registry) *core.Registry { return r })
}

// serveLWWith is serveLW with the registry passed through configure and the
// server built with opts.
func serveLWWith(t *testing.T, st store.Store, configure func(*core.Registry) *core.Registry, opts ...server.Option) *lwEnv {
	t.Helper()
	e := &lwEnv{st: st}
	reg := configure(core.New(st, lwTenant, nil).WithAudit(e.record))
	opts = append(opts, server.WithIdentityResolver(func(r *http.Request) layer.Identity {
		return lwCallers[r.Header.Get(lwUser)]
	}))
	srv := httptest.NewServer(server.New(reg, opts...).Handler())
	t.Cleanup(srv.Close)
	e.url = srv.URL
	return e
}

// lwResponse is the part of an HTTP answer that a caller observes: the
// status, the headers other than the date and the per-request trace ID, and
// the body.
type lwResponse struct {
	status int
	header http.Header
	body   []byte
}

func (r lwResponse) comparable() string {
	h := r.header.Clone()
	h.Del("Date")
	h.Del("X-Podium-Trace-Id")
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k + ": " + strings.Join(h[k], ", ") + "\n")
	}
	return http.StatusText(r.status) + "\n" + b.String() + "\n" + string(r.body)
}

func (e *lwEnv) do(t *testing.T, method, path, user string, header map[string]string, body []byte) lwResponse {
	t.Helper()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, e.url+path, rd)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set(lwUser, user)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return lwResponse{status: resp.StatusCode, header: resp.Header, body: b}
}

func lwLoadPath(q url.Values) string {
	return "/v1/load_artifact?" + q.Encode()
}

func lwQuery(kv ...string) url.Values {
	q := url.Values{"id": {lwID}}
	for i := 0; i+1 < len(kv); i += 2 {
		q.Set(kv[i], kv[i+1])
	}
	return q
}

func lwDecode(t *testing.T, r lwResponse) server.LoadArtifactResponse {
	t.Helper()
	var out server.LoadArtifactResponse
	if err := json.Unmarshal(r.body, &out); err != nil {
		t.Fatalf("decode %s: %v", r.body, err)
	}
	return out
}

// Spec: §4.6 (Layer-qualified reads), §7.2 (Load request), §4.7.2 — a load
// that names a layer resolves the version over that layer's rows alone and
// serves that layer's copy, including an admin copy that the caller's own
// personal copy overrides in a bare load; a pin the named layer cannot meet is
// registry.not_found although another visible layer meets it; a layer the
// caller cannot see answers registry.not_found; the admin diagnostic override
// reaches another user's personal copy; and an empty layer reads as absent.
func TestLayerWire_QualifiedReadServesTheNamedLayer(t *testing.T) {
	t.Parallel()
	e := newLWEnv(t, lwWorld{personal: "holds"})
	cases := []struct {
		user         string
		q            url.Values
		status       int
		ver, layerID string
	}{
		{"alice", lwQuery(), http.StatusOK, "1.3.0", "alice-personal"},
		{"alice", lwQuery("layer", "alice-personal"), http.StatusOK, "1.3.0", "alice-personal"},
		{"alice", lwQuery("layer", "team-finance", "version", "1.2.0"), http.StatusOK, "1.2.0", "team-finance"},
		{"alice", lwQuery("layer", "org-defaults"), http.StatusOK, "1.0.0", "org-defaults"},
		{"alice", lwQuery("layer", "org-defaults", "version", "1.2.0"), http.StatusNotFound, "", ""},
		{"alice", lwQuery("layer", ""), http.StatusOK, "1.3.0", "alice-personal"},
		{"bob", lwQuery("layer", "alice-personal"), http.StatusNotFound, "", ""},
		{"bob", lwQuery("layer", "team-finance"), http.StatusOK, "1.2.0", "team-finance"},
		{"carol", lwQuery("layer", "team-finance"), http.StatusNotFound, "", ""},
		{"carol", lwQuery(), http.StatusOK, "1.0.0", "org-defaults"},
		{"dave", lwQuery("layer", "org-defaults"), http.StatusNotFound, "", ""},
		{"erin", lwQuery("layer", "alice-personal", "as_admin", "true"), http.StatusOK, "1.3.0", "alice-personal"},
		{"erin", lwQuery("layer", "alice-personal"), http.StatusNotFound, "", ""},
	}
	for _, c := range cases {
		r := e.do(t, http.MethodGet, lwLoadPath(c.q), c.user, nil, nil)
		if r.status != c.status {
			t.Errorf("%s %s = %d (%s), want %d", c.user, c.q.Encode(), r.status, r.body, c.status)
			continue
		}
		if c.status != http.StatusOK {
			if !bytes.Contains(r.body, []byte(`"registry.not_found"`)) {
				t.Errorf("%s %s body = %s, want registry.not_found", c.user, c.q.Encode(), r.body)
			}
			continue
		}
		if got := lwDecode(t, r); got.Version != c.ver || got.Layer != c.layerID {
			t.Errorf("%s %s served %s from %q, want %s from %q", c.user, c.q.Encode(), got.Version, got.Layer, c.ver, c.layerID)
		}
	}
}

// lwOracleRequests are the qualified reads whose answers must not depend on
// what a layer the caller cannot see holds.
func lwOracleRequests() []struct {
	method, path string
	header       map[string]string
	body         []byte
} {
	batch, _ := json.Marshal(map[string]any{
		"ids":             []string{lwID},
		"layer_pins":      map[string]string{lwID: "alice-personal"},
		"delivery_record": 3,
	})
	return []struct {
		method, path string
		header       map[string]string
		body         []byte
	}{
		{http.MethodGet, lwLoadPath(lwQuery("layer", "alice-personal")), nil, nil},
		{http.MethodGet, lwLoadPath(lwQuery("layer", "alice-personal", "version", "1.3.0")), nil, nil},
		{http.MethodGet, lwLoadPath(lwQuery("layer", "alice-personal")), map[string]string{lwRecordHeader: "3"}, nil},
		{http.MethodHead, lwLoadPath(lwQuery("layer", "alice-personal")), nil, nil},
		{http.MethodPost, "/v1/artifacts:batchLoad", nil, batch},
	}
}

// lwObserve runs every oracle request as user against a fresh registry over w
// and returns what the caller and the audit stream observe, one string per
// request.
func lwObserve(t *testing.T, w lwWorld, user string) []string {
	t.Helper()
	e := newLWEnv(t, w)
	var out []string
	for _, req := range lwOracleRequests() {
		r := e.do(t, req.method, req.path, user, req.header, req.body)
		out = append(out, r.comparable()+"\n--- audit\n"+string(e.takeEvents(t)))
	}
	return out
}

// Spec: §4.6 (Layer-qualified reads), §7.6.2 — a qualified read that names a
// layer the caller cannot see answers byte for byte as one that names a layer
// that does not exist, on GET, HEAD, and the batch load, with a version pin
// and under either record version, whether the hidden layer holds the ID or
// not, and its audit events are identical too: one visibility.denied event
// and an artifact.loaded event of result size 0 that records the requested
// layer.
func TestLayerWire_HiddenLayerAnswersAsAMissingLayer(t *testing.T) {
	t.Parallel()
	missing := lwObserve(t, lwWorld{}, "bob")
	for _, w := range []lwWorld{{personal: "holds"}, {personal: "empty"}} {
		got := lwObserve(t, w, "bob")
		for i := range missing {
			if got[i] != missing[i] {
				t.Errorf("request %d with alice-personal %q differs from a missing layer:\n%s\n=== missing\n%s", i, w.personal, got[i], missing[i])
			}
		}
	}
	lwAssertNotFoundShape(t, missing)
}

// Spec: §4.6 (Layer-qualified reads) — a qualified load whose named layer is
// visible and holds the ID, but holds no version that meets the pin, answers
// byte for byte as a load that names a layer the caller cannot see or a layer
// that does not exist, for an exact version, a range, and a content hash.
func TestLayerWire_UnmetPinAnswersAsAMissingLayer(t *testing.T) {
	t.Parallel()
	e := newLWEnv(t, lwWorld{personal: "holds"})
	hash := "sha256:" + strings.Repeat("0", 64)
	for _, pin := range []string{"9.9.9", "9.x", hash} {
		var want string
		for i, layerID := range []string{"alice-personal", "no-such-layer", "team-finance"} {
			r := e.do(t, http.MethodGet, lwLoadPath(lwQuery("layer", layerID, "version", pin)), "bob", nil, nil)
			got := r.comparable()
			if i == 0 {
				want = got
				if r.status != http.StatusNotFound || !bytes.Contains(r.body, []byte(`: artifact `+lwID+`"`)) {
					t.Fatalf("pin %s hidden layer = %s, want registry.not_found naming the artifact", pin, got)
				}
				continue
			}
			if got != want {
				t.Errorf("pin %s layer %s:\n%s\n=== hidden layer\n%s", pin, layerID, got, want)
			}
		}
	}
}

// Spec: §4.6 (Layer-qualified reads) — a soft-deleted layer answers as a
// layer that does not exist, for the caller who owned it.
func TestLayerWire_SoftDeletedLayerAnswersAsAMissingLayer(t *testing.T) {
	t.Parallel()
	missing := lwObserve(t, lwWorld{}, "alice")
	deleted := lwObserve(t, lwWorld{personal: "deleted"}, "alice")
	for i := range missing {
		if deleted[i] != missing[i] {
			t.Errorf("request %d on a soft-deleted layer differs from a missing layer:\n%s\n=== missing\n%s", i, deleted[i], missing[i])
		}
	}
	lwAssertNotFoundShape(t, missing)
}

// lwAssertNotFoundShape checks that the observed answers of the oracle
// requests are the not-found answers, so the comparison above is between two
// refusals rather than two equal successes.
func lwAssertNotFoundShape(t *testing.T, observed []string) {
	t.Helper()
	for i, o := range observed {
		answer, audit, _ := strings.Cut(o, "\n--- audit\n")
		switch {
		case i == len(observed)-1:
			if !strings.Contains(answer, `"status": "error"`) || !strings.Contains(answer, `"visibility.denied"`) {
				t.Errorf("batch answer = %s, want an error entry", answer)
			}
		case i == 3:
			if !strings.HasPrefix(answer, "Not Found\n") {
				t.Errorf("HEAD answer = %s, want Not Found", answer)
			}
		default:
			if !strings.HasPrefix(answer, "Not Found\n") || !strings.Contains(answer, `"registry.not_found"`) {
				t.Errorf("request %d answer = %s, want registry.not_found", i, answer)
			}
		}
		if strings.Count(audit, `"Type":"visibility.denied"`) != 1 || !strings.Contains(audit, `"requested_layer":"alice-personal"`) ||
			strings.Contains(audit, `"ResultSize":1`) {
			t.Errorf("request %d audit = %s, want one visibility.denied and a size-0 load naming the requested layer", i, audit)
		}
	}
}

// Spec: §7.2 (Load request) — id is a bare canonical ID, so an id that holds
// `@` is refused with registry.invalid_argument rather than read as a missing
// ID.
//
// Matrix: §6.10 (registry.invalid_argument)
func TestLayerWire_QualifiedReferenceInIDIsRefused(t *testing.T) {
	t.Parallel()
	e := newLWEnv(t, lwWorld{personal: "holds"})
	for _, id := range []string{lwID + "@layer:alice-personal", lwID + "@1.3.0"} {
		r := e.do(t, http.MethodGet, lwLoadPath(url.Values{"id": {id}}), "alice", nil, nil)
		var env server.ErrorResponse
		if err := json.Unmarshal(r.body, &env); err != nil || r.status != http.StatusBadRequest || env.Code != "registry.invalid_argument" {
			t.Errorf("id %q = %d %s, want 400 registry.invalid_argument", id, r.status, r.body)
		}
	}
}

// Spec: §4.6 (Layer-qualified reads, What a caller learns about other
// layers), §4.7.6 — a pin that is none of the pin forms is refused with one
// 400 registry.invalid_argument whatever the store holds: for a qualified
// load of a visible layer that holds the ID, of a hidden layer that holds it,
// and of a layer that does not exist, and for a load that names no layer of
// an ID that exists and of one that does not. No answer records a
// visibility.denied event.
//
// Matrix: §6.10 (registry.invalid_argument)
func TestLayerWire_MalformedPinIsRefusedBeforeResolution(t *testing.T) {
	t.Parallel()
	e := newLWEnv(t, lwWorld{personal: "holds"})
	for _, pin := range []string{"not-a-pin", "1.2", "sha256:abc"} {
		var want string
		for i, q := range []url.Values{
			lwQuery("layer", "team-finance", "version", pin),
			lwQuery("layer", "alice-personal", "version", pin),
			lwQuery("layer", "no-such-layer", "version", pin),
			lwQuery("version", pin),
			{"id": {"finance/ap/no-such-artifact"}, "version": {pin}},
		} {
			r := e.do(t, http.MethodGet, lwLoadPath(q), "bob", nil, nil)
			var env server.ErrorResponse
			if err := json.Unmarshal(r.body, &env); err != nil || r.status != http.StatusBadRequest || env.Code != "registry.invalid_argument" {
				t.Errorf("pin %q request %d = %d %s, want 400 registry.invalid_argument", pin, i, r.status, r.body)
			}
			if audit := e.takeEvents(t); bytes.Contains(audit, []byte(`"visibility.denied"`)) {
				t.Errorf("pin %q request %d recorded visibility.denied: %s", pin, i, audit)
			}
			msg := env.Message
			if i == 0 {
				want = msg
			} else if msg != want {
				t.Errorf("pin %q request %d message %q differs from %q", pin, i, msg, want)
			}
		}
	}
}

// lwServedRecord rebuilds the delivery record of a load body or ok batch
// entry, as a consumer does, in the record version its delivery_record member
// names.
func lwServedRecord(t *testing.T, s version.Served) version.DeliveryRecord {
	t.Helper()
	rec := s.Record
	if raw, ok := s.Members["delivery_record"]; ok {
		if string(raw) != "3" {
			t.Fatalf("delivery_record = %s, want 3 or absent", raw)
		}
		rec.RecordVersion = version.DeliveryRecordV3
		if lr, ok := s.Members["layer"]; ok {
			if err := json.Unmarshal(lr, &rec.Layer); err != nil {
				t.Fatalf("layer member: %v", err)
			}
		}
	}
	return rec
}

// Spec: §7.2 (Delivery record version), §4.7.10 (Record version negotiation)
// — the header names the highest record version the client implements, so a
// load whose X-Podium-Delivery-Record holds 3, 4, or 2147483647 receives a
// version 3 record, which frames the serving layer and carries
// delivery_record 3, also with spaces or tabs around the value; every other
// request, a header that holds 2, 03, +4, 4.0, 2147483648, a value with a
// no-break space, a list, or a parameter included, receives a version 2
// record with no delivery_record member, and both delivery hashes recompute
// from the body.
func TestLayerWire_DeliveryRecordNegotiationOnLoad(t *testing.T) {
	t.Parallel()
	e := newLWEnv(t, lwWorld{personal: "holds"})
	path := lwLoadPath(lwQuery("layer", "alice-personal"))
	for _, c := range []struct {
		header map[string]string
		want   int
	}{
		{map[string]string{lwRecordHeader: "3"}, version.DeliveryRecordV3},
		{map[string]string{lwRecordHeader: "4"}, version.DeliveryRecordV3},
		{map[string]string{lwRecordHeader: "2147483647"}, version.DeliveryRecordV3},
		{nil, version.DeliveryRecordV2},
		{map[string]string{lwRecordHeader: "2"}, version.DeliveryRecordV2},
		{map[string]string{lwRecordHeader: "03"}, version.DeliveryRecordV2},
		{map[string]string{lwRecordHeader: "+4"}, version.DeliveryRecordV2},
		{map[string]string{lwRecordHeader: "4.0"}, version.DeliveryRecordV2},
		{map[string]string{lwRecordHeader: "2147483648"}, version.DeliveryRecordV2},
		{map[string]string{lwRecordHeader: "\t3 "}, version.DeliveryRecordV3},
		{map[string]string{lwRecordHeader: "3\u00a0"}, version.DeliveryRecordV2},
		{map[string]string{lwRecordHeader: "4, 3"}, version.DeliveryRecordV2},
		{map[string]string{lwRecordHeader: "4;alg=x"}, version.DeliveryRecordV2},
	} {
		r := e.do(t, http.MethodGet, path, "alice", c.header, nil)
		served, err := version.ParseLoadResponse(r.body)
		if err != nil || r.status != http.StatusOK {
			t.Fatalf("load %v = %d %s (%v)", c.header, r.status, r.body, err)
		}
		rec := lwServedRecord(t, served)
		// A version 2 record carries no delivery_record member, which the
		// rebuilt record reads as the zero value.
		got := rec.RecordVersion
		if got == 0 {
			got = version.DeliveryRecordV2
		}
		if got != c.want {
			t.Errorf("header %v: record version %d, want %d", c.header, got, c.want)
		}
		if got := version.DeliveryHash(rec); got != served.Hash {
			t.Errorf("header %v: recomputed delivery hash %s, served %s", c.header, got, served.Hash)
		}
		v3 := rec
		v3.RecordVersion, v3.Layer = version.DeliveryRecordV3, "alice-personal"
		if (version.DeliveryHash(v3) == served.Hash) != (c.want == version.DeliveryRecordV3) {
			t.Errorf("header %v: the served hash frames the layer = %v, want %v", c.header, version.DeliveryHash(v3) == served.Hash, c.want == 3)
		}
	}
}

// Spec: §7.2 (Delivery record version), §7.6.2 — a batch whose body names 3,
// 4, or 4.0 as the highest record version its client implements receives
// version 3 entries, each naming its layer, and layer_pins reads the named
// layer's copy; a batch without the member, with 2, 3.5, 2147483648, or a
// string, or with the member under another letter case, such as
// DELIVERY_RECORD, receives version 2 entries that still name the layer.
func TestLayerWire_DeliveryRecordNegotiationOnBatch(t *testing.T) {
	t.Parallel()
	e := newLWEnv(t, lwWorld{personal: "holds"})
	for _, c := range []struct {
		member any
		want   int
		key    string
	}{
		{3, version.DeliveryRecordV3, ""},
		{4, version.DeliveryRecordV3, ""},
		{json.RawMessage("4.0"), version.DeliveryRecordV3, ""},
		{nil, version.DeliveryRecordV2, ""},
		{"3", version.DeliveryRecordV2, ""},
		{"4", version.DeliveryRecordV2, ""},
		{2, version.DeliveryRecordV2, ""},
		{3.5, version.DeliveryRecordV2, ""},
		{2147483648, version.DeliveryRecordV2, ""},
		{3, version.DeliveryRecordV2, "DELIVERY_RECORD"},
		{4, version.DeliveryRecordV2, "Delivery_Record"},
	} {
		req := map[string]any{"ids": []string{lwID, "alice/none"}, "layer_pins": map[string]string{lwID: "alice-personal"}}
		if c.member != nil {
			key := c.key
			if key == "" {
				key = "delivery_record"
			}
			req[key] = c.member
		}
		body, _ := json.Marshal(req)
		r := e.do(t, http.MethodPost, "/v1/artifacts:batchLoad", "alice", nil, body)
		entries, err := version.ParseBatchResponse(r.body)
		if err != nil || r.status != http.StatusOK || len(entries) != 2 || entries[0].Status != "ok" || entries[0].Err != nil {
			t.Fatalf("batch %v = %d %s (%v)", c.member, r.status, r.body, err)
		}
		rec := lwServedRecord(t, entries[0].Served)
		if rec.Version != "1.3.0" || string(entries[0].Served.Members["layer"]) != `"alice-personal"` {
			t.Errorf("batch %v served %s with layer %s, want 1.3.0 from alice-personal", c.member, rec.Version, entries[0].Served.Members["layer"])
		}
		if (rec.RecordVersion == version.DeliveryRecordV3) != (c.want == version.DeliveryRecordV3) {
			t.Errorf("batch %v: record version %d, want %d", c.member, rec.RecordVersion, c.want)
		}
		if got := version.DeliveryHash(rec); got != entries[0].Served.Hash {
			t.Errorf("batch %v: recomputed delivery hash %s, served %s", c.member, got, entries[0].Served.Hash)
		}
		if _, ok := entries[1].Served.Members["delivery_record"]; ok {
			t.Errorf("batch %v: an error entry carries delivery_record", c.member)
		}
	}
}

// Spec: §7.2 (Response caching) — the entity tag covers the record version
// the request asks for, so a record cached as version 2 and revalidated by a
// request for version 3 is answered in full, and so is the reverse, while a
// revalidation in the cached version is answered 304.
func TestLayerWire_RevalidationAcrossRecordVersions(t *testing.T) {
	t.Parallel()
	e := newLWEnv(t, lwWorld{personal: "holds"})
	path := lwLoadPath(lwQuery("layer", "alice-personal"))
	v3 := map[string]string{lwRecordHeader: "3"}
	tag2 := e.do(t, http.MethodGet, path, "alice", nil, nil).header.Get("ETag")
	tag3 := e.do(t, http.MethodGet, path, "alice", v3, nil).header.Get("ETag")
	if tag2 == "" || tag2 == tag3 {
		t.Fatalf("version 2 tag %s, version 3 tag %s, want two different tags", tag2, tag3)
	}
	for _, c := range []struct {
		name   string
		header map[string]string
		want   int
	}{
		{"version 3 request, version 2 tag", map[string]string{lwRecordHeader: "3", "If-None-Match": tag2}, http.StatusOK},
		{"version 2 request, version 3 tag", map[string]string{"If-None-Match": tag3}, http.StatusOK},
		{"version 3 request, version 3 tag", map[string]string{lwRecordHeader: "3", "If-None-Match": tag3}, http.StatusNotModified},
		{"version 2 request, version 2 tag", map[string]string{"If-None-Match": tag2}, http.StatusNotModified},
	} {
		r := e.do(t, http.MethodGet, path, "alice", c.header, nil)
		if r.status != c.want {
			t.Errorf("%s = %d, want %d", c.name, r.status, c.want)
		}
		if c.want == http.StatusOK && lwDecode(t, r).Version != "1.3.0" {
			t.Errorf("%s served %s", c.name, r.body)
		}
	}
}

// Spec: §7.2 (Response caching), §4.6 (Same-ID copies) — two copies of one ID
// that carry one content hash and one ingest time never share an entity tag:
// each layer's copy has its own, a caller served one copy who revalidates the
// other's tag is answered in full, and the tag a caller is served is the one
// the spec formula gives for its copy. A bare load whose copy overrides
// another layer carries overrides, so its tag differs from the tag of a load
// that names the same copy's layer.
func TestLayerWire_EntityTagSeparatesCopiesWithOneContentHash(t *testing.T) {
	t.Parallel()
	e := newLWEnv(t, lwWorld{})
	at, _ := time.Parse(time.RFC3339, lwRev1)
	at = at.Add(5 * time.Hour)
	const fork = "finance/ap/fork"
	rlvManifest(t, e.st, lwRow(fork, "org-defaults", "2.0.0", "same bytes\n", at))
	rlvManifest(t, e.st, lwRow(fork, "team-finance", "2.0.1", "same bytes\n", at))

	org := e.do(t, http.MethodGet, "/v1/load_artifact?id="+fork+"&layer=org-defaults", "alice", nil, nil)
	team := e.do(t, http.MethodGet, "/v1/load_artifact?id="+fork+"&layer=team-finance", "alice", nil, nil)
	orgBody, teamBody := lwDecode(t, org), lwDecode(t, team)
	if orgBody.ContentHash == "" || orgBody.ContentHash != teamBody.ContentHash || orgBody.ArtifactRevision != teamBody.ArtifactRevision {
		t.Fatalf("fixture copies: %s at %s and %s at %s, want one content hash and one ingest time",
			orgBody.ContentHash, orgBody.ArtifactRevision, teamBody.ContentHash, teamBody.ArtifactRevision)
	}
	orgTag, teamTag := org.header.Get("ETag"), team.header.Get("ETag")
	if orgTag == teamTag {
		t.Fatalf("both copies carry the entity tag %s", orgTag)
	}
	if want := testharness.EntityTag(orgBody.ContentHash, "org-defaults", orgBody.ArtifactRevision, version.DeliveryRecordV2); orgTag != want {
		t.Errorf("org-defaults tag = %s, want %s", orgTag, want)
	}

	// carol sees org-defaults alone, so a bare load serves her that copy, and
	// alice, who sees both, is served the team-finance copy, which overrides
	// org-defaults. carol's client revalidating with alice's tag is answered
	// in full.
	bare := "/v1/load_artifact?id=" + fork
	aliceBare := e.do(t, http.MethodGet, bare, "alice", nil, nil)
	aliceTag := aliceBare.header.Get("ETag")
	if b := lwDecode(t, aliceBare); b.Layer != "team-finance" || strings.Join(b.Overrides, ",") != "org-defaults" || aliceTag == teamTag {
		t.Errorf("alice's bare load = %s from %s overriding %v with tag %s, want team-finance overriding org-defaults with a tag other than %s",
			b.Version, b.Layer, b.Overrides, aliceTag, teamTag)
	}
	if r := e.do(t, http.MethodGet, bare, "alice", map[string]string{"If-None-Match": aliceTag}, nil); r.status != http.StatusNotModified {
		t.Errorf("alice revalidating her own copy = %d, want 304", r.status)
	}
	if r := e.do(t, http.MethodGet, bare, "alice", map[string]string{"If-None-Match": teamTag}, nil); r.status != http.StatusOK {
		t.Errorf("alice revalidating the qualified tag on a bare load = %d, want 200", r.status)
	}
	r := e.do(t, http.MethodGet, bare, "carol", map[string]string{"If-None-Match": teamTag}, nil)
	if r.status != http.StatusOK || lwDecode(t, r).Layer != "org-defaults" || r.header.Get("ETag") != orgTag {
		t.Errorf("carol revalidating the team-finance tag = %d %s tag %s, want 200 from org-defaults with tag %s", r.status, r.body, r.header.Get("ETag"), orgTag)
	}
}

// Spec: §7.2 (Load request) — a HEAD answers what the GET of the same request
// answers: the same entity tag, for the record version it asks for, and the
// served content hash, version, serving layer, and ingest time in the
// X-Podium headers, for a bare and a qualified read alike; a HEAD that names
// a hidden layer is refused as its GET is.
func TestLayerWire_HeadMatchesGet(t *testing.T) {
	t.Parallel()
	e := newLWEnv(t, lwWorld{personal: "holds"})
	for _, c := range []struct {
		q      url.Values
		header map[string]string
	}{
		{lwQuery(), nil},
		{lwQuery("layer", "alice-personal"), nil},
		{lwQuery("layer", "alice-personal"), map[string]string{lwRecordHeader: "3"}},
		{lwQuery("layer", "team-finance", "version", "1.2.0"), map[string]string{lwRecordHeader: "3"}},
	} {
		get := e.do(t, http.MethodGet, lwLoadPath(c.q), "alice", c.header, nil)
		head := e.do(t, http.MethodHead, lwLoadPath(c.q), "alice", c.header, nil)
		body := lwDecode(t, get)
		want := map[string]string{
			"ETag":                       get.header.Get("ETag"),
			"X-Podium-Content-Hash":      body.ContentHash,
			"X-Podium-Version":           body.Version,
			"X-Podium-Layer":             body.Layer,
			"X-Podium-Artifact-Revision": body.ArtifactRevision,
		}
		if head.status != http.StatusOK || len(head.body) != 0 {
			t.Errorf("HEAD %s = %d with %d body bytes", c.q.Encode(), head.status, len(head.body))
		}
		for k, v := range want {
			if v == "" || head.header.Get(k) != v {
				t.Errorf("HEAD %s %v: %s = %q, want %q", c.q.Encode(), c.header, k, head.header.Get(k), v)
			}
		}
	}
	if r := e.do(t, http.MethodHead, lwLoadPath(lwQuery("layer", "alice-personal")), "bob", nil, nil); r.status != http.StatusNotFound {
		t.Errorf("bob HEAD of a hidden layer = %d, want 404", r.status)
	}
}

// Spec: §4.7.6, §7.6.2 (Session consistency) — a lookup in a session that
// names a layer is served that layer's copy and leaves the session's recorded
// resolution unchanged, on the single load and in a batch.
func TestLayerWire_QualifiedLoadLeavesTheSessionPin(t *testing.T) {
	t.Parallel()
	e := newLWEnv(t, lwWorld{personal: "holds"})
	const sid = "6f1f4f52-8a43-4a57-9d7e-1f3c4b5a6d7e"
	bare := lwLoadPath(lwQuery("session_id", sid))
	if got := lwDecode(t, e.do(t, http.MethodGet, bare, "bob", nil, nil)); got.Version != "1.2.0" || got.Layer != "team-finance" {
		t.Fatalf("first session load served %s from %s", got.Version, got.Layer)
	}
	// A newer ingest in team-finance would move an unpinned load.
	at, _ := time.Parse(time.RFC3339, lwRev1)
	rlvManifest(t, e.st, lwRow(lwID, "team-finance", "1.4.0", "newer\n", at.Add(10*time.Hour)))
	qualified := lwDecode(t, e.do(t, http.MethodGet, lwLoadPath(lwQuery("session_id", sid, "layer", "team-finance")), "bob", nil, nil))
	if qualified.Version != "1.4.0" || qualified.Layer != "team-finance" {
		t.Errorf("qualified session load served %s from %s, want 1.4.0 from team-finance", qualified.Version, qualified.Layer)
	}
	batch, _ := json.Marshal(map[string]any{"ids": []string{lwID}, "session_id": sid, "layer_pins": map[string]string{lwID: "org-defaults"}})
	var entries []struct{ Version, Layer string }
	if err := json.Unmarshal(e.do(t, http.MethodPost, "/v1/artifacts:batchLoad", "bob", nil, batch).body, &entries); err != nil ||
		len(entries) != 1 || entries[0].Version != "1.0.0" || entries[0].Layer != "org-defaults" {
		t.Errorf("qualified batch entry = %+v (%v), want 1.0.0 from org-defaults", entries, err)
	}
	if got := lwDecode(t, e.do(t, http.MethodGet, bare, "bob", nil, nil)); got.Version != "1.2.0" || got.Layer != "team-finance" {
		t.Errorf("session load after the qualified loads served %s from %s, want the pinned 1.2.0 from team-finance", got.Version, got.Layer)
	}
}

// lwDescriptor is the part of a search result or notable entry the tests
// read.
type lwDescriptor struct {
	ID    string `json:"id"`
	Layer string `json:"layer"`
}

// Spec: §5, §4.6 (Same-ID copies) — each search_artifacts result and each
// load_domain notable entry carries layer, the caller's serving layer of the
// artifact: alice's own personal layer serves her the ID.
func TestLayerWire_SearchAndDomainNameTheLayer(t *testing.T) {
	t.Parallel()
	e := newLWEnv(t, lwWorld{personal: "holds"})
	var search struct {
		Results []lwDescriptor `json:"results"`
	}
	if err := json.Unmarshal(e.do(t, http.MethodGet, "/v1/search_artifacts?query=", "carol", nil, nil).body, &search); err != nil {
		t.Fatalf("decode search: %v", err)
	}
	if len(search.Results) != 1 || search.Results[0].ID != lwID || search.Results[0].Layer != "org-defaults" {
		t.Errorf("carol's search results = %+v, want %s from org-defaults", search.Results, lwID)
	}
	var domain struct {
		Notable []lwDescriptor `json:"notable"`
	}
	if err := json.Unmarshal(e.do(t, http.MethodGet, "/v1/load_domain?path=finance/ap", "alice", nil, nil).body, &domain); err != nil {
		t.Fatalf("decode domain: %v", err)
	}
	found := false
	for _, n := range domain.Notable {
		if n.ID == lwID {
			found = true
			if n.Layer != "alice-personal" {
				t.Errorf("notable entry %+v, want the layer alice-personal", n)
			}
		}
	}
	if !found {
		t.Errorf("load_domain notable = %+v, want %s", domain.Notable, lwID)
	}
}
