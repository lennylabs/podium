package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/registry/server"
)

var errProbe = errors.New("dial tcp 127.0.0.1:9000: connect: connection refused")

func failing(context.Context) error { return errProbe }
func passing(context.Context) error { return nil }

// hangs never returns until the test ends and ignores its context, so a
// probe built on it can only fail through the §13.9 deadline.
func hangs(t *testing.T) server.ReadinessCheck {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	return func(context.Context) error {
		<-release
		return nil
	}
}

// Spec: §13.9 (Modes) — an object-store probe failure reports degraded
// with 200, so a load balancer keeps the replica in rotation, and the
// body names object_store in its degraded list.
func TestReadyz_ObjectStoreOutageReportsDegraded(t *testing.T) {
	t.Parallel()
	ts, _ := newHealthFixture(t,
		server.WithStoreReadiness(passing),
		server.WithDegradingReadiness(server.DependencyObjectStore, failing),
	)
	status, body := readReadyz(t, ts.URL)
	if status != http.StatusOK || body.Mode != "degraded" {
		t.Fatalf("/readyz = (%d, %q), want (200, degraded)", status, body.Mode)
	}
	if want := []string{"object_store"}; !reflect.DeepEqual(body.Degraded, want) {
		t.Errorf("degraded = %v, want %v", body.Degraded, want)
	}
}

// Spec: §13.9 (Modes, Body) — a metadata-store failure reports
// not_ready with 503, and the degraded list still names a failed object
// store, because the list is reported in every mode.
func TestReadyz_StoreOutageOutranksDegradedAndKeepsTheList(t *testing.T) {
	t.Parallel()
	ts, _ := newHealthFixture(t,
		server.WithStoreReadiness(failing),
		server.WithDegradingReadiness(server.DependencyObjectStore, failing),
	)
	status, body := readReadyz(t, ts.URL)
	if status != http.StatusServiceUnavailable || body.Mode != "not_ready" {
		t.Fatalf("/readyz = (%d, %q), want (503, not_ready)", status, body.Mode)
	}
	if want := []string{"object_store"}; !reflect.DeepEqual(body.Degraded, want) {
		t.Errorf("degraded = %v, want %v", body.Degraded, want)
	}
}

// Spec: §13.9 (Modes, Body) — read_only outranks degraded, and the body
// still names the failed object store.
func TestReadyz_ReadOnlyOutranksDegradedAndKeepsTheList(t *testing.T) {
	t.Parallel()
	ts, mode := newHealthFixture(t,
		server.WithStoreReadiness(passing),
		server.WithDegradingReadiness(server.DependencyObjectStore, failing),
	)
	mode.Set(server.ModeReadOnly)
	status, body := readReadyz(t, ts.URL)
	if status != http.StatusOK || body.Mode != "read_only" {
		t.Fatalf("/readyz = (%d, %q), want (200, read_only)", status, body.Mode)
	}
	if want := []string{"object_store"}; !reflect.DeepEqual(body.Degraded, want) {
		t.Errorf("degraded = %v, want %v", body.Degraded, want)
	}
}

