package serverboot

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lennylabs/podium/internal/duration"
)

// shutdownTimeoutEnv names the §13.12 shutdown deadline variable.
const shutdownTimeoutEnv = "PODIUM_SHUTDOWN_TIMEOUT"

// defaultShutdownTimeout is the §13.12 PODIUM_SHUTDOWN_TIMEOUT default.
const defaultShutdownTimeout = 15 * time.Second

// minShutdownTimeout is the shortest PODIUM_SHUTDOWN_TIMEOUT the registry
// accepts.
const minShutdownTimeout = time.Second

// shutdownConfig is the §13.12 shutdown deadline from PODIUM_SHUTDOWN_TIMEOUT.
// err holds a value that does not parse or is out of range; validate refuses
// the start with it, and `podium config show --server` reports it.
type shutdownConfig struct {
	timeout time.Duration
	// raw is the value as set and source where it came from, for config
	// show.
	raw, source string
	err         error
}

// shutdownConfigFromEnv reads PODIUM_SHUTDOWN_TIMEOUT through getenv. An
// unset or blank value takes the default.
//
// Spec: §13.12
func shutdownConfigFromEnv(getenv func(string) string) shutdownConfig {
	raw := strings.TrimSpace(getenv(shutdownTimeoutEnv))
	if raw == "" {
		return shutdownConfig{timeout: defaultShutdownTimeout, source: "default"}
	}
	d, err := duration.Parse(raw)
	if err != nil || d < minShutdownTimeout {
		return shutdownConfig{raw: raw, source: shutdownTimeoutEnv,
			err: fmt.Errorf("config.invalid: %s must be a duration of at least 1s, got %q", shutdownTimeoutEnv, raw)}
	}
	return shutdownConfig{timeout: d, raw: raw, source: shutdownTimeoutEnv}
}

// deadline is the shutdown deadline, the default for a zero or invalid
// configuration such as a Config a test builds directly.
func (c shutdownConfig) deadline() time.Duration {
	if c.timeout <= 0 {
		return defaultShutdownTimeout
	}
	return c.timeout
}

// display is the value `podium config show` prints: the deadline, or the
// value as set marked invalid when validate would refuse the start with it.
func (c shutdownConfig) display() string {
	if c.err != nil {
		return c.raw + " (invalid)"
	}
	return c.deadline().String()
}

// backgroundWriters counts the goroutines that write the store, the vector
// backend, or the webhook receiver store in the background, by name, so a
// shutdown waits for them within its deadline before it closes them and names
// the ones still running when it stops waiting. The zero value is ready to
// use and waits for the default deadline.
type backgroundWriters struct {
	wg sync.WaitGroup
	// timeout is the length of the writers' shutdown phase; zero selects the
	// default.
	timeout time.Duration
	// mu guards running, the number of goroutines of each name that have
	// started and not returned, stopping, stopped, phase, endPhase, and end.
	// Go adds to wg under mu, and once wait has begun it adds only while a
	// counted goroutine is running, so wg's counter is above zero whenever
	// Go adds to it during the wait.
	mu      sync.Mutex
	running map[string]int
	// stopping is set once wait has begun, and stopped once it has
	// returned; Go then starts nothing.
	stopping, stopped bool
	// phase is the context deliveryContext returns, and endPhase ends it
	// when wait returns.
	phase    context.Context
	endPhase context.CancelFunc
	// end is the absolute end of the writers' shutdown phase, zero until the
	// first call of deadline fixes it.
	end time.Time
}

// bootWritersHook, when set, receives the background writers of each run as
// soon as run creates them. It is a test seam: the boot tests read which
// writers a running registry counts. Production leaves it nil.
var bootWritersHook func(*backgroundWriters)

// Go runs fn in a goroutine counted under name and reports whether it started
// it. During the shutdown's wait it starts fn only while another counted
// goroutine runs, such as a background writer that publishes an event whose
// webhook delivery it starts, because the wait has not returned then; once
// nothing runs, or once the wait has returned and the stores are about to
// close, it starts nothing. A caller whose work was not started logs it.
func (b *backgroundWriters) Go(name string, fn func()) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped || (b.stopping && len(b.running) == 0) {
		return false
	}
	if b.running == nil {
		b.running = map[string]int{}
	}
	b.running[name]++
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		defer b.done(name)
		fn()
	}()
	return true
}

// deliveryContext returns a context that ends when the writers' shutdown
// phase does: at the deadline, or when wait returns because every counted
// goroutine returned. Unlike writersCtx, it does not end at the shutdown
// signal, so work that §13.12 lets run until the deadline, the webhook
// deliveries, keeps running while the registry drains its requests and
// waits.
//
// Spec: §13.12 (PODIUM_SHUTDOWN_TIMEOUT), §7.3.2
func (b *backgroundWriters) deliveryContext() context.Context {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.phase == nil {
		b.phase, b.endPhase = context.WithCancel(context.Background())
	}
	return b.phase
}

// finish ends the shutdown phase: Go starts nothing more, and the context
// deliveryContext returns ends, which cancels a delivery still running. It
// creates that context when deliveryContext has not, so a first call of
// deliveryContext after finish returns a context that has already ended.
func (b *backgroundWriters) finish() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stopped = true
	if b.phase == nil {
		b.phase, b.endPhase = context.WithCancel(context.Background())
	}
	b.endPhase()
}

// done records that one goroutine of name returned.
func (b *backgroundWriters) done(name string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.running[name]--; b.running[name] <= 0 {
		delete(b.running, name)
	}
}

// still lists the names of the goroutines that have not returned.
func (b *backgroundWriters) still() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, 0, len(b.running))
	for name, n := range b.running {
		if n > 1 {
			name = fmt.Sprintf("%s (%d)", name, n)
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// deadline returns the absolute end of the writers' shutdown phase. The first
// call fixes it one timeout after that call, whether the caller is run's wait
// or a writer that saw the shutdown's cancellation first, and every later
// call returns the same time. A writer that runs detached work after the
// cancellation bounds it by this time, so the work ends no later than the
// wait does and the store does not close under a writer still within its
// time.
func (b *backgroundWriters) deadline() time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.end.IsZero() {
		timeout := b.timeout
		if timeout <= 0 {
			timeout = defaultShutdownTimeout
		}
		b.end = time.Now().Add(timeout)
	}
	return b.end
}

// wait waits for every counted goroutine until the writers' deadline, and
// reports whether all of them returned. When it stops waiting with some
// still running it logs them, so a backend call that ignores its context
// holds a shutdown until the deadline at most. Such a writer's later calls
// fail with the closed connection's error on the database/sql stores and
// backends (SQLite, Postgres, sqlite-vec, pgvector); a managed backend has
// nothing to close, so its call runs to its own deadline or the process exit.
//
// Spec: §13.12 (PODIUM_SHUTDOWN_TIMEOUT)
func (b *backgroundWriters) wait() bool {
	b.mu.Lock()
	b.stopping = true
	b.mu.Unlock()
	defer b.finish()
	end := b.deadline()
	done := make(chan struct{})
	go func() {
		b.wg.Wait()
		close(done)
	}()
	timer := time.NewTimer(time.Until(end))
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		// A writer that returned right at the deadline has left the
		// running set before the wait group counts it done, so nothing
		// is still running and there is nothing to report.
		running := b.still()
		if len(running) == 0 {
			return true
		}
		log.Printf("shutdown: stopped waiting at the %s deadline for background store writers still running: %s",
			shutdownTimeoutEnv, strings.Join(running, ", "))
		return false
	}
}
