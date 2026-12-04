package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/audit"
)

// Spec: §7.2.3 — the CLI's check writes the rendered message alone on
// standard error and exits 1 for a refusal reached through http.DefaultClient
// or doJSONClient on a registry request, which carries X-Podium-Client, and
// leaves other responses alone; serve installs nothing.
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
	send := func(c *http.Client, path string, withHeader bool) {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		if withHeader {
			req.Header.Set(audit.ClientHeader, cliClientHeader())
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	// A request without X-Podium-Client goes to object storage or an
	// identity provider, never to the registry's control plane, so its
	// answer cannot end the command whatever it carries.
	send(http.DefaultClient, "/refuse", false)
	if len(exits) != 0 || stderr.Len() != 0 {
		t.Fatalf("a response to a request without the header ended the command: %v %q", exits, stderr.String())
	}
	for _, c := range []*http.Client{http.DefaultClient, doJSONClient} {
		send(c, "/refuse", true)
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

// Spec: §7.2.3 — the bundle fetches of podium sync and podium verify send
// X-Podium-Client through a hooked client, so the CLI's check ends the
// command on a refused bundle fetch before the attestation check sees it.
func TestInstallClientFloor_CatchesBundleFetch(t *testing.T) {
	prevDefault, prevJSON := http.DefaultClient.Transport, doJSONClient.Transport
	t.Cleanup(func() { http.DefaultClient.Transport, doJSONClient.Transport = prevDefault, prevJSON })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"code":"registry.client_version_unsupported","message":"Update podium."}`)
	}))
	t.Cleanup(srv.Close)
	var stderr bytes.Buffer
	var exits []int
	installClientFloor(&stderr, func(code int) { exits = append(exits, code) })
	prepare := func(r *http.Request) { r.Header.Set(audit.ClientHeader, cliClientHeader()) }
	// podium verify's source uses doJSONClient; podium sync's uses a client on
	// http.DefaultClient's transport.
	for _, c := range []*http.Client{doJSONClient, {Transport: http.DefaultClient.Transport}} {
		_, _ = attest.HTTPBundleSource{BaseURL: srv.URL, Client: c, Prepare: prepare}.Bundle(context.Background(), "sha256:x")
	}
	if len(exits) != 2 || stderr.String() != "Update podium.\nUpdate podium.\n" {
		t.Errorf("exits = %v, stderr = %q", exits, stderr.String())
	}
}
