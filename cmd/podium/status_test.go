package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Spec: §13.2.2 — `podium status` surfaces the registry's mode
// (public / read_only / ready) so operators can detect a public-
// mode deployment without inspecting startup config.
func TestStatus_SurfacesRegistryMode(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"mode":"public","ready":true}`))
	}))
	defer ts.Close()
	t.Setenv("PODIUM_REGISTRY", ts.URL)

	out := captureStdout(t, func() {
		if rc := statusCmd(nil); rc != 0 {
			t.Errorf("rc = %d, want 0", rc)
		}
	})
	if !strings.Contains(out, "registry mode:      public") {
		t.Errorf("status output missing public-mode marker:\n%s", out)
	}
	if !strings.Contains(out, "reachability:       OK") {
		t.Errorf("status output missing reachability OK:\n%s", out)
	}
}

// Spec: §13.2.2 / §13.9 — read_only mode also surfaces through
// status.
func TestStatus_SurfacesReadOnlyMode(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"mode":"read_only","ready":true}`))
	}))
	defer ts.Close()
	t.Setenv("PODIUM_REGISTRY", ts.URL)

	out := captureStdout(t, func() {
		_ = statusCmd(nil)
	})
	if !strings.Contains(out, "registry mode:      read_only") {
		t.Errorf("status output missing read_only marker:\n%s", out)
	}
}

// statusAgainst runs `podium status` against a stub whose /healthz answers
// ready and whose /readyz answers readyStatus with readyBody.
func statusAgainst(t *testing.T, readyStatus int, readyBody string) string {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/healthz":
			_, _ = w.Write([]byte(`{"mode":"ready"}`))
		case "/readyz":
			w.WriteHeader(readyStatus)
			_, _ = w.Write([]byte(readyBody))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer ts.Close()
	t.Setenv("PODIUM_REGISTRY", ts.URL)
	return captureStdout(t, func() {
		if rc := statusCmd(nil); rc != 0 {
			t.Errorf("rc = %d, want 0", rc)
		}
	})
}

// Spec: §13.9 — `podium status` prints the /readyz mode followed by the
// names in its degraded list, beside the /healthz mode.
func TestStatus_PrintsDegradedReadiness(t *testing.T) {
	out := statusAgainst(t, http.StatusOK, `{"mode":"degraded","replication_lag_seconds":0,"degraded":["object_store"]}`)
	if !strings.Contains(out, "readiness:          degraded (object_store)\n") {
		t.Errorf("status output missing the degraded readiness line:\n%s", out)
	}
	if !strings.Contains(out, "registry mode:      ready") {
		t.Errorf("status output missing the /healthz mode:\n%s", out)
	}
}

// Spec: §13.9 — a ready registry prints its readiness mode with no list,
// and a not_ready answer prints not_ready.
func TestStatus_PrintsReadyAndNotReadyReadiness(t *testing.T) {
	if out := statusAgainst(t, http.StatusOK, `{"mode":"ready","replication_lag_seconds":0}`); !strings.Contains(out, "readiness:          ready\n") {
		t.Errorf("ready: status output missing readiness line:\n%s", out)
	}
	if out := statusAgainst(t, http.StatusServiceUnavailable, `{"mode":"not_ready","replication_lag_seconds":0}`); !strings.Contains(out, "readiness:          not_ready\n") {
		t.Errorf("not_ready: status output missing readiness line:\n%s", out)
	}
}

// Spec: §13.9 — a /readyz answer without a body the command can read
// prints the HTTP status in place of the mode.
func TestStatus_PrintsReadinessStatusWithoutABody(t *testing.T) {
	out := statusAgainst(t, http.StatusBadGateway, `<html>bad gateway</html>`)
	if !strings.Contains(out, "readiness:          HTTP 502\n") {
		t.Errorf("status output missing the HTTP status readiness line:\n%s", out)
	}
}

// Spec: §13.9 — the /readyz probe has its own budget, so a slow /healthz
// followed by a degraded /readyz that takes the whole 2-second probe
// deadline still prints the readiness line.
func TestStatus_ReadinessHasItsOwnBudget(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/healthz":
			time.Sleep(1200 * time.Millisecond)
			_, _ = w.Write([]byte(`{"mode":"ready"}`))
		case "/readyz":
			time.Sleep(2 * time.Second)
			_, _ = w.Write([]byte(`{"mode":"degraded","replication_lag_seconds":0,"degraded":["object_store"]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer ts.Close()
	t.Setenv("PODIUM_REGISTRY", ts.URL)
	out := captureStdout(t, func() { _ = statusCmd(nil) })
	if !strings.Contains(out, "readiness:          degraded (object_store)\n") {
		t.Errorf("status output lacks the readiness line after a slow /healthz:\n%s", out)
	}
}

// Spec: §13.9 — an unreachable registry prints no readiness line; the
// reachability line reports the failure.
func TestStatus_UnreachableRegistryPrintsNoReadiness(t *testing.T) {
	t.Setenv("PODIUM_REGISTRY", "http://127.0.0.1:1")
	out := captureStdout(t, func() { _ = statusCmd(nil) })
	if strings.Contains(out, "readiness:") {
		t.Errorf("status output carries a readiness line for an unreachable registry:\n%s", out)
	}
}

// Spec: §13.10 — when the registry is unreachable, status
// reports the failure cleanly without a panic.
func TestStatus_UnreachableRegistry(t *testing.T) {
	t.Setenv("PODIUM_REGISTRY", "http://127.0.0.1:1") // unbound port
	out := captureStdout(t, func() {
		_ = statusCmd(nil)
	})
	if !strings.Contains(out, "UNREACHABLE") {
		t.Errorf("status output missing UNREACHABLE marker:\n%s", out)
	}
}

// Spec: §7.5.2 / §7.7 — `podium status` resolves the registry and harness from
// the merged sync.yaml (not only the environment), so the diagnostic reflects
// what a sync would actually use. A filesystem-source registry is marked as
// such and skips the HTTP reachability probe.
func TestStatus_ResolvesRegistryAndHarnessFromSyncYAML(t *testing.T) {
	t.Setenv("PODIUM_REGISTRY", "")
	t.Setenv("PODIUM_HARNESS", "")
	t.Setenv("HOME", t.TempDir()) // isolate the user-global config scope
	t.Setenv("USERPROFILE", t.TempDir())

	dir := t.TempDir()
	regDir := filepath.Join(dir, "reg")
	if err := os.MkdirAll(filepath.Join(dir, ".podium"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(regDir, 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := "defaults:\n  registry: " + regDir + "\n  harness: claude-code\n"
	if err := os.WriteFile(filepath.Join(dir, ".podium", "sync.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	out := captureStdout(t, func() {
		if rc := statusCmd(nil); rc != 0 {
			t.Errorf("rc = %d, want 0", rc)
		}
	})
	if !strings.Contains(out, "registry:           "+regDir) {
		t.Errorf("status did not resolve registry from sync.yaml:\n%s", out)
	}
	if !strings.Contains(out, "harness:            claude-code") {
		t.Errorf("status did not resolve harness from sync.yaml:\n%s", out)
	}
	if !strings.Contains(out, "source:             filesystem") {
		t.Errorf("status did not mark the filesystem registry:\n%s", out)
	}
}
