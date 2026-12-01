package serverboot

import (
	"strings"
	"testing"
	"time"
)

// Spec: §13.12 — PODIUM_SHUTDOWN_TIMEOUT is a duration of at least 1s,
// 15s when unset, and a value that does not parse or is shorter refuses the
// start with config.invalid naming the variable.
func TestShutdownConfigFromEnv(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == "PODIUM_SHUTDOWN_TIMEOUT" {
				return v
			}
			return ""
		}
	}
	if c := shutdownConfigFromEnv(env("")); c.err != nil || c.deadline() != 15*time.Second {
		t.Errorf("unset = %+v, want 15s", c)
	}
	if c := shutdownConfigFromEnv(env(" 2m ")); c.err != nil || c.deadline() != 2*time.Minute {
		t.Errorf("2m = %+v, want 2m", c)
	}
	for _, bad := range []string{"500ms", "soon", "-5s"} {
		c := shutdownConfigFromEnv(env(bad))
		if c.err == nil || !strings.Contains(c.err.Error(), "config.invalid: PODIUM_SHUTDOWN_TIMEOUT") {
			t.Errorf("%q: err = %v, want config.invalid naming the variable", bad, c.err)
		}
		if err := (&Config{shutdown: c}).validate(); err == nil || !strings.Contains(err.Error(), "PODIUM_SHUTDOWN_TIMEOUT") {
			t.Errorf("%q: validate = %v, want the PODIUM_SHUTDOWN_TIMEOUT refusal", bad, err)
		}
	}
	if (shutdownConfig{}).deadline() != defaultShutdownTimeout {
		t.Error("a zero configuration does not take the default deadline")
	}
}

// Spec: §13.12 (PODIUM_SHUTDOWN_TIMEOUT) — the shutdown waits for the
// background store writers for at most the deadline, so a backend call that
// ignores its context cannot hold it, and it logs the writers still running
// when it stops waiting; writers that return in time end the wait at once.
func TestBackgroundWriters_WaitIsBoundedAndNamesTheRunning(t *testing.T) {
	logs := captureLog(t)
	var w backgroundWriters
	release := make(chan struct{})
	w.Go("store retention sweep", func() { <-release })
	w.Go("vector layer repair retry", func() { <-release })
	w.Go("vector layer repair retry", func() { <-release })
	w.Go("vector layer repair", func() {})

	start := time.Now()
	if w.wait(50 * time.Millisecond) {
		t.Fatal("wait reported every writer returned while three were blocked")
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("wait took %s, want about the 50ms deadline", took)
	}
	want := "shutdown: stopped waiting after 50ms for background store writers still running: store retention sweep, vector layer repair retry (2)"
	if !strings.Contains(logs.String(), want) {
		t.Errorf("log does not name the running writers:\n%s\nwant %q", logs.String(), want)
	}
	close(release)
	if !w.wait(10 * time.Second) {
		t.Error("wait timed out after every writer returned")
	}
	if got := w.still(); len(got) != 0 {
		t.Errorf("still running after the writers returned: %v", got)
	}
}
