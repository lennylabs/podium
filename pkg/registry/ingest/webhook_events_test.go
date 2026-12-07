package ingest

import (
	"context"
	"sort"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/lennylabs/podium/pkg/layer/source"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
)

// eventLog builds §7.3.2 event records from the published payloads and
// records which events reached the change-event stream, so a test compares
// what the store committed with what was published.
type eventLog struct {
	mu        sync.Mutex
	published []string
}

func (l *eventLog) build(_ context.Context, scope core.EventScope, eventType string, data map[string]any) (store.EventRecord, bool) {
	if scope.TenantID == "" {
		return store.EventRecord{}, false
	}
	return store.EventRecord{TenantID: scope.TenantID, Type: eventType, DedupKey: describe(eventType, data), Body: []byte("{}"), RecordedAt: time.Now()}, true
}

func (l *eventLog) publish(_ context.Context, _ core.EventScope, eventType string, data map[string]any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.published = append(l.published, describe(eventType, data))
}

func describe(eventType string, data map[string]any) string {
	for _, k := range []string{"id", "domain", "new_ref", "reference"} {
		if v, ok := data[k].(string); ok {
			return eventType + ":" + v
		}
	}
	return eventType
}

// storedEvents expands nothing; it reads the event records the store holds
// by their debounce key, which the test builder sets to the description.
func storedEvents(t *testing.T, mem *store.Memory) []string {
	t.Helper()
	ctx := context.Background()
	refs, err := mem.ListWebhookEvents(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := mem.CreateWebhookReceiver(ctx, store.WebhookReceiver{TenantID: "t", ID: "probe", URL: "https://hooks.acme.com/p", Secret: "s", Debounce: time.Hour}); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range refs {
		ids = append(ids, r.ID)
	}
	if _, err := mem.ExpandWebhookEvents(ctx, "t", ids); err != nil {
		t.Fatal(err)
	}
	recs, err := mem.WebhookWindowRecords(ctx, "t", "probe")
	if err != nil {
		t.Fatal(err)
	}
	if err := mem.DeleteWebhookReceiver(ctx, "t", "probe"); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range recs {
		out = append(out, r.DedupKey)
	}
	sort.Strings(out)
	return out
}

func newEventLayer(t *testing.T, cfg store.LayerConfig) *store.Memory {
	t.Helper()
	mem := store.NewMemory()
	if err := mem.CreateTenant(context.Background(), store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := mem.PutLayerConfig(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	return mem
}

// Spec: §7.3.2 (Event records) — an ingest cycle commits the record of each
// artifact.published with its manifest, of each domain.published with its
// DOMAIN.md, and of layer.ingested and a detected layer.history_rewritten
// with its ingested reference; a re-ingest that stores nothing new records
// only its layer.ingested. The change-event stream receives the same events
// after the commits.
func TestSourceIngest_EventRecordsCommitWithTheirChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := store.LayerConfig{TenantID: "t", ID: "L", SourceType: "fake", LastIngestedRef: "old", ForcePushPolicy: "tolerant"}
	mem := newEventLayer(t, cfg)
	files := fstest.MapFS{
		"finance/DOMAIN.md":     &fstest.MapFile{Data: []byte("---\ndescription: finance\n---\n")},
		"finance/x/ARTIFACT.md": orderManifest("runbook for the ledger close"),
	}
	log := &eventLog{}
	opts := SourceIngestOptions{WebhookEvent: log.build, PublishEvent: log.publish}
	provider := &orderProvider{files: files, ref: "r1", taken: make(chan struct{})}
	if _, err := SourceIngestWithOptions(ctx, mem, &rewritten{provider}, cfg, opts); err != nil {
		t.Fatal(err)
	}
	first := strings.Join(storedEvents(t, mem), ",")
	if want := "artifact.published:finance/x,domain.published:finance,layer.history_rewritten:r1,layer.ingested:r1"; first != want {
		t.Errorf("records of the first cycle = %s, want %s", first, want)
	}
	sort.Strings(log.published)
	if got := strings.Join(log.published, ","); got != first {
		t.Errorf("published %s, recorded %s", got, first)
	}
	lc, _ := mem.GetLayerConfig(ctx, "t", "L")
	again := &orderProvider{files: files, ref: "r2", taken: make(chan struct{})}
	if _, err := SourceIngestWithOptions(ctx, mem, again, lc, opts); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(storedEvents(t, mem), ","); got != "layer.ingested:r2" {
		t.Errorf("records of an unchanged re-ingest = %s, want layer.ingested:r2 alone", got)
	}
}

// rewritten reports every snapshot of p as a rewritten history.
type rewritten struct{ *orderProvider }

func (r *rewritten) Snapshot(ctx context.Context, cfg source.LayerConfig) (*source.Snapshot, error) {
	s, err := r.orderProvider.Snapshot(ctx, cfg)
	if s != nil {
		s.HistoryRewritten = true
	}
	return s, err
}

// Spec: §7.3.2 (Event records) — a cycle that a later claim supersedes
// before it records its reference records and publishes neither
// layer.ingested nor the layer.history_rewritten it detected.
func TestSourceIngest_SupersededCycleRecordsNoLayerEvents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := store.LayerConfig{TenantID: "t", ID: "L", SourceType: "fake", LastIngestedRef: "old", ForcePushPolicy: "tolerant"}
	mem := newEventLayer(t, cfg)
	log := &eventLog{}
	opts := SourceIngestOptions{WebhookEvent: log.build, PublishEvent: log.publish}
	st := &claimTaker{Memory: mem, at: "record"}
	provider := &rewritten{&orderProvider{files: fstest.MapFS{"a/ARTIFACT.md": orderManifest("runbook for the ingest worker")}, ref: "r1", taken: make(chan struct{})}}
	res, err := SourceIngestWithOptions(ctx, st, provider, cfg, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Superseded {
		t.Fatalf("result %+v, want superseded", res)
	}
	for _, got := range [][]string{storedEvents(t, mem), log.published} {
		for _, e := range got {
			if strings.HasPrefix(e, "layer.") {
				t.Errorf("a superseded cycle recorded or published %s", e)
			}
		}
	}
}
