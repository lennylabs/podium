package identity_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/identity"
)

func TestInitiate_MissingURLErrors(t *testing.T) {
	t.Parallel()
	_, err := (identity.DeviceCodeFlow{}).Initiate(context.Background())
	if err == nil || !strings.Contains(err.Error(), "DeviceAuthURL") {
		t.Errorf("err = %v", err)
	}
}

func TestInitiate_HTTPErrorBubblesUp(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"server_error"}`))
	}))
	defer srv.Close()
	flow := identity.DeviceCodeFlow{
		DeviceAuthURL: srv.URL,
		ClientID:      "x",
		Client:        srv.Client(),
	}
	_, err := flow.Initiate(context.Background())
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Errorf("err = %v", err)
	}
}

func TestInitiate_MalformedResponseErrors(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Missing device_code field
		_, _ = w.Write([]byte(`{"verification_uri":"https://x"}`))
	}))
	defer srv.Close()
	flow := identity.DeviceCodeFlow{
		DeviceAuthURL: srv.URL,
		ClientID:      "x",
		Client:        srv.Client(),
	}
	_, err := flow.Initiate(context.Background())
	if err == nil {
		t.Errorf("expected error for malformed response")
	}
}

func TestPollOnce_MissingTokenURLErrors(t *testing.T) {
	t.Parallel()
	_, err := (identity.DeviceCodeFlow{}).PollOnce(context.Background(),
		&identity.DeviceAuth{DeviceCode: "x"})
	if err == nil || !strings.Contains(err.Error(), "TokenURL") {
		t.Errorf("err = %v", err)
	}
}

func TestPollOnce_AccessDenied(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"access_denied"}`))
	}))
	defer srv.Close()
	flow := identity.DeviceCodeFlow{
		TokenURL: srv.URL,
		ClientID: "x",
		Client:   srv.Client(),
	}
	_, err := flow.PollOnce(context.Background(), &identity.DeviceAuth{DeviceCode: "dc"})
	if err == nil {
		t.Errorf("expected error")
	}
}

func TestPollOnce_AuthorizationPending(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"authorization_pending"}`))
	}))
	defer srv.Close()
	flow := identity.DeviceCodeFlow{
		TokenURL: srv.URL,
		ClientID: "x",
		Client:   srv.Client(),
	}
	_, err := flow.PollOnce(context.Background(), &identity.DeviceAuth{DeviceCode: "dc"})
	if err == nil {
		t.Errorf("expected error")
	}
}

func TestPollOnce_HappyPath(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"xyz","token_type":"Bearer","expires_in":3600}`))
	}))
	defer srv.Close()
	flow := identity.DeviceCodeFlow{
		TokenURL:     srv.URL,
		ClientID:     "x",
		ClientSecret: "s",
		Client:       srv.Client(),
	}
	tokens, err := flow.PollOnce(context.Background(), &identity.DeviceAuth{DeviceCode: "dc"})
	if err != nil {
		t.Fatalf("PollOnce: %v", err)
	}
	if tokens.AccessToken != "xyz" {
		t.Errorf("AccessToken = %q", tokens.AccessToken)
	}
}

