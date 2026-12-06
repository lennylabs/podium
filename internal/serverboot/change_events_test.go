package serverboot

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/clock"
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

// sweepCounter counts retention sweeps and can fail them.
type sweepCounter struct {
	store.Store
	sweeps atomic.Int64
	fail   atomic.Bool
}

func (s *sweepCounter) DeleteChangeEventsBefore(ctx context.Context, cutoff time.Time) (int, error) {
	s.sweeps.Add(1)
	if s.fail.Load() {
		return 0, errors.New("sweep refused")
	}
	return s.Store.DeleteChangeEventsBefore(ctx, cutoff)
}

// Spec: §7.6 (Retention), §13.12 (Shutdown) — the sweep runs at startup and
// then on its interval, deletes the events recorded more than the retention
// ago, runs as a background writer the shutdown waits for, and a failed sweep
// leaves the next one to run.
func TestStartChangeEventRetention(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st := &sweepCounter{Store: store.NewMemory()}
	now := clock.NewFrozen(time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC))
	for _, at := range []time.Time{now.Now().Add(-25 * time.Hour), now.Now().Add(-time.Hour)} {
		if _, err := st.RecordChangeEvent(ctx, store.ChangeEvent{ID: store.NewChangeEventID(), TenantID: "t", Type: "x", RecordedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	writers := &backgroundWriters{}
	startChangeEventRetention(ctx, changeEventConfig{sweepEvery: 10 * time.Millisecond}, st, now, writers)
	left, _ := st.ListChangeEvents(ctx, "", 0, 0)
	if len(left) != 1 || !left[0].RecordedAt.Equal(now.Now().Add(-time.Hour)) {
		t.Fatalf("events after the startup sweep = %+v, want the one recorded an hour ago", left)
	}
	st.fail.Store(true)
	before := st.sweeps.Load()
	waitFor(t, func() bool { return st.sweeps.Load() >= before+2 })
	cancel()
	if !writers.wait() {
		t.Fatalf("the sweep still ran at the shutdown deadline: %v", writers.still())
	}
}
