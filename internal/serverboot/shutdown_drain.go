package serverboot

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lennylabs/podium/internal/duration"
)

// shutdownDrainDelayEnv names the §13.12 drain delay variable.
const shutdownDrainDelayEnv = "PODIUM_SHUTDOWN_DRAIN_DELAY"

// defaultShutdownDrainDelay is the §13.12 PODIUM_SHUTDOWN_DRAIN_DELAY default
// of a registry outside standalone mode.
const defaultShutdownDrainDelay = 5 * time.Second

// drainDelayConfig is the §13.12 drain delay from PODIUM_SHUTDOWN_DRAIN_DELAY.
// err holds a value that does not parse or is negative; validate refuses the
// start with it, and `podium config show --server` reports it.
type drainDelayConfig struct {
	delay time.Duration
	// raw is the value as set and source where it came from, for config
	// show.
	raw, source string
	err         error
}

// resolveDrainDelay reads PODIUM_SHUTDOWN_DRAIN_DELAY. An unset or blank value
// takes the default, which is 0s on a standalone registry: a standalone
// registry serves no load balancer, so an interrupt stops it at once.
//
// A standalone registry is one on the §13.10 embedded SQLite store, which is
// how the per-mode vector and embedding defaults tell the two topologies
// apart. A SQLite file serves one process, so no load balancer spreads
// requests across replicas of such a registry.
//
// Spec: §13.12 (PODIUM_SHUTDOWN_DRAIN_DELAY), §13.10
func resolveDrainDelay(raw string, standalone bool) drainDelayConfig {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		d := defaultShutdownDrainDelay
		if standalone {
			d = 0
		}
		return drainDelayConfig{delay: d, source: "default"}
	}
	d, err := duration.Parse(raw)
	if err != nil || d < 0 {
		return drainDelayConfig{raw: raw, source: shutdownDrainDelayEnv,
			err: fmt.Errorf("config.invalid: %s must be a duration of 0s or more, got %q", shutdownDrainDelayEnv, raw)}
	}
	return drainDelayConfig{delay: d, raw: raw, source: shutdownDrainDelayEnv}
}

// display is the value `podium config show` prints: the delay, or the value
// as set marked invalid when validate would refuse the start with it.
func (c drainDelayConfig) display() string {
	if c.err != nil {
		return c.raw + " (invalid)"
	}
	return c.delay.String()
}

// drainer holds a serving registry in rotation-leaving state between its
// first stop signal and the start of its shutdown. It derives the lifecycle
// context every part of the registry stops with: before the registry serves,
// a signal cancels that context at once; once serving, a signal starts the
// drain delay and cancels the context when the delay ends, so the shutdown
// that PODIUM_SHUTDOWN_TIMEOUT governs, and the cancellation of the background
// writers, begin only then.
//
// Spec: §13.12 (PODIUM_SHUTDOWN_DRAIN_DELAY)
type drainer struct {
	delay time.Duration
	// mu orders arm against the signal: a signal observed before arm runs
	// cancels at once, and one observed after it drains.
	mu    sync.Mutex
	armed bool
	// active is set for the length of the delay; /readyz and the
	// Connection: close wrapper read it on every request.
	active atomic.Bool
}

// lifecycle returns the context the registry runs under and its cancel
// function, which the caller defers. sig is cancelled on the first stop
// signal; stop restores the default signal handler, so a second signal during
// the delay ends the process by its default action.
func (d *drainer) lifecycle(sig context.Context, stop func()) (context.Context, context.CancelFunc) {
	life, cancel := context.WithCancel(context.WithoutCancel(sig))
	go d.watch(sig, life, cancel, stop)
	return life, cancel
}

// watch waits for the signal, runs the delay when the registry serves, and
// cancels life. It returns when life ends, so it outlives no run.
func (d *drainer) watch(sig, life context.Context, cancel context.CancelFunc, stop func()) {
	select {
	case <-sig.Done():
	case <-life.Done():
		return
	}
	d.mu.Lock()
	drain := d.armed && d.delay > 0
	d.active.Store(drain)
	d.mu.Unlock()
	if !drain {
		cancel()
		return
	}
	stop()
	log.Printf("podium-server draining for %s before it stops accepting connections (%s)", d.delay, shutdownDrainDelayEnv)
	t := time.NewTimer(d.delay)
	defer t.Stop()
	select {
	case <-t.C:
	case <-life.Done():
	}
	cancel()
}

// arm marks the registry as serving and runs announce, the listening log
// line, under the same lock, so a signal that arrives before that line begins
// the shutdown at once and one that arrives after it drains.
func (d *drainer) arm(announce func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.armed = true
	announce()
}

// draining reports whether the drain delay is running. A nil drainer never
// drains.
func (d *drainer) draining() bool {
	return d != nil && d.active.Load()
}

// closeWhileDraining marks every response written during the drain delay
// with Connection: close, so a client opens a new connection for its next
// request and the load balancer routes it to another replica. Idle keep-alive
// connections are left open until the shutdown begins: closing them at the
// signal would move the race with a client that reuses one to the signal
// rather than narrow it.
//
// Spec: §13.12 (PODIUM_SHUTDOWN_DRAIN_DELAY)
func closeWhileDraining(draining func() bool, next http.Handler) http.Handler {
	if draining == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if draining() {
			w.Header().Set("Connection", "close")
		}
		next.ServeHTTP(w, r)
	})
}

// tracingFlushTimeout bounds the trace exporter's flush at the stop, so an
// exporter endpoint that does not answer cannot hold the process past the
// longest graceful stop that §13.12 states.
const tracingFlushTimeout = 5 * time.Second

// flushTracing runs the tracing shutdown under timeout.
//
// Spec: §13.12 (Shutdown), §13.8
func flushTracing(shutdown func(context.Context) error, timeout time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := shutdown(ctx); err != nil {
		log.Printf("tracing: flush at shutdown: %v", err)
	}
}
