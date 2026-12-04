package clientfloor

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/lennylabs/podium/pkg/audit"
)

// Spec: §7.2.3 — a client renders the message by replacing invalid UTF-8,
// removing every control character, and keeping the first 1024 code points;
// an empty result becomes the code.
func TestRenderMessage(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"Update podium.":                  "Update podium.",
		"\x1b[31mred\x1b[0m\x07":          "[31mred[0m",
		"a\u009b2Jb\x00c\r\nd\te\x7f":     "a2Jbcde",
		"bad\xffbyte":                     "bad\uFFFDbyte",
		"":                                Code,
		"\x1b\x00":                        Code,
		"café {version} «ok» \u202e text": "café {version} «ok» \u202e text",
	}
	for in, want := range cases {
		if got := RenderMessage(in); got != want {
			t.Errorf("RenderMessage(%q) = %q, want %q", in, got, want)
		}
	}
	long := strings.Repeat("é", MaxRenderedCodePoints+50)
	if got := RenderMessage(long); utf8.RuneCountInString(got) != MaxRenderedCodePoints {
		t.Errorf("rendered %d code points, want %d", utf8.RuneCountInString(got), MaxRenderedCodePoints)
	}
	controls := strings.Repeat("\x1b", 2000) + "ok"
	if got := RenderMessage(controls); got != "ok" {
		t.Errorf("RenderMessage(controls then ok) = %q", got)
	}
}

// Spec: §7.2.3 — a client identifies the refusal by the code alone.
func TestParseRefusal(t *testing.T) {
	t.Parallel()
	ref, ok := ParseRefusal([]byte(`{"code":"registry.client_version_unsupported","message":"old \u001b[2Jclient","details":{"client":"cli","version":"0.7.0","minimum":"0.8.0"},"suggested_action":"Update."}`))
	if !ok {
		t.Fatal("refusal not recognized")
	}
	if ref.Message != "old [2Jclient" || ref.Details["minimum"] != "0.8.0" || ref.SuggestedAction != "Update." {
		t.Errorf("refusal = %+v", ref)
	}
	for _, body := range []string{`{"code":"registry.not_found","message":"x"}`, `not json`, ``, `{"message":"x"}`} {
		if _, ok := ParseRefusal([]byte(body)); ok {
			t.Errorf("ParseRefusal(%q) recognized a refusal", body)
		}
	}
}

type errBody struct{ read int }

func (e *errBody) Read(p []byte) (int, error) {
	if e.read > 0 {
		return 0, errors.New("broken body")
	}
	e.read++
	n := copy(p, `{"code":`)
	return n, nil
}
func (e *errBody) Close() error { return nil }

type fixedRoundTripper struct{ resp *http.Response }

func (f fixedRoundTripper) RoundTrip(*http.Request) (*http.Response, error) { return f.resp, nil }