func TestPollOnce_MissingAccessTokenInOKResponse(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"token_type":"Bearer"}`))
	}))
	defer srv.Close()
	flow := identity.DeviceCodeFlow{
		TokenURL: srv.URL,
		Client:   srv.Client(),
	}
	_, err := flow.PollOnce(context.Background(), &identity.DeviceAuth{DeviceCode: "dc"})
	if err == nil || !strings.Contains(err.Error(), "missing access_token") {
		t.Errorf("err = %v", err)
	}
}

// Spec: §6.10 (auth.token_expired), §7.4 — an answer of the identity provider
// to the device authorization, the token poll, or the refresh is a refusal
// only when it is an OAuth error object whose code refuses. A 429, a 408, a
// 5xx, temporarily_unavailable or server_error at any status, and a 4xx whose
// body holds no OAuth error object, such as a proxy's page, are an
// unavailable identity provider.
func TestDeviceCodeFlow_AnswerClassification(t *testing.T) {
	t.Parallel()
	refused := func(err error) bool {
		var r *identity.RefusalError
		return errors.As(err, &r) || errors.Is(err, identity.ErrAccessDenied) || errors.Is(err, identity.ErrExpiredToken)
	}
	unavailable := func(err error) bool {
		var u *identity.UnavailableError
		return errors.As(err, &u)
	}
	oauth := func(code string) string { return `{"error":"` + code + `","error_description":"d"}` }
	for _, c := range []struct {
		status int
		body   string
		refuse bool
	}{
		{http.StatusBadRequest, oauth("access_denied"), true},
		{http.StatusBadRequest, oauth("expired_token"), true},
		{http.StatusBadRequest, oauth("invalid_grant"), true},
		{http.StatusUnauthorized, oauth("invalid_client"), true},
		{http.StatusBadRequest, oauth("unauthorized_client"), true},
		{http.StatusBadRequest, oauth("invalid_request"), true},
		{http.StatusBadRequest, oauth("invalid_scope"), true},
		{http.StatusBadRequest, oauth("unsupported_grant_type"), true},
		{http.StatusBadRequest, oauth("some_other_code"), true},
		{http.StatusTooManyRequests, oauth("rate_limited"), false},
		{http.StatusTooManyRequests, "slow down", false},
		{http.StatusRequestTimeout, "", false},
		{http.StatusProxyAuthRequired, "<html>proxy</html>", false},
		{http.StatusForbidden, "<html>blocked</html>", false},
		{http.StatusNotFound, "<html>not found</html>", false},
		{http.StatusBadRequest, oauth("temporarily_unavailable"), false},
		{http.StatusUnauthorized, oauth("server_error"), false},
		{http.StatusBadRequest, "", false},
		{http.StatusUnauthorized, "not json", false},
		{http.StatusServiceUnavailable, oauth("temporarily_unavailable"), false},
		{http.StatusInternalServerError, "", false},
		{http.StatusBadGateway, oauth("invalid_client"), false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(c.body))
		}))
		flow := identity.DeviceCodeFlow{DeviceAuthURL: srv.URL, TokenURL: srv.URL, ClientID: "x", Client: srv.Client()}
		_, ierr := flow.Initiate(context.Background())
		_, perr := flow.PollOnce(context.Background(), &identity.DeviceAuth{DeviceCode: "DC"})
		_, rerr := flow.Refresh(context.Background(), "RT")
		srv.Close()
		for name, err := range map[string]error{"initiate": ierr, "poll": perr, "refresh": rerr} {
			if got := refused(err); got != c.refuse {
				t.Errorf("%d %q %s: refused = %v (%v), want %v", c.status, c.body, name, got, err, c.refuse)
			}
			if got := unavailable(err); got == c.refuse {
				t.Errorf("%d %q %s: unavailable = %v (%v), want %v", c.status, c.body, name, got, err, !c.refuse)
			}
		}
	}
}

// pollIdP answers the token endpoint with the answers in turn, repeating the
// last one, and returns the number of polls it served. served, when not nil,
// runs after each answer with the number served so far.
func pollIdP(t *testing.T, served func(int32), answers ...[2]string) (string, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		count := n.Add(1)
		i := int(count) - 1
		if i >= len(answers) {
			i = len(answers) - 1
		}
		status, _ := strconv.Atoi(answers[i][0])
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answers[i][1]))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		if served != nil {
			served(count)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &n
}

// Spec: §6.10, §7.4 — Poll polls again through an unavailable answer, so a
// 5xx between pending answers does not end the sign-in, and a deadline is a
// PollDeadlineError that unwraps to the context's error and names the last
// poll's outcome.
func TestPoll_RetriesUnavailableAndNamesTheLastOutcome(t *testing.T) {
	t.Parallel()
	pending := [2]string{"400", `{"error":"authorization_pending"}`}
	down := [2]string{"503", `{"error":"temporarily_unavailable"}`}
	token := [2]string{"200", `{"access_token":"AT"}`}
	auth := &identity.DeviceAuth{DeviceCode: "DC", Interval: 10 * time.Millisecond}

	url, n := pollIdP(t, nil, pending, down, [2]string{"500", ""}, token)
	tokens, err := identity.DeviceCodeFlow{TokenURL: url}.Poll(context.Background(), auth)
	if err != nil || tokens.AccessToken != "AT" || n.Load() != 4 {
		t.Fatalf("Poll = %v, %v after %d polls; want the token after 4", tokens, err, n.Load())
	}
	for name, last := range map[string][2]string{"pending": pending, "down": down} {
		// The context ends once the identity provider has answered two polls,
		// so the outcome of the last one is known however slow the machine.
		ctx, cancel := context.WithCancel(context.Background())
		url, _ := pollIdP(t, func(n int32) {
			if n == 2 {
				cancel()
			}
		}, last)
		_, err := identity.DeviceCodeFlow{TokenURL: url}.Poll(ctx, auth)
		cancel()
		var deadline *identity.PollDeadlineError
		if !errors.As(err, &deadline) || !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "last poll") {
			t.Fatalf("%s: Poll = %v, want a PollDeadlineError", name, err)
		}
		var unavailable *identity.UnavailableError
		if gotPending := errors.Is(deadline.Last, identity.ErrAuthorizationPending); gotPending != (name == "pending") || errors.As(deadline.Last, &unavailable) == (name == "pending") {
			t.Errorf("%s: last outcome = %v", name, deadline.Last)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// A context that ends before any poll completes names no last outcome.
	if _, err := (identity.DeviceCodeFlow{TokenURL: "http://127.0.0.1:1"}).Poll(ctx, auth); !errors.Is(err, context.Canceled) || err.Error() != context.Canceled.Error() {
		t.Errorf("Poll under a canceled context = %v", err)
	}
}
