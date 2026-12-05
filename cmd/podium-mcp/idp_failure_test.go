package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/identity"
)

// idpBridge returns a bridge in always-revalidate whose registry refuses
// connections, which holds a verified cached copy of team/x whose entry
// stores an entity tag, and whose device-code credential is an expired JWT
// with a refresh token, so every registry request needs the identity
// provider at idp.
func idpBridge(t *testing.T, idp string) *mcpServer {
	t.Helper()
	dir := t.TempDir()
	s := cacheServer(t, dir, "http://127.0.0.1:1", "always-revalidate")
	s.cfg.identityProvider = "oauth-device-code"
	s.cfg.oauthAuthEndpoint = idp + "/device"
	s.cfg.oauthTokenURL = idp + "/token"
	s.cfg.oauthClientID = "podium-cli"
	store := identity.NewMemoryStore()
	_ = store.Save(s.cfg.registry, jwtWithExp(time.Now().Unix()-60))
	_ = store.Save(identity.RefreshLabel(s.cfg.registry), "RT")
	s.tokens = store
	rec := cachedRecord("team/x", "---\ntype: agent\nversion: 1.0.0\n---\nbody\n", "body\n", nil)
	rec.ETag = `"` + rec.ContentHash + `"`
	if err := s.cacheVerifiedRecord(rec); err != nil {
		t.Fatalf("cacheVerifiedRecord: %v", err)
	}
	putCachedLatest(s.resolutions, rec, time.Now())
	return s
}

// callToolRPC sends one tools/call request through handle and returns the
// envelope of its result.
func callToolRPC(t *testing.T, s *mcpServer, name string, args map[string]any) map[string]any {
	t.Helper()
	params, err := json.Marshal(map[string]any{"name": name, "arguments": args})
	if err != nil {
		t.Fatal(err)
	}
	resp := s.handle(rpcRequest{JSONRPC: "2.0", ID: json.RawMessage(`1`), Method: "tools/call", Params: params})
	b, err := json.Marshal(resp.Result)
	if err != nil {
		t.Fatal(err)
	}
	var r struct {
		StructuredContent map[string]any `json:"structuredContent"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatalf("decode %s: %v", b, err)
	}
	return r.StructuredContent
}

var idpTools = []struct {
	name string
	args map[string]any
}{
	{"load_artifact", map[string]any{"id": "team/x"}},
	{"load_domain", map[string]any{"path": "team"}},
	{"search_domains", map[string]any{"query": "x"}},
	{"search_artifacts", map[string]any{"query": "x"}},
}

// Spec: §6.10 (auth.token_expired), §7.4, §12 — an identity provider the MCP
// server cannot reach is a degraded network: with the network down and the
// access token expired, the failed refresh falls back as an unreachable
// registry does. load_artifact is served from the cache with the offline
// status, and the discovery meta-tools return the offline status.
func TestToolCall_IdentityProviderUnreachableFallsBack(t *testing.T) {
	t.Parallel()
	s := idpBridge(t, "http://127.0.0.1:1")
	for _, tool := range idpTools {
		out := callToolRPC(t, s, tool.name, tool.args)
		if out["status"] != "offline" {
			t.Errorf("%s = %v, want the offline status", tool.name, out)
		}
		if tool.name == "load_artifact" && (out["manifest_body"] != "body\n" || out["served_from_cache"] != true) {
			t.Errorf("load_artifact = %v, want the cached copy", out)
		}
	}
}

// refusingIdP is an identity provider that refuses the refresh and the
// device authorization, counting the requests it receives.
func refusingIdP(t *testing.T, hits *atomic.Int32) string {
	t.Helper()
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		if strings.HasSuffix(r.URL.Path, "/token") {
			_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
			return
		}
		_, _ = io.WriteString(w, `{"error":"access_denied"}`)
	}))
	t.Cleanup(idp.Close)
	return idp.URL
}

// Spec: §6.10 (auth.token_expired), §6.9 (oauth-device-code) — an identity
// provider that refuses to issue the credential fails the call with
// auth.token_expired: the cache does not answer load_artifact in its place,
// though it holds a verified copy, and the discovery meta-tools return the
// error rather than the offline status. The call reaches the identity
// provider once for the refresh and once for the device authorization,
// although the cached load sends a HEAD and then a GET.
// Matrix: §6.10 (auth.token_expired)
func TestToolCall_IdentityProviderRefusalSkipsTheCache(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	s := idpBridge(t, refusingIdP(t, &hits))
	for _, tool := range idpTools {
		hits.Store(0)
		out := callToolRPC(t, s, tool.name, tool.args)
		if out["code"] != "auth.token_expired" || out["retryable"] != false {
			t.Errorf("%s = %v, want auth.token_expired", tool.name, out)
		}
		if _, ok := out["status"]; ok {
			t.Errorf("%s carries a status: %v", tool.name, out)
		}
		if n := hits.Load(); n != 2 {
			t.Errorf("%s reached the identity provider %d times, want 2 (refresh, device authorization)", tool.name, n)
		}
	}
}

// Spec: §6.10, §7.4 — idpRefused separates the identity provider's refusals
// from the failures to reach it.
func TestIDPRefused(t *testing.T) {
	t.Parallel()
	refused := []error{identity.ErrAccessDenied, identity.ErrExpiredToken, errDeviceCodeExpired}
	for _, err := range refused {
		if !idpRefused(err) {
			t.Errorf("idpRefused(%v) = false", err)
		}
	}
	if idpRefused(io.ErrUnexpectedEOF) {
		t.Error("idpRefused(transport error) = true")
	}
}

// pollingIdP issues a device code at once and answers every token poll with
// poll, an OAuth error code; an empty poll closes the connection instead.
// The refresh is refused, so every call runs the device flow.
func pollingIdP(t *testing.T, poll string) string {
	t.Helper()
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/device"):
			_, _ = io.WriteString(w, `{"device_code":"DC","user_code":"WXYZ-1234","verification_uri":"http://idp/activate","interval":1,"expires_in":600}`)
		case r.FormValue("grant_type") == "refresh_token":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
		case poll == "":
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
		default:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"`+poll+`"}`)
		}
	}))
	t.Cleanup(idp.Close)
	return idp.URL
}

// Spec: §6.10 (auth.token_expired), §7.4 — during the device flow, a sign-in
// the user denies and a device code that expires before the user approves
// it are refusals (auth.token_expired, no cache answer), and an identity
// provider that drops the poll connection is a degraded network (the cached
// copy with the offline status).
func TestToolCall_DeviceFlowPollOutcomes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, poll, code, status string
	}{
		{"denied", "access_denied", "auth.token_expired", ""},
		{"expired", "authorization_pending", "auth.token_expired", ""},
		{"dropped", "", "", "offline"},
	} {
		s := idpBridge(t, pollingIdP(t, c.poll))
		s.deviceFlowWait = 300 * time.Millisecond
		var elicit strings.Builder
		s.out = json.NewEncoder(&elicit)
		out := callToolRPC(t, s, "load_artifact", map[string]any{"id": "team/x"})
		for member, want := range map[string]string{"code": c.code, "status": c.status} {
			got, has := out[member]
			if (want == "" && has) || (want != "" && got != want) {
				t.Errorf("%s: %s = %v, want %q (%v)", c.name, member, got, want, out)
			}
		}
		if !strings.Contains(elicit.String(), "WXYZ-1234") {
			t.Errorf("%s: the device code was not elicited", c.name)
		}
	}
}
