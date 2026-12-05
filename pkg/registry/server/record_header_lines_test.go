package server_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/version"
)

// Spec: §7.2 (Delivery record version), §4.7.10 (Record version changes) —
// the registry reads X-Podium-Delivery-Record only when the request carries
// exactly one field line of it: repeated lines combine into a list under
// HTTP, which is a reserved form, so they receive version 2 whatever they
// hold.
func TestLoadArtifact_RepeatedRecordVersionLines(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	testharness.WriteTree(t, dir, testharness.WriteTreeOption{
		Path: "team/x/ARTIFACT.md", Content: "---\ntype: agent\nversion: 1.0.0\ndescription: d\n---\n\nbody\n",
	})
	srv, err := server.NewFromFilesystem(dir)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	for _, c := range []struct {
		lines []string
		want  int
	}{
		{[]string{"3"}, version.DeliveryRecordV3},
		{[]string{"3", "4"}, version.DeliveryRecordV2},
		{[]string{"4", "3"}, version.DeliveryRecordV2},
		{[]string{"3", "3"}, version.DeliveryRecordV2},
	} {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/load_artifact?id=team/x", nil)
		for _, l := range c.lines {
			req.Header.Add(server.DeliveryRecordHeader, l)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		served, err := version.ParseLoadResponse(raw)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("lines %q: %d %s (%v)", c.lines, resp.StatusCode, raw, err)
		}
		got := served.Record.RecordVersion
		if got == 0 {
			got = version.DeliveryRecordV2
		}
		if got != c.want {
			t.Errorf("lines %q: record version %d, want %d", c.lines, got, c.want)
		}
	}
}

// Spec: §7.6.2 — a batchLoad body is read up to 1 MiB, so a body that
// continues past the bound is refused with registry.invalid_argument
// rather than buffered whole, and a body within it loads.
func TestBatchLoad_BodyBound(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	testharness.WriteTree(t, dir, testharness.WriteTreeOption{
		Path: "team/x/ARTIFACT.md", Content: "---\ntype: agent\nversion: 1.0.0\ndescription: d\n---\n\nbody\n",
	})
	srv, err := server.NewFromFilesystem(dir)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	for name, c := range map[string]struct {
		pad    int
		status int
	}{"within": {1 << 10, http.StatusOK}, "beyond": {1 << 20, http.StatusBadRequest}} {
		body := `{"ids":["team/x"]` + strings.Repeat(" ", c.pad) + `}`
		resp, err := http.Post(ts.URL+"/v1/artifacts:batchLoad", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != c.status {
			t.Errorf("%s: status %d (%s), want %d", name, resp.StatusCode, raw, c.status)
		}
		if c.status == http.StatusBadRequest && !strings.Contains(string(raw), "registry.invalid_argument") {
			t.Errorf("%s: body %s, want registry.invalid_argument", name, raw)
		}
	}
}
