package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/outbound"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/store/storetest"
	"github.com/lennylabs/podium/pkg/version"
)

// installProfile installs a process outbound policy under the profile and
// exception entries for the test, and restores the default afterwards.
func installProfile(t *testing.T, profile, entries string) {
	t.Helper()
	s, err := cryptoprofile.Parse(profile, true, entries)
	if err != nil {
		t.Fatal(err)
	}
	outbound.SetDefault(outbound.New(s))
	t.Cleanup(func() { outbound.SetDefault(nil) })
}

// newPinFixture boots a server holding team/a and returns it with the
// content hash the store sealed it under.
func newPinFixture(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	st := store.NewMemory()
	if err := st.CreateTenant(context.Background(), store.Tenant{ID: "default"}); err != nil {
		t.Fatal(err)
	}
	m := storetest.Seal(t, store.ManifestRecord{TenantID: "default", ArtifactID: "team/a", Version: "1.0.0", Type: "skill", Layer: "l"}, nil, nil)
	if err := st.PutManifest(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	reg := core.New(st, "default", []layer.Layer{{ID: "l", Precedence: 1, Visibility: layer.Visibility{Public: true}}})
	ts := httptest.NewServer(server.New(reg).Handler())
	t.Cleanup(ts.Close)
	return ts, m.ContentHash
}

// Matrix: §6.10 (materialize.crypto_profile_violation)
// Spec: §4.7.6, §13.12 (Evaluation) — under its cnsa2 profile the registry
// answers a load_artifact request and a batch item that carry a sha256:
// content pin with 400 materialize.crypto_profile_violation and the surface
// content-pin; content-pin admits the pin, which then resolves as before.
// The test installs the process policy, so it does not run in parallel.
func TestContentPin_CNSA2Refusal(t *testing.T) {
	ts, pin := newPinFixture(t)
	load := func() (int, server.ErrorResponse) {
		resp, err := http.Get(ts.URL + "/v1/load_artifact?id=team/a&version=" + url.QueryEscape(pin))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var e server.ErrorResponse
		_ = json.NewDecoder(resp.Body).Decode(&e)
		return resp.StatusCode, e
	}
	batch := func() server.BatchLoadEnvelope {
		body, _ := json.Marshal(map[string]any{"ids": []string{"team/a"}, "version_pins": map[string]string{"team/a": pin}})
		resp, err := http.Post(ts.URL+"/v1/artifacts:batchLoad", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var out []server.BatchLoadEnvelope
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || len(out) != 1 {
			t.Fatalf("batch: %v, %d entries", err, len(out))
		}
		return out[0]
	}

	installProfile(t, "cnsa2", "")
	status, e := load()
	if status != http.StatusBadRequest || e.Code != cryptoprofile.CodeMaterializeViolation || e.Details["surface"] != "content-pin" ||
		!strings.Contains(e.Message, pin) || strings.HasPrefix(e.Message, e.Code) || e.Retryable || e.SuggestedAction == "" {
		t.Fatalf("load = %d %+v, want 400 crypto_profile_violation (content-pin)", status, e)
	}
	item := batch()
	if item.Status != "error" || item.Error == nil || item.Error.Code != cryptoprofile.CodeMaterializeViolation || item.Error.Details["surface"] != "content-pin" {
		t.Fatalf("batch item = %+v, want crypto_profile_violation (content-pin)", item)
	}

	// A sha384: content pin passes under cnsa2.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/load_artifact?id=team/a", nil)
	req.Header.Set(server.DeliveryRecordHeader, version.DeliveryRecordHeaderValue())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var served struct {
		ContentDigest string `json:"content_digest"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&served)
	_ = resp.Body.Close()
	if !strings.HasPrefix(served.ContentDigest, "sha384:") {
		t.Fatalf("content_digest = %q", served.ContentDigest)
	}
	sha256Pin := pin
	pin = served.ContentDigest
	if status, e := load(); status != http.StatusOK {
		t.Fatalf("sha384 pin: load = %d %+v", status, e)
	}
	if item := batch(); item.Status != "ok" {
		t.Fatalf("sha384 pin: batch item = %+v", item)
	}
	pin = sha256Pin

	installProfile(t, "cnsa2", "content-pin")
	if status, e := load(); status != http.StatusOK {
		t.Fatalf("content-pin entry: load = %d %+v", status, e)
	}
	if item := batch(); item.Status != "ok" {
		t.Fatalf("content-pin entry: batch item = %+v", item)
	}
}
