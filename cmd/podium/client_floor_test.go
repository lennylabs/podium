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
	"github.com/lennylabs/podium/pkg/clientfloor"
	"github.com/lennylabs/podium/pkg/outbound"
	synccfg "github.com/lennylabs/podium/pkg/sync"
)

// restorePolicy reinstates the process's outbound policy after a test that
// installs one.
func restorePolicy(t *testing.T) {
	t.Helper()
	prev := outbound.Default()
	t.Cleanup(func() { outbound.SetDefault(prev) })
}

// Spec: §7.2.3 — the CLI's check writes the rendered message alone on
// standard error and exits 1 for a refusal reached through a consumer client
// or jsonClient on a registry request, which carries X-Podium-Client, and
// leaves other responses alone; serve installs no check.
func TestInstallClientFloor(t *testing.T) {
	restorePolicy(t)

	installClientFloorFor("serve")
	if _, ok := jsonClient().Transport.(*clientfloor.Transport); ok {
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
	send(consumerClient(srv.URL), "/refuse", false)
	if len(exits) != 0 || stderr.Len() != 0 {
		t.Fatalf("a response to a request without the header ended the command: %v %q", exits, stderr.String())
	}
	for _, c := range []*http.Client{consumerClient(srv.URL), jsonClient()} {
		send(c, "/refuse", true)
	}
	resp, err := consumerClient(srv.URL).Get(srv.URL + "/ok")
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
	restorePolicy(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"code":"registry.client_version_unsupported","message":"Update podium."}`)
	}))
	t.Cleanup(srv.Close)
	var stderr bytes.Buffer
	var exits []int
	installClientFloor(&stderr, func(code int) { exits = append(exits, code) })
	prepare := func(r *http.Request) { r.Header.Set(audit.ClientHeader, cliClientHeader()) }
	// podium verify's source uses jsonClient; podium sync's builds its own
	// consumer client.
	for _, c := range []*http.Client{jsonClient(), synccfg.ConsumerClient(srv.URL, 0)} {
		_, _ = attest.HTTPBundleSource{BaseURL: srv.URL, Client: c, Prepare: prepare}.Bundle(context.Background(), "sha256:x")
	}
	if len(exits) != 2 || stderr.String() != "Update podium.\nUpdate podium.\n" {
		t.Errorf("exits = %v, stderr = %q", exits, stderr.String())
	}
}
