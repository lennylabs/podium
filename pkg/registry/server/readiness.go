package server

import (
	"context"
	"net/http"
	"sort"
	"sync"
	"time"
)

// readyProbeTimeout is the §13.9 deadline of each /readyz probe. Every
// probe, and the replication-lag read, runs under its own context with
// this deadline, so /readyz answers within it whatever a dependency does.
// Spec: §13.9 (Probes) fixes the value at 2 seconds; a load balancer's
// check timeout must exceed it, which is why the Helm chart's readiness
// probe defaults to 3 seconds.
const readyProbeTimeout = 2 * time.Second

// DependencyObjectStore names the object store in the /readyz degraded
// list. Spec: §13.9 (Body).
const DependencyObjectStore = "object_store"

// ReadinessCheck probes one dependency for §13.9 readiness. It returns
// nil when the dependency is reachable and a non-nil error describing
// the outage otherwise. A check that has not returned by its deadline
// counts as failed even when it ignores ctx.
type ReadinessCheck func(ctx context.Context) error

// namedReadinessCheck is a §13.9 probe of a dependency the registry
// serves through, with the name the degraded list reports for it.
type namedReadinessCheck struct {
	name  string
	check ReadinessCheck
}

// WithStoreReadiness installs the §13.9 metadata-store probe. Its
// failure makes /readyz report not_ready with 503, because every catalog
// request reads the metadata store.
func WithStoreReadiness(check ReadinessCheck) Option {
	return func(s *Server) { s.storeReadiness = check }
}

// WithDegradingReadiness installs a §13.9 probe of a dependency the
// registry serves through, such as the object store. Its failure makes
// /readyz report degraded with 200, so a load balancer keeps the replica
// in rotation, and adds name to the body's degraded list.
func WithDegradingReadiness(name string, check ReadinessCheck) Option {
	return func(s *Server) {
		s.degradingReadiness = append(s.degradingReadiness, namedReadinessCheck{name: name, check: check})
	}
}

// ReadyResponse describes /readyz output (§13.9). Degraded names each
// failed dependency the registry serves through, in every mode, and is
// absent when none failed.
type ReadyResponse struct {
	Mode               string   `json:"mode"`
	ReplicationLagSecs int      `json:"replication_lag_seconds"`
	Degraded           []string `json:"degraded,omitempty"`
}

// handleReady answers /readyz per §13.9. not_ready answers 503 so a load
// balancer takes the replica out of rotation; ready, read_only, and
// degraded answer 200 so it stays in rotation.
func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	resp := s.readyState(r.Context())
	status := http.StatusOK
	if resp.Mode == ModeNotReady.String() {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, resp)
}

// readyState runs the §13.9 probes and the lag read concurrently and
// selects the mode. Spec: §13.9 (Modes): not_ready when the metadata
// store fails, then read_only when the §13.2.1 tracker has flipped, then
// degraded when a dependency the registry serves through fails, then
// ready. Public mode is a /healthz signal and never a readiness mode.
func (s *Server) readyState(ctx context.Context) ReadyResponse {
	var (
		wg          sync.WaitGroup
		storeFailed bool
		lag         int
	)
	failed := make([]bool, len(s.degradingReadiness))
	if s.storeReadiness != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			storeFailed = probeFails(ctx, s.storeReadiness)
		}()
	}
	for i, p := range s.degradingReadiness {
		if p.check == nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			failed[i] = probeFails(ctx, p.check)
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		lag = s.boundedReplicationLag(ctx)
	}()
	wg.Wait()

	resp := ReadyResponse{ReplicationLagSecs: lag}
	for i, p := range s.degradingReadiness {
		if failed[i] {
			resp.Degraded = append(resp.Degraded, p.name)
		}
	}
	sort.Strings(resp.Degraded)
	switch {
	case storeFailed:
		resp.Mode = ModeNotReady.String()
	case s.mode != nil && s.mode.Get() == ModeReadOnly:
		resp.Mode = ModeReadOnly.String()
	case len(resp.Degraded) > 0:
		resp.Mode = ModeDegraded.String()
	default:
		resp.Mode = ModeReady.String()
	}
	return resp
}

// probeFails runs one §13.9 probe under its own readyProbeTimeout
// deadline and reports whether it failed. A probe that has not answered
// when the deadline passes has failed, so a dependency that stops
// answering fails only its own probe. The goroutine running a check that
// ignores ctx exits when the check returns; the buffered channel keeps it
// from blocking after probeFails has given up on it.
func probeFails(parent context.Context, check ReadinessCheck) bool {
	ctx, cancel := context.WithTimeout(parent, readyProbeTimeout)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- check(ctx) }()
	select {
	case err := <-done:
		return err != nil
	case <-ctx.Done():
		return true
	}
}

// boundedReplicationLag reads the §13.2.1 replication lag under the same
// deadline as the probes, reporting 0 when the read does not finish in
// time, so a hung replica query cannot delay /readyz past the deadline.
func (s *Server) boundedReplicationLag(parent context.Context) int {
	ctx, cancel := context.WithTimeout(parent, readyProbeTimeout)
	defer cancel()
	done := make(chan int, 1)
	go func() { done <- s.replicationLagSeconds(ctx) }()
	select {
	case n := <-done:
		return n
	case <-ctx.Done():
		return 0
	}
}
