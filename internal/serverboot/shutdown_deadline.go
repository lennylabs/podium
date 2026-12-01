package serverboot

import (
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
	// started and not returned, stopping, and end. Go adds to wg under mu,
	// and wait sets stopping under mu before it waits, so no goroutine is
	// added to wg while wait waits on it with nothing running.
	mu      sync.Mutex
	running map[string]int
	// stopping is set once wait has begun; Go then starts nothing.
	stopping bool
	// end is the absolute end of the writers' shutdown phase, zero until the
	// first call of deadline fixes it.
	end time.Time
}

// Go runs fn in a goroutine counted under name. Once the shutdown's wait has
// begun it starts nothing and logs the work it did not start: the store
// closes after the wait, so work started then would write a closed store.
// The work that can still ask to start then, such as a webhook delivery that
// an event during the shutdown publishes, is cancelled by then anyway.
func (b *backgroundWriters) Go(name string, fn func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopping {
		log.Printf("shutdown: did not start %s: the registry is stopping", name)
		return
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
