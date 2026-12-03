package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Spec: §7.2.3 — the CLI's check writes the rendered message alone on
// standard error and exits 1 for a refusal reached through http.DefaultClient
// or doJSONClient, and leaves other responses alone; serve installs nothing.
func TestInstallClientFloor(t *testing.T) {
	prevDefault, prevJSON := http.DefaultClient.Transport, doJSONClient.Transport
	t.Cleanup(func() { http.DefaultClient.Transport, doJSONClient.Transport = prevDefault, prevJSON })

	installClientFloorFor("serve")
	if http.DefaultClient.Transport != prevDefault || doJSONClient.Transport != prevJSON {
		t.Fatal("serve installed the check")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ok" {
			_, _ = io.WriteString(w, "{}")
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"code":"registry.client_version_unsupported","message":"Update podium.\u001b[0m"}`)
	}))
	t.Cleanup(srv.Close)

	var stderr bytes.Buffer
	var exits []int
	installClientFloor(&stderr, func(code int) { exits = append(exits, code) })
	for _, c := range []*http.Client{http.DefaultClient, doJSONClient} {
		resp, err := c.Get(srv.URL + "/refuse")
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	resp, err := http.DefaultClient.Get(srv.URL + "/ok")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if got, want := stderr.String(), "Update podium.[0m\nUpdate podium.[0m\n"; got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
	if len(exits) != 2 || exits[0] != 1 || exits[1] != 1 {
		t.Errorf("exits = %v, want [1 1]", exits)
	}
}
