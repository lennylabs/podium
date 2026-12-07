package serverboot

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §8.1 / §4.7.5 — auditEmitterFor adapts the file-backed
// sink to the core.AuditEmitter shape; the resulting emitter
// writes the event type, caller, target, and context to the
// sink, completing the §4.7.5 promise that the registry as a
// service emits audit events for read calls.
func TestAuditEmitterFor_AppendsToSink(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.log")
	sink, err := audit.NewFileSink(path)
	if err != nil {
		t.Fatalf("NewFileSink: %v", err)
	}
	emit := auditEmitterFor(sink, audit.NewPIIScrubber(), nil)
	emit(context.Background(), core.AuditEvent{
		Type:    "domain.loaded",
		Caller:  "alice",
		Target:  "team/finance",
		Context: map[string]string{"depth": "1"},
	})

	body, err := readBytes(path)
	if err != nil {
		t.Fatalf("readBytes: %v", err)
	}
	got := string(body)
	for _, want := range []string{"domain.loaded", "alice", "team/finance", "\"depth\":\"1\""} {
		if !strings.Contains(got, want) {
			t.Errorf("audit log missing %q in:\n%s", want, got)
		}
	}
}

// Spec: §8.3, §8.4 — the emitter samples before the stream chains, so a
// sampled-out event takes no place in the chain: the record after it links
// to the record before it, and a receiver checking prev_hash sees no gap.
func TestAuditEmitter_SampledEventNeverReachesStream(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "audit.log")
	stream, err := audit.Open(context.Background(), path, audit.OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(stream.Shutdown)
	sampler := audit.NewSampler(map[audit.EventType]float64{audit.EventDomainLoaded: 0})
	emit := auditEmitterFor(audit.AsSink(stream), audit.NewPIIScrubber(), sampler)
	for _, typ := range []string{"artifact.published", "domain.loaded", "artifact.loaded"} {
		emit(context.Background(), core.AuditEvent{Type: typ, Caller: "alice", Target: "skill/x"})
	}

	body, err := readBytes(path)
	if err != nil {
		t.Fatalf("readBytes: %v", err)
	}
	type record struct {
		Type     string `json:"type"`
		Hash     string `json:"hash"`
		PrevHash string `json:"prev_hash"`
	}
	var recs []record
	for _, line := range bytes.Split(bytes.TrimSpace(body), []byte("\n")) {
		var r record
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		recs = append(recs, r)
	}
	if len(recs) != 2 || recs[0].Type != "artifact.published" || recs[1].Type != "artifact.loaded" {
		t.Fatalf("file records = %+v, want artifact.published then artifact.loaded", recs)
	}
	if recs[1].PrevHash != recs[0].Hash {
		t.Errorf("second prev_hash = %q, want the first record's hash %q", recs[1].PrevHash, recs[0].Hash)
	}
	if err := stream.Verify(context.Background()); err != nil {
		t.Errorf("Verify: %v", err)
	}
}

// wrapAuditVolume records each event under the tenant tenantOf resolves from
// the emitting call's context, so one tenant's events never spend another
// tenant's budget.
//
// Spec: §4.7.8
func TestWrapAuditVolume_RecordsPerTenant(t *testing.T) {
	t.Parallel()
	meter := newTestMeter()
	reg := core.New(store.NewMemory(), "bound", nil)
	emit := wrapAuditVolume(meter, reg.TenantFor, func(context.Context, core.AuditEvent) {})

	emit(core.ContextWithTenant(t.Context(), "tenant-a"), core.AuditEvent{Type: "artifacts.searched"})
	if meterAllows(t, meter, "tenant-a", 1) {
		t.Error("Allow(tenant-a, 1) = true after one event under tenant-a, want false")
	}
	if !meterAllows(t, meter, "tenant-b", 1) {
		t.Error("Allow(tenant-b, 1) = false, want true: tenant-a's event must not count against tenant-b")
	}
}

// With the production resolver, core.Registry.TenantFor, an event under a
// routed context counts against the routed tenant and an event under a bare
// context counts against the registry's bound tenant.
//
// Spec: §4.7.8
func TestWrapAuditVolume_ProductionResolver(t *testing.T) {
	t.Parallel()
	const bound = "bound-tenant"
	meter := newTestMeter()
	reg := core.New(store.NewMemory(), bound, nil)
	emit := wrapAuditVolume(meter, reg.TenantFor, nil)

	emit(core.ContextWithTenant(t.Context(), "tenant-a"), core.AuditEvent{Type: "artifacts.searched"})
	emit(t.Context(), core.AuditEvent{Type: "artifacts.searched"})
	for _, tenant := range []string{"tenant-a", bound} {
		if !meterAllows(t, meter, tenant, 2) || meterAllows(t, meter, tenant, 1) {
			t.Errorf("%s: want a count of exactly 1", tenant)
		}
	}
}

