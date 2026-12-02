package server_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// Spec: §4.7.6 — over HTTP, a session_id of up to 256 bytes is accepted by
// search_artifacts, load_artifact, and the bulk load, and a longer one is
// refused with 400 registry.invalid_argument. Before the cap, a caller could
// send a session_id of up to the header limit on every load.
// Matrix: §6.10 (registry.invalid_argument)
func TestSessionID_LengthCapOverHTTP(t *testing.T) {
	t.Parallel()
	ts := newSessionFixture(t)
	for _, tc := range []struct {
		length int
		want   int
	}{{256, http.StatusOK}, {257, http.StatusBadRequest}} {
		session := strings.Repeat("s", tc.length)
		for _, path := range []string{
			"/v1/load_artifact?id=team/a&session_id=" + url.QueryEscape(session),
			"/v1/search_artifacts?query=team&session_id=" + url.QueryEscape(session),
		} {
			resp, err := http.Get(ts.URL + path)
			if err != nil {
				t.Fatalf("GET: %v", err)
			}
			wantStatusCode(t, resp, tc.want, path[:22])
		}
		body, _ := json.Marshal(map[string]any{"ids": []string{"team/a"}, "session_id": session})
		resp, err := http.Post(ts.URL+"/v1/artifacts:batchLoad", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatalf("POST: %v", err)
		}
		wantStatusCode(t, resp, tc.want, "batchLoad")
	}
}

// wantStatusCode fails unless resp has status want, and for a 400 that its
// error code is registry.invalid_argument.
func wantStatusCode(t *testing.T, resp *http.Response, want int, what string) {
	t.Helper()
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != want {
		t.Errorf("%s: status %d, want %d", what, resp.StatusCode, want)
		return
	}
	if want != http.StatusBadRequest {
		return
	}
	var env struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil || env.Code != "registry.invalid_argument" {
		t.Errorf("%s: code %q (%v), want registry.invalid_argument", what, env.Code, err)
	}
}