// Spec: §7.2.2, §7.2.3 — the client transport reports a refusal only for a
// request that carried X-Podium-Client, the control-plane requests to the
// registry, and returns every response with its body intact, a non-refusal
// 400 and a body that fails to read included.
func TestTransport(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/refuse":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"code":"registry.client_version_unsupported","message":"update"}`)
		case "/other400":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"code":"registry.invalid_argument","message":"`+strings.Repeat("x", maxRefusalBody)+`"}`)
		default:
			_, _ = io.WriteString(w, `{"code":"registry.client_version_unsupported"}`)
		}
	}))
	t.Cleanup(srv.Close)
	var got []string
	client := &http.Client{Transport: &Transport{OnRefusal: func(r ClientRefusal) { got = append(got, r.Message) }}}
	get := func(url string, withHeader bool) *http.Response {
		req, _ := http.NewRequest(http.MethodGet, url, nil)
		if withHeader {
			req.Header.Set(audit.ClientHeader, "name=cli&version=0.7.0")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	// A refusal body from a request without X-Podium-Client, such as a
	// presigned object-store link or an identity provider, is not examined.
	if resp := get(srv.URL+"/refuse", false); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d", resp.StatusCode)
	} else {
		_ = resp.Body.Close()
	}
	if len(got) != 0 {
		t.Fatalf("a response to a request without the header was reported: %v", got)
	}
	for _, path := range []string{"/refuse", "/other400", "/ok"} {
		resp := get(srv.URL+path, true)
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if !strings.Contains(string(body), `"code"`) || (path == "/other400" && len(body) < maxRefusalBody) {
			t.Errorf("%s: body not intact (%d bytes)", path, len(body))
		}
	}
	if len(got) != 1 || got[0] != "update" {
		t.Errorf("refusals reported = %v, want [update]", got)
	}
	noHook := &http.Client{Transport: &Transport{}}
	hookReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/refuse", nil)
	hookReq.Header.Set(audit.ClientHeader, "name=cli&version=0.7.0")
	if resp, err := noHook.Do(hookReq); err != nil || resp.StatusCode != 400 {
		t.Errorf("no hook: %v %v", resp, err)
	} else {
		_ = resp.Body.Close()
	}
	broken := &Transport{
		Base:      fixedRoundTripper{&http.Response{StatusCode: 400, Body: &errBody{}}},
		OnRefusal: func(ClientRefusal) { t.Error("a broken body reported a refusal") },
	}
	req, _ := http.NewRequest(http.MethodGet, "http://example.invalid", nil)
	req.Header.Set(audit.ClientHeader, "name=cli&version=0.7.0")
	resp, err := broken.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	if b, _ := io.ReadAll(resp.Body); string(b) != `{"code":` {
		t.Errorf("replayed body = %q", b)
	}
	_ = resp.Body.Close()
}

// Spec: §7.2.3 — RefusalFromResponse returns the refusal a 400 body carries,
// and nil for no response, another status, a body that is no refusal, and a
// body that fails to read; the error names the code and the message.
func TestRefusalFromResponse(t *testing.T) {
	t.Parallel()
	resp := func(status int, body io.ReadCloser) *http.Response {
		return &http.Response{StatusCode: status, Body: body}
	}
	ref := RefusalFromResponse(resp(400, io.NopCloser(strings.NewReader(`{"code":"registry.client_version_unsupported","message":"Update.\u0007"}`))))
	if ref == nil || ref.Message != "Update." || ref.Error() != "registry.client_version_unsupported: Update." {
		t.Fatalf("refusal = %+v", ref)
	}
	for name, r := range map[string]*http.Response{
		"nil":         nil,
		"status":      resp(403, io.NopCloser(strings.NewReader(`{"code":"registry.client_version_unsupported"}`))),
		"other code":  resp(400, io.NopCloser(strings.NewReader(`{"code":"registry.invalid_argument"}`))),
		"broken body": resp(400, &errBody{read: 1}),
	} {
		if got := RefusalFromResponse(r); got != nil {
			t.Errorf("%s: refusal = %+v, want nil", name, got)
		}
	}
}

// Spec: §7.2.2, §7.2.3 — http.Client forwards X-Podium-Client on a redirect,
// so the transport reacts only when the request it carries went to the host
// the client first sent it to: a refusal-shaped 400 from another host after
// a redirect is not a refusal, and one after a redirect within the same host
// still is.
func TestTransport_RedirectToAnotherHost(t *testing.T) {
	t.Parallel()
	refusing := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hop" {
			http.Redirect(w, r, "/refuse", http.StatusTemporaryRedirect)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"code":"registry.client_version_unsupported","message":"from the target"}`)
	})
	target := httptest.NewServer(refusing)
	t.Cleanup(target.Close)
	// The registry redirects /elsewhere to the target, another host:port,
	// and /same to its own /refuse.
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/same" {
			http.Redirect(w, r, "/refuse", http.StatusTemporaryRedirect)
			return
		}
		if r.URL.Path == "/refuse" {
			refusing.ServeHTTP(w, r)
			return
		}
		http.Redirect(w, r, target.URL+"/refuse", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(registry.Close)
	var got []string
	client := &http.Client{Transport: &Transport{OnRefusal: func(r ClientRefusal) { got = append(got, r.Message) }}}
	do := func(url string) {
		req, _ := http.NewRequest(http.MethodGet, url, nil)
		req.Header.Set(audit.ClientHeader, "name=cli&version=0.7.0")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	do(registry.URL + "/elsewhere")
	if len(got) != 0 {
		t.Fatalf("a 400 from the redirect target was reported: %v", got)
	}
	do(registry.URL + "/same")
	if len(got) != 1 {
		t.Errorf("a refusal after a same-host redirect was not reported: %v", got)
	}
}