// Spec: §13.9 (Body) — a body whose probes all succeeded carries no
// degraded member at all.
func TestReadyz_HealthyBodyHasNoDegradedMember(t *testing.T) {
	t.Parallel()
	ts, _ := newHealthFixture(t,
		server.WithStoreReadiness(passing),
		server.WithDegradingReadiness(server.DependencyObjectStore, passing),
	)
	resp, err := http.Get(ts.URL + "/readyz")
	if err != nil {
		t.Fatalf("GET /readyz: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(raw), "degraded") {
		t.Errorf("healthy /readyz body = %s, want no degraded member", raw)
	}
}

// Spec: §13.9 (Body) — the degraded list names every failed dependency
// the registry serves through, in lexical order, and leaves out the ones
// that answered.
func TestReadyz_DegradedListIsSorted(t *testing.T) {
	t.Parallel()
	ts, _ := newHealthFixture(t,
		server.WithDegradingReadiness("zeta", failing),
		server.WithDegradingReadiness("ok", passing),
		server.WithDegradingReadiness("alpha", failing),
	)
	_, body := readReadyz(t, ts.URL)
	if want := []string{"alpha", "zeta"}; !reflect.DeepEqual(body.Degraded, want) {
		t.Errorf("degraded = %v, want %v", body.Degraded, want)
	}
}

// Spec: §13.9 (Probes) — an object store that accepts the request and
// never answers fails its probe at the 2-second deadline, even when the
// check ignores its context, and /readyz answers degraded within the
// deadline plus slack.
func TestReadyz_HungObjectStoreReportsDegradedWithinTheDeadline(t *testing.T) {
	t.Parallel()
	ts, _ := newHealthFixture(t,
		server.WithStoreReadiness(passing),
		server.WithDegradingReadiness(server.DependencyObjectStore, hangs(t)),
	)
	start := time.Now()
	status, body := readReadyz(t, ts.URL)
	elapsed := time.Since(start)
	if status != http.StatusOK || body.Mode != "degraded" {
		t.Fatalf("/readyz = (%d, %q), want (200, degraded)", status, body.Mode)
	}
	if elapsed > 3500*time.Millisecond {
		t.Errorf("/readyz took %v, want within the 2 s deadline plus slack", elapsed)
	}
}

// Spec: §13.9 (Probes) — each probe runs under its own deadline, so a
// metadata store that never answers fails only its own probe: the
// object-store result stays accurate and no degraded member appears.
func TestReadyz_HungStoreLeavesTheObjectStoreResultUnchanged(t *testing.T) {
	t.Parallel()
	ts, _ := newHealthFixture(t,
		server.WithStoreReadiness(hangs(t)),
		server.WithDegradingReadiness(server.DependencyObjectStore, passing),
	)
	start := time.Now()
	status, body := readReadyz(t, ts.URL)
	elapsed := time.Since(start)
	if status != http.StatusServiceUnavailable || body.Mode != "not_ready" {
		t.Fatalf("/readyz = (%d, %q), want (503, not_ready)", status, body.Mode)
	}
	if body.Degraded != nil {
		t.Errorf("degraded = %v, want absent: the object store answered", body.Degraded)
	}
	if elapsed > 3500*time.Millisecond {
		t.Errorf("/readyz took %v, want within the 2 s deadline plus slack", elapsed)
	}
}

// Spec: §13.9 (Probes) — the probes run concurrently, so a store and an
// object store that both hang answer within one deadline rather than two.
// The probes and the lag read share the response; run with -race.
func TestReadyz_ProbesRunConcurrently(t *testing.T) {
	t.Parallel()
	ts, _ := newHealthFixture(t,
		server.WithStoreReadiness(hangs(t)),
		server.WithDegradingReadiness(server.DependencyObjectStore, hangs(t)),
	)
	start := time.Now()
	status, body := readReadyz(t, ts.URL)
	elapsed := time.Since(start)
	if status != http.StatusServiceUnavailable || !reflect.DeepEqual(body.Degraded, []string{"object_store"}) {
		t.Fatalf("/readyz = (%d, %+v), want (503, degraded [object_store])", status, body)
	}
	if elapsed > 3500*time.Millisecond {
		t.Errorf("/readyz took %v; two hung probes ran one after the other", elapsed)
	}
}

// Spec: §13.9 (Probes) — a replication-lag read that hangs reports 0 at
// the deadline, so it cannot hold /readyz past the probe deadline.
func TestReadyz_HungLagReadReportsZero(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	ts, _ := newHealthFixture(t, server.WithLagReporter(func(context.Context) int {
		<-release
		return 7
	}))
	start := time.Now()
	status, body := readReadyz(t, ts.URL)
	if status != http.StatusOK || body.ReplicationLagSecs != 0 {
		t.Fatalf("/readyz = (%d, lag %d), want (200, lag 0)", status, body.ReplicationLagSecs)
	}
	if elapsed := time.Since(start); elapsed > 3500*time.Millisecond {
		t.Errorf("/readyz took %v, want within the 2 s deadline plus slack", elapsed)
	}
}

// Spec: §13.9 — degraded is a /readyz mode only; /healthz keeps its own
// mode and answers 200 while the object store is down.
func TestHealthz_StaysReadyWhileReadyzIsDegraded(t *testing.T) {
	t.Parallel()
	ts, _ := newHealthFixture(t,
		server.WithDegradingReadiness(server.DependencyObjectStore, failing),
	)
	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var body struct {
		Mode string `json:"mode"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode /healthz: %v", err)
	}
	if resp.StatusCode != http.StatusOK || body.Mode != "ready" {
		t.Errorf("/healthz = (%d, %q), want (200, ready)", resp.StatusCode, body.Mode)
	}
}

// Spec: §13.9 — the degraded mode renders as its canonical string.
func TestMode_DegradedString(t *testing.T) {
	t.Parallel()
	if got := server.ModeDegraded.String(); got != "degraded" {
		t.Errorf("ModeDegraded.String() = %q, want degraded", got)
	}
}
