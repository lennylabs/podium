package serverboot

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §13.12 (Change events) — the poll interval defaults to 1s and takes a
// duration of at least 100ms, the retention defaults to 24h and takes at least
// 1m, and a value that does not parse or is below its minimum is refused with
// config.invalid naming the variable. config show lists both with their
// sources and marks a refused value invalid.
func TestChangeEventConfigFromEnv(t *testing.T) {
	t.Parallel()
	env := func(kv map[string]string) func(string) string { return func(k string) string { return kv[k] } }
	def := changeEventConfigFromEnv(env(nil))
	if def.pollInterval != time.Second || def.retention != 24*time.Hour || def.err != nil {
		t.Errorf("defaults = %+v", def)
	}
	set := changeEventConfigFromEnv(env(map[string]string{"PODIUM_CHANGE_EVENT_POLL_INTERVAL": " 100ms ", "PODIUM_CHANGE_EVENT_RETENTION": "1m"}))
	if set.pollInterval != 100*time.Millisecond || set.retention != time.Minute || set.err != nil {
		t.Errorf("minimums = %+v", set)
	}
	for name, kv := range map[string]map[string]string{
		"PODIUM_CHANGE_EVENT_POLL_INTERVAL": {"PODIUM_CHANGE_EVENT_POLL_INTERVAL": "99ms"},
		"PODIUM_CHANGE_EVENT_RETENTION":     {"PODIUM_CHANGE_EVENT_RETENTION": "59s"},
	} {
		c := changeEventConfigFromEnv(env(kv))
		if c.err == nil || !strings.HasPrefix(c.err.Error(), "config.invalid: "+name) {
			t.Errorf("%v: err = %v, want config.invalid naming %s", kv, c.err, name)
		}
	}
	bad := changeEventConfigFromEnv(env(map[string]string{"PODIUM_CHANGE_EVENT_POLL_INTERVAL": "soon", "PODIUM_CHANGE_EVENT_RETENTION": "2h"}))
	var rows []string
	for _, s := range (&Config{changeEvents: bad}).Settings() {
		if strings.HasPrefix(s.Name, "change_events.") {
			rows = append(rows, s.Name+"="+s.Value+" <"+s.Source+">")
		}
	}
	if got, want := strings.Join(rows, "\n"), "change_events.poll_interval=soon (invalid) <PODIUM_CHANGE_EVENT_POLL_INTERVAL>\nchange_events.retention=2h0m0s <PODIUM_CHANGE_EVENT_RETENTION>"; got != want {
		t.Errorf("settings:\n%s\nwant:\n%s", got, want)
	}
	var zero []string
	for _, s := range (&Config{}).Settings() {
		if strings.HasPrefix(s.Name, "change_events.") {
			zero = append(zero, s.Name+"="+s.Value+" <"+s.Source+">")
		}
	}
	if got, want := strings.Join(zero, "\n"), "change_events.poll_interval=1s <default>\nchange_events.retention=24h0m0s <default>"; got != want {
		t.Errorf("zero settings:\n%s\nwant:\n%s", got, want)
	}
	if errs := (&Config{changeEvents: bad}).SettingErrors(); len(errs) != 1 || !strings.Contains(errs[0].Error(), "PODIUM_CHANGE_EVENT_POLL_INTERVAL") {
		t.Errorf("setting errors = %v", errs)
	}
}

// sweepCounter counts retention sweeps, records the retention each passes to
// the store, and can fail them.
type sweepCounter struct {
	store.Store
	sweeps    atomic.Int64
	retention atomic.Int64
	fail      atomic.Bool
}

func (s *sweepCounter) DeleteExpiredChangeEvents(ctx context.Context, retention time.Duration) (int, error) {
	s.sweeps.Add(1)
	s.retention.Store(int64(retention))
	if s.fail.Load() {
		return 0, errors.New("sweep refused")
	}
	return s.Store.DeleteExpiredChangeEvents(ctx, retention)
}

// Spec: §7.6 (Retention), §13.12 (Shutdown) — the sweep runs at startup and
// then on its interval with the configured retention, which the store applies
// against its own clock, runs as a background writer the shutdown waits for,
// and a failed sweep leaves the next one to run.
func TestStartChangeEventRetention(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st := &sweepCounter{Store: store.NewMemory()}
	if _, err := st.RecordChangeEvent(ctx, store.ChangeEvent{ID: store.NewChangeEventID(), TenantID: "t", Type: "x"}); err != nil {
		t.Fatal(err)
	}
	writers := &backgroundWriters{}
	startChangeEventRetention(ctx, changeEventConfig{sweepEvery: 10 * time.Millisecond}, st, writers)
	left, _ := st.ListChangeEvents(ctx, "", 0, 0)
	if st.sweeps.Load() != 1 || time.Duration(st.retention.Load()) != 24*time.Hour || len(left) != 1 {
		t.Fatalf("startup sweep: %d sweeps, retention %s, %d events left; want one sweep with the 24h default that keeps the fresh event",
			st.sweeps.Load(), time.Duration(st.retention.Load()), len(left))
	}
	st.fail.Store(true)
	before := st.sweeps.Load()
	waitFor(t, func() bool { return st.sweeps.Load() >= before+2 })
	cancel()
	if !writers.wait() {
		t.Fatalf("the sweep still ran at the shutdown deadline: %v", writers.still())
	}
}

// hangingFeedStore blocks every read of the change-event log, ignoring the
// context, until release closes: a feed read held by an unresponsive store.
type hangingFeedStore struct {
	store.Store
	entered chan struct{}
	once    sync.Once
	release chan struct{}
}

func (h *hangingFeedStore) ListChangeEvents(ctx context.Context, tenant string, after int64, limit int) ([]store.ChangeEvent, error) {
	h.once.Do(func() { close(h.entered) })
	<-h.release
	return h.Store.ListChangeEvents(ctx, tenant, after, limit)
}

// Spec: §7.6 (Stop), §13.12 (Shutdown) — the stop action returns at once
// although the change-event feed is blocked in a read that ignores its
// cancellation, and the shutdown's wait for background writers names the
// feed and ends at its deadline rather than waiting on the read.
func TestEndEventStreamsOnStop_BoundedByTheDeadline(t *testing.T) {
	t.Parallel()
	h := &hangingFeedStore{Store: store.NewMemory(), entered: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(func() { close(h.release) })
	srv := server.New(core.New(h, "t", nil))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/v1/events", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	select {
	case <-h.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("the feed never read the log")
	}
	writers := &backgroundWriters{timeout: 300 * time.Millisecond}
	start := time.Now()
	endEventStreamsOnStop(srv, writers)()
	if took := time.Since(start); took > 100*time.Millisecond {
		t.Fatalf("the stop action took %v with the feed blocked, want it to return at once", took)
	}
	if writers.wait() {
		t.Fatal("the writers' wait reported the blocked feed finished")
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("the wait took %v, want it to end at its 300ms deadline", took)
	}
	if still := strings.Join(writers.still(), ","); !strings.Contains(still, "change-event feed") {
		t.Fatalf("still running = %q, want the change-event feed named", still)
	}
}
