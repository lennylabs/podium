package identity_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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

// Spec: §6.10 (auth.token_expired), §7.4 — a 4xx answer of the identity
// provider to the device authorization, the token poll, or the refresh is a
// *RefusalError; a 5xx answer is not, because it reports an unavailable
// identity provider rather than a refusal.
func TestDeviceCodeFlow_RefusalError(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		status int
		body   string
		refuse bool
	}{
		{http.StatusBadRequest, `{"error":"invalid_client"}`, true},
		{http.StatusUnauthorized, `not json`, true},
		{http.StatusServiceUnavailable, `{"error":"temporarily_unavailable"}`, false},
		{http.StatusBadGateway, `not json`, false},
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
			var refusal *identity.RefusalError
			if got := errors.As(err, &refusal); got != c.refuse {
				t.Errorf("%d %s %s: refusal = %v (%v), want %v", c.status, c.body, name, got, err, c.refuse)
			}
			if c.refuse && refusal.Status != c.status {
				t.Errorf("%d %s: Status = %d", c.status, name, refusal.Status)
			}
		}
	}
}
