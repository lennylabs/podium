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

// defaultShutdownTimeout is the §13.12 PODIUM_SHUTDOWN_TIMEOUT default.
const defaultShutdownTimeout = 15 * time.Second

// minShutdownTimeout is the shortest PODIUM_SHUTDOWN_TIMEOUT the registry
// accepts.
const minShutdownTimeout = time.Second

// shutdownConfig is the §13.12 shutdown deadline from PODIUM_SHUTDOWN_TIMEOUT.
// err holds a value that does not parse or is out of range; validate refuses
// the start with it.
type shutdownConfig struct {
	timeout time.Duration
	err     error
}

// shutdownConfigFromEnv reads PODIUM_SHUTDOWN_TIMEOUT through getenv. An
// unset or blank value takes the default.
//
// Spec: §13.12
func shutdownConfigFromEnv(getenv func(string) string) shutdownConfig {
	raw := strings.TrimSpace(getenv("PODIUM_SHUTDOWN_TIMEOUT"))
	if raw == "" {
		return shutdownConfig{timeout: defaultShutdownTimeout}
	}
	d, err := duration.Parse(raw)
	if err != nil || d < minShutdownTimeout {
		return shutdownConfig{err: fmt.Errorf("config.invalid: PODIUM_SHUTDOWN_TIMEOUT must be a duration of at least 1s, got %q", raw)}
	}
	return shutdownConfig{timeout: d}
}

// deadline is the shutdown deadline, the default for a zero configuration
// such as a Config a test builds directly.
func (c shutdownConfig) deadline() time.Duration {
	if c.timeout <= 0 {
		return defaultShutdownTimeout
	}
	return c.timeout
}

// backgroundWriters counts the goroutines that write the store and the vector
// backend in the background, by name, so a shutdown waits for them within its
// deadline before it closes either and names the ones still running when it
// stops waiting. The zero value is ready to use.
type backgroundWriters struct {
	wg sync.WaitGroup
	// mu guards running, the number of goroutines of each name that have
	// started and not returned.
	mu      sync.Mutex
	running map[string]int
}

// Go runs fn in a goroutine counted under name.
func (b *backgroundWriters) Go(name string, fn func()) {
	b.mu.Lock()
	if b.running == nil {
		b.running = map[string]int{}
	}
	b.running[name]++
	b.mu.Unlock()
	b.wg.Go(func() {
		defer b.done(name)
		fn()
	})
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

// wait waits for every counted goroutine for at most timeout, and reports
// whether all of them returned. When it stops waiting it logs the ones still
// running, so a backend call that ignores its context holds a shutdown for
// the deadline at most.
//
// Spec: §13.12 (PODIUM_SHUTDOWN_TIMEOUT)
func (b *backgroundWriters) wait(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		b.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		log.Printf("shutdown: stopped waiting after %s for background store writers still running: %s",
			timeout, strings.Join(b.still(), ", "))
		return false
	}
}