// The wrapper records every event with no limit configured and no base
// emitter, which is how Run() installs it unconditionally (D9).
//
// Spec: §4.7.8
func TestWrapAuditVolume_NilBaseRecordsWithoutLimit(t *testing.T) {
	t.Parallel()
	meter := newTestMeter()
	reg := core.New(store.NewMemory(), "bound", nil)
	emit := wrapAuditVolume(meter, reg.TenantFor, nil)
	ctx := core.ContextWithTenant(t.Context(), "tenant-a")
	emit(ctx, core.AuditEvent{Type: "artifacts.searched"})
	emit(ctx, core.AuditEvent{Type: "artifacts.searched"})
	if meterAllows(t, meter, "tenant-a", 2) {
		t.Error("Allow(tenant-a, 2) = true after two events, want false")
	}
}

// searchLabelAndMeter boots a server over a core bound to podium:unrouted,
// wires the production audit chain (wrapAuditVolume over auditEmitterFor),
// issues one meta-tool read as id, and returns the recorded event's tenant
// label together with the meter.
func searchLabelAndMeter(t *testing.T, id layer.Identity, opts ...server.Option) (string, *server.AuditVolumeMeter) {
	t.Helper()
	const unrouted = "podium:unrouted"
	sink := audit.NewMemory()
	meter := newTestMeter()
	reg := core.New(store.NewMemory(), unrouted, nil)
	reg.WithAudit(wrapAuditVolume(meter, reg.TenantFor, auditEmitterFor(sink, nil, nil)))
	opts = append([]server.Option{
		server.WithIdentityResolver(func(*http.Request) layer.Identity { return id }),
	}, opts...)
	ts := httptest.NewServer(server.New(reg, opts...).Handler())
	defer ts.Close()
	resp, err := http.Get(ts.URL + "/v1/search_artifacts?query=x")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	var label string
	found := false
	for _, ev := range sink.Events() {
		if ev.Type == audit.EventType("artifacts.searched") {
			label, found = ev.Tenant, true
		}
	}
	if !found {
		t.Fatalf("search (status %d) recorded no artifacts.searched event", resp.StatusCode)
	}
	return label, meter
}

// countedOnce reports whether meter holds exactly one event under tenant.
func countedOnce(t *testing.T, meter *server.AuditVolumeMeter, tenant string) bool {
	t.Helper()
	return meterAllows(t, meter, tenant, 2) && !meterAllows(t, meter, tenant, 1)
}

// auditEmitterFor labels a routed request's event with the routed tenant,
// which is also the audit-volume meter key. An unrouted multi-tenant request,
// anonymous or from an organization with no tenant, records no tenant and
// counts against no tenant's audit volume: the meter does not count it under
// the podium:unrouted binding, which no layer belongs to and which the shared
// counts in the metadata store must never hold.
//
// Spec: §8.1, §6.3.1, §4.7.8
func TestAuditEmitterFor_TenantLabelAndMeterKey(t *testing.T) {
	t.Parallel()
	router := func(_ context.Context, org string) (store.Tenant, bool) {
		if org == "acme.com" {
			return store.Tenant{ID: "acme"}, true
		}
		return store.Tenant{}, false
	}
	alice := func(org string) layer.Identity {
		return layer.Identity{Sub: "alice", OrgID: org, IsAuthenticated: true}
	}
	for _, tc := range []struct {
		name      string
		id        layer.Identity
		opts      []server.Option
		wantLabel string
		wantMeter string
	}{
		{"routed", alice("acme.com"), []server.Option{server.WithTenantRouter(router, false)}, "acme", "acme"},
		{"unrouted under a router", alice("globex.com"), []server.Option{server.WithTenantRouter(router, false)}, "", ""},
		{"anonymous under a router", layer.Identity{}, []server.Option{server.WithTenantRouter(router, false)}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			label, meter := searchLabelAndMeter(t, tc.id, tc.opts...)
			if label != tc.wantLabel {
				t.Errorf("record tenant = %q, want %q", label, tc.wantLabel)
			}
			if tc.wantMeter == "" {
				if !meterAllows(t, meter, multiTenantUnrouted, 1) {
					t.Errorf("meter counted an unrouted event under %q", multiTenantUnrouted)
				}
				return
			}
			if !countedOnce(t, meter, tc.wantMeter) {
				t.Errorf("meter did not count the event under %q", tc.wantMeter)
			}
		})
	}
}

