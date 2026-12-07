package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

// degradedStub answers /readyz with the given status and body and /healthz
// with the given mode, as a registry whose object store is down answers.
func degradedStub(t *testing.T, readyStatus int, readyBody map[string]any, healthMode string) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/readyz":
			w.WriteHeader(readyStatus)
			_ = json.NewEncoder(w).Encode(readyBody)
		case "/healthz":
			_ = json.NewEncoder(w).Encode(map[string]any{"mode": healthMode})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(ts.Close)
	return ts
}

// Spec: §13.9 — a registry that answers /readyz with 200 degraded is
// reported as mode degraded, connected, with the registry's degraded list,
// and the call counts as a successful registry call.
func TestHealthTool_DegradedRegistry(t *testing.T) {
	t.Parallel()
	ts := degradedStub(t, http.StatusOK, map[string]any{
		"mode": "degraded", "replication_lag_seconds": 0, "degraded": []string{"object_store"},
	}, "ready")
	res := newHealthServer(ts.URL).healthTool().(healthResult)
	if res.Mode != "degraded" || !res.Connected {
		t.Fatalf("health = (%q, connected %v), want (degraded, true)", res.Mode, res.Connected)
	}
	if want := []string{"object_store"}; !reflect.DeepEqual(res.Degraded, want) {
		t.Errorf("degraded = %v, want %v", res.Degraded, want)
	}
	if res.LastSuccessfulCall == "" {
		t.Error("last_successful_call empty; a 200 degraded answer is a successful call")
	}
}

// Spec: §13.9 — public outranks degraded when /healthz reports public
// mode, and the degraded list stays in the result.
func TestHealthTool_PublicOutranksDegraded(t *testing.T) {
	t.Parallel()
	ts := degradedStub(t, http.StatusOK, map[string]any{
		"mode": "degraded", "degraded": []string{"object_store"},
	}, "public")
	res := newHealthServer(ts.URL).healthTool().(healthResult)
	if res.Mode != "public" {
		t.Errorf("mode = %q, want public", res.Mode)
	}
	if want := []string{"object_store"}; !reflect.DeepEqual(res.Degraded, want) {
		t.Errorf("degraded = %v, want %v", res.Degraded, want)
	}
}

// Spec: §13.9 — a read_only registry whose object store is down keeps
// read_only as its mode and reports the list beside it.
func TestHealthTool_ReadOnlyKeepsTheDegradedList(t *testing.T) {
	t.Parallel()
	ts := degradedStub(t, http.StatusOK, map[string]any{
		"mode": "read_only", "degraded": []string{"object_store"},
	}, "read_only")
	res := newHealthServer(ts.URL).healthTool().(healthResult)
	if res.Mode != "read_only" || !reflect.DeepEqual(res.Degraded, []string{"object_store"}) {
		t.Errorf("health = (%q, %v), want (read_only, [object_store])", res.Mode, res.Degraded)
	}
}

// Spec: §13.9 — a 503 not_ready answer stays unreachable with connected
// true, and the list the body carries is passed through.
func TestHealthTool_NotReadyPassesTheList(t *testing.T) {
	t.Parallel()
	ts := degradedStub(t, http.StatusServiceUnavailable, map[string]any{
		"mode": "not_ready", "degraded": []string{"object_store"},
	}, "ready")
	res := newHealthServer(ts.URL).healthTool().(healthResult)
	if res.Mode != "unreachable" || !res.Connected {
		t.Fatalf("health = (%q, connected %v), want (unreachable, true)", res.Mode, res.Connected)
	}
	if !reflect.DeepEqual(res.Degraded, []string{"object_store"}) {
		t.Errorf("degraded = %v, want [object_store]", res.Degraded)
	}
}

// Spec: §13.9 — a healthy registry's result carries no degraded member.
func TestHealthTool_ReadyResultOmitsDegraded(t *testing.T) {
	t.Parallel()
	ts := readyzStub(t, "ready", http.StatusOK)
	res := newHealthServer(ts.URL).healthTool().(healthResult)
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "degraded") {
		t.Errorf("health result = %s, want no degraded member", raw)
	}
}
