package main

import (
	"net/http"
	"net/http/httptest"
	gosync "sync"
	"testing"
)

// Spec: §7.3.1 (Layer IDs) — the layer commands send the ID they are given
// in ordinary query encoding, so a stored layer whose ID an earlier release
// admitted with a space, '&', '#', '%', or '+' reaches the registry as that ID
// byte for byte, which `podium layer unregister` needs to remove it. impact
// encodes its artifact ID the same way.
func TestLayerCommands_QueryEscapeTheID(t *testing.T) {
	const id = "Team Finance & ops#1 50%+"
	var mu gosync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.URL.Path+" "+r.URL.Query().Get("id"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	for name, run := range map[string]func() int{
		"unregister": func() int { return layerUnregister([]string{"--registry", srv.URL, id}) },
		"restore":    func() int { return layerRestore([]string{"--registry", srv.URL, id}) },
		"reingest":   func() int { return layerReingest([]string{"--registry", srv.URL, id}) },
		"update":     func() int { return layerUpdate([]string{"--registry", srv.URL, "--id", id, "--ref", "dev"}) },
		"impact":     func() int { return impactCmd([]string{"--registry", srv.URL, id}) },
	} {
		mu.Lock()
		got = nil
		mu.Unlock()
		_ = captureStdout(t, func() { withStderr(t, func() { _ = run() }) })
		mu.Lock()
		if len(got) != 1 || got[0][len(got[0])-len(id):] != id {
			t.Errorf("%s sent %q, want one request whose id is %q", name, got, id)
		}
		mu.Unlock()
	}
}