// With no per-request audit metadata on the context, the emitter records no
// tenant even when the context carries a routed tenant.
//
// Spec: §8.1
func TestAuditEmitterFor_NoMetaRecordsNoTenant(t *testing.T) {
	t.Parallel()
	sink := audit.NewMemory()
	emit := auditEmitterFor(sink, nil, nil)
	emit(core.ContextWithTenant(t.Context(), "acme"), core.AuditEvent{Type: "artifacts.searched"})
	events := sink.Events()
	if len(events) != 1 || events[0].Tenant != "" {
		t.Errorf("events = %+v, want one event with no tenant", events)
	}
}

// searchEventsWithClient boots a server whose read events flow through
// auditEmitterFor into a memory sink under sampler, issues one search as id
// with header as its X-Podium-Client value (none when empty), and returns the
// recorded events.
func searchEventsWithClient(t *testing.T, id layer.Identity, header string, sampler *audit.Sampler, opts ...server.Option) []audit.Event {
	t.Helper()
	sink := audit.NewMemory()
	reg := core.New(store.NewMemory(), "default", nil).WithAudit(auditEmitterFor(sink, audit.NewPIIScrubber(), sampler))
	opts = append([]server.Option{
		server.WithIdentityResolver(func(*http.Request) layer.Identity { return id }),
	}, opts...)
	ts := httptest.NewServer(server.New(reg, opts...).Handler())
	defer ts.Close()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, ts.URL+"/v1/search_artifacts?query=variance", nil)
	if err != nil {
		t.Fatal(err)
	}
	if header != "" {
		req.Header.Set(audit.ClientHeader, header)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET search_artifacts: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("search status = %d, want 200", resp.StatusCode)
	}
	return sink.Events()
}

// searchedEvent returns the single artifacts.searched event in events.
func searchedEvent(t *testing.T, events []audit.Event) audit.Event {
	t.Helper()
	var found []audit.Event
	for _, ev := range events {
		if ev.Type == audit.EventType("artifacts.searched") {
			found = append(found, ev)
		}
	}
	if len(found) != 1 {
		t.Fatalf("artifacts.searched events = %d, want 1 (events %+v)", len(found), events)
	}
	return found[0]
}

// A read event records the normalized X-Podium-Client value as caller.client
// for an authenticated and a public caller, and records none when the header
// is absent, oversized, or unparsable. The ignored header never fails the
// read.
//
// Spec: §8.1, §7.2.2
func TestAuditEmitterFor_ReadEventRecordsCallerClient(t *testing.T) {
	t.Parallel()
	alice := layer.Identity{Sub: "alice", Email: "alice@acme.com", IsAuthenticated: true}
	sent := audit.CallerClient{Name: "mcp", Host: "claude-code", Harness: "cursor"}
	for _, tc := range []struct {
		name   string
		id     layer.Identity
		opts   []server.Option
		header string
		want   *audit.CallerClient
	}{
		{"authenticated with header", alice, nil, sent.Header(), &sent},
		{"public with header", layer.Identity{}, []server.Option{server.WithPublicMode()}, sent.Header(), &sent},
		{"custom name kept, kind ignored", alice, nil, "kind=robot&name=x", &audit.CallerClient{Name: "x"}},
		{"absent header", alice, nil, "", nil},
		{"oversized header", alice, nil, "name=" + strings.Repeat("a", 2048), nil},
		{"unparsable header", alice, nil, "%zz", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ev := searchedEvent(t, searchEventsWithClient(t, tc.id, tc.header, nil, tc.opts...))
			if !reflect.DeepEqual(ev.CallerClient, tc.want) {
				t.Errorf("caller.client = %+v, want %+v", ev.CallerClient, tc.want)
			}
		})
	}
}

// The §8.4 sampler decides on the event type alone: a header-bearing read of a
// type sampled at rate 0 is dropped, and a read of an unsampled type is kept
// with its caller.client.
//
// Spec: §8.4, §8.1
func TestAuditEmitterFor_SamplingIgnoresCallerClient(t *testing.T) {
	t.Parallel()
	alice := layer.Identity{Sub: "alice", IsAuthenticated: true}
	header := audit.CallerClient{Name: "sdk"}.Header()

	dropAll := audit.NewSampler(map[audit.EventType]float64{"artifacts.searched": 0})
	for _, ev := range searchEventsWithClient(t, alice, header, dropAll) {
		if ev.Type == audit.EventType("artifacts.searched") {
			t.Errorf("sampled-out artifacts.searched was written: %+v", ev)
		}
	}

	other := audit.NewSampler(map[audit.EventType]float64{"domain.loaded": 0})
	ev := searchedEvent(t, searchEventsWithClient(t, alice, header, other))
	if ev.CallerClient == nil || ev.CallerClient.Name != "sdk" {
		t.Errorf("caller.client = %+v, want name=sdk", ev.CallerClient)
	}
}
