package identity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/outbound"
)

// DeviceCodeFlow implements the OAuth 2.0 Device Authorization Grant
// (RFC 8628), which §6.3 oauth-device-code prescribes for developer
// hosts that cannot complete a normal browser redirect flow.
//
// Surfaces:
//
//	flow := DeviceCodeFlow{
//	    DeviceAuthURL:    "https://idp.example.com/oauth2/device",
//	    TokenURL:         "https://idp.example.com/oauth2/token",
//	    ClientID:         "podium-cli",
//	    Scopes:           []string{"openid", "profile", "groups"},
//	    Audience:         "https://podium.example.com",
//	}
//	auth, err := flow.Initiate(ctx)            // shows code + URL
//	tokens, err := flow.Poll(ctx, auth)        // blocks until completion
//
// The flow is callable by both the CLI (which prints to stderr) and
// the MCP server (which surfaces via MCP elicitation).
type DeviceCodeFlow struct {
	// DeviceAuthURL is the IdP's device authorization endpoint
	// (RFC 8628 §3.1).
	DeviceAuthURL string
	// TokenURL is the IdP's token endpoint (RFC 8628 §3.4).
	TokenURL string
	// ClientID identifies the Podium CLI / MCP client to the IdP.
	ClientID string
	// ClientSecret is optional; some IdPs require it for device-code
	// clients (most do not).
	ClientSecret string
	// Scopes requested in the initial device authorization.
	Scopes []string
	// Audience optionally pins the resulting access token's `aud`
	// claim to a specific resource server.
	Audience string
	// Client is the HTTP client; defaults to http.DefaultClient.
	Client *http.Client
}

// DeviceAuth captures the IdP's response to the initial device
// authorization request (RFC 8628 §3.2).
type DeviceAuth struct {
	DeviceCode      string
	UserCode        string
	VerificationURL string
	// VerificationURLComplete includes the user_code so the user only
	// needs to click; not every IdP returns this.
	VerificationURLComplete string
	ExpiresIn               time.Duration
	Interval                time.Duration
}

// Tokens carries the IdP's eventual response (RFC 6749 §5.1) once
// the user completes the flow.
type Tokens struct {
	AccessToken  string
	RefreshToken string
	TokenType    string
	ExpiresIn    time.Duration
	IDToken      string
}

// Errors returned by the flow.
var (
	// ErrAuthorizationPending matches the IdP's standard
	// "authorization_pending" response. Maps to
	// auth.device_code_pending in §6.10. Callers retain the
	// DeviceAuth and continue polling.
	ErrAuthorizationPending = errors.New("device-code: authorization_pending")
	// ErrSlowDown signals the IdP requested a slower polling cadence.
	// Callers add 5s to their interval (RFC 8628 §3.5).
	ErrSlowDown = errors.New("device-code: slow_down")
	// ErrAccessDenied signals the user denied the request.
	ErrAccessDenied = errors.New("device-code: access_denied")
	// ErrExpiredToken signals the device_code expired before the user
	// completed the flow.
	ErrExpiredToken = errors.New("device-code: expired_token")
)

// RefusalError is an answer of the identity provider that it will not issue
// a credential: an OAuth error object (RFC 6749 §5.2, RFC 8628 §3.5) whose
// code refuses the request, such as invalid_client, invalid_grant, or
// access_denied. classifyAnswer decides which answers are refusals.
type RefusalError struct {
	// Status is the HTTP status of the answer.
	Status int
	// Code is the OAuth error code of the answer.
	Code string
	msg  string
}

func (e *RefusalError) Error() string { return e.msg }

// UnavailableError is an answer of the identity provider that issued no
// token without refusing: a 5xx, a 408 or 429, an OAuth temporarily_unavailable
// or server_error code, or a 4xx without an OAuth error object, such as a
// proxy's HTML page. The identity provider may issue the credential later, so
// a caller treats it as an unavailable identity provider (§6.10, §7.4), and
// Poll keeps polling through it.
type UnavailableError struct {
	// Status is the HTTP status of the answer.
	Status int
	// Code is the OAuth error code of the answer, empty when the body holds
	// no OAuth error object.
	Code string
	msg  string
}

func (e *UnavailableError) Error() string { return e.msg }

// classifyAnswer is the error of a non-200 identity-provider answer with
// status whose body held the OAuth error code (empty when the body is no
// OAuth error object). A code that refuses, at any 4xx status other than 408
// and 429, is a *RefusalError. temporarily_unavailable and server_error at
// any status, a 408, a 429, a 5xx, and a 4xx without an OAuth error object
// are an *UnavailableError.
//
// Spec: §6.10 (auth.token_expired), §7.4
func classifyAnswer(status int, code, msg string) error {
	switch {
	case code == "temporarily_unavailable" || code == "server_error",
		status == http.StatusRequestTimeout || status == http.StatusTooManyRequests,
		status >= 500, status < 400, code == "":
		return &UnavailableError{Status: status, Code: code, msg: msg}
	}
	return &RefusalError{Status: status, Code: code, msg: msg}
}

// readEnvelope decodes an OAuth error object from body, returning a zero
// envelope when the body holds none.
func readEnvelope(body io.Reader) errorEnvelope {
	var envelope errorEnvelope
	if err := json.NewDecoder(io.LimitReader(body, 64<<10)).Decode(&envelope); err != nil {
		return errorEnvelope{}
	}
	return envelope
}

// Initiate POSTs to the device authorization endpoint and returns the
// DeviceAuth payload. The caller surfaces VerificationURL and UserCode
// to the user.
func (f DeviceCodeFlow) Initiate(ctx context.Context) (*DeviceAuth, error) {
	if f.DeviceAuthURL == "" {
		return nil, errors.New("device-code: DeviceAuthURL is required")
	}
	form := url.Values{}
	form.Set("client_id", f.ClientID)
	if len(f.Scopes) > 0 {
		form.Set("scope", strings.Join(f.Scopes, " "))
	}
	if f.Audience != "" {
		form.Set("audience", f.Audience)
	}
	req, err := http.NewRequestWithContext(ctx, "POST", f.DeviceAuthURL,
		strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := f.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		envelope := readEnvelope(resp.Body)
		return nil, classifyAnswer(resp.StatusCode, envelope.Error, fmt.Sprintf("device-code initiate: HTTP %d: %s",
			resp.StatusCode, envelope.Error))
	}
	var raw struct {
		DeviceCode              string `json:"device_code"`
		UserCode                string `json:"user_code"`
		VerificationURI         string `json:"verification_uri"`
		VerificationURIComplete string `json:"verification_uri_complete"`
		ExpiresIn               int    `json:"expires_in"`
		Interval                int    `json:"interval"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, err
	}
	if raw.DeviceCode == "" || raw.VerificationURI == "" {
		return nil, errors.New("device-code: malformed device_authorization response")
	}
	interval := time.Duration(raw.Interval) * time.Second
	if interval == 0 {
		interval = 5 * time.Second // RFC 8628 §3.2 default.
	}
	return &DeviceAuth{
		DeviceCode:              raw.DeviceCode,
		UserCode:                raw.UserCode,
		VerificationURL:         raw.VerificationURI,
		VerificationURLComplete: raw.VerificationURIComplete,
		ExpiresIn:               time.Duration(raw.ExpiresIn) * time.Second,
		Interval:                interval,
	}, nil
}

// PollOnce makes one token-endpoint request and returns Tokens or one
// of the ErrAuthorizationPending / ErrSlowDown / ErrAccessDenied /
// ErrExpiredToken sentinels.
func (f DeviceCodeFlow) PollOnce(ctx context.Context, auth *DeviceAuth) (*Tokens, error) {
	if f.TokenURL == "" {
		return nil, errors.New("device-code: TokenURL is required")
	}
	form := url.Values{}
	form.Set("grant_type", "urn:ietf:params:oauth:grant-type:device_code")
	form.Set("device_code", auth.DeviceCode)
	form.Set("client_id", f.ClientID)
	if f.ClientSecret != "" {
		form.Set("client_secret", f.ClientSecret)
	}
	req, err := http.NewRequestWithContext(ctx, "POST", f.TokenURL,
		strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := f.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusOK {
		var raw struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
			TokenType    string `json:"token_type"`
			ExpiresIn    int    `json:"expires_in"`
			IDToken      string `json:"id_token"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
			return nil, err
		}
		if raw.AccessToken == "" {
			return nil, errors.New("device-code: token response missing access_token")
		}
		return &Tokens{
			AccessToken:  raw.AccessToken,
			RefreshToken: raw.RefreshToken,
			TokenType:    raw.TokenType,
			ExpiresIn:    time.Duration(raw.ExpiresIn) * time.Second,
			IDToken:      raw.IDToken,
		}, nil
	}

	envelope := readEnvelope(resp.Body)
	switch envelope.Error {
	case "":
		return nil, classifyAnswer(resp.StatusCode, "", fmt.Sprintf("device-code token: HTTP %d", resp.StatusCode))
	case "authorization_pending":
		return nil, ErrAuthorizationPending
	case "slow_down":
		return nil, ErrSlowDown
	case "access_denied":
		return nil, ErrAccessDenied
	case "expired_token":
		return nil, ErrExpiredToken
	default:
		return nil, classifyAnswer(resp.StatusCode, envelope.Error, fmt.Sprintf("device-code token: %s — %s", envelope.Error, envelope.Description))
	}
}

// Refresh exchanges a refresh_token for a fresh access_token via
// RFC 6749 §6. The IdP may rotate the refresh token (some always
// do, some never do); the returned Tokens.RefreshToken carries the
// new value when present, otherwise the caller keeps the old one.
//
// Returns ErrAccessDenied when the IdP rejects the refresh
// (revoked, expired) so callers know to drop the cached token and
// drive the user through Initiate again.
func (f DeviceCodeFlow) Refresh(ctx context.Context, refreshToken string) (*Tokens, error) {
	if f.TokenURL == "" {
		return nil, errors.New("device-code: TokenURL is required")
	}
	if refreshToken == "" {
		return nil, errors.New("device-code: refresh_token is required")
	}
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", refreshToken)
	form.Set("client_id", f.ClientID)
	if f.ClientSecret != "" {
		form.Set("client_secret", f.ClientSecret)
	}
	req, err := http.NewRequestWithContext(ctx, "POST", f.TokenURL,
		strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := f.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusOK {
		var raw struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
			TokenType    string `json:"token_type"`
			ExpiresIn    int    `json:"expires_in"`
			IDToken      string `json:"id_token"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
			return nil, err
		}
		if raw.AccessToken == "" {
			return nil, errors.New("device-code: refresh response missing access_token")
		}
		// Carry the prior refresh token through when the IdP did
		// not rotate it.
		newRefresh := raw.RefreshToken
		if newRefresh == "" {
			newRefresh = refreshToken
		}
		return &Tokens{
			AccessToken:  raw.AccessToken,
			RefreshToken: newRefresh,
			TokenType:    raw.TokenType,
			ExpiresIn:    time.Duration(raw.ExpiresIn) * time.Second,
			IDToken:      raw.IDToken,
		}, nil
	}

	envelope := readEnvelope(resp.Body)
	err = classifyAnswer(resp.StatusCode, envelope.Error, fmt.Sprintf("device-code refresh: %s — %s", envelope.Error, envelope.Description))
	if envelope.Error == "" {
		err = classifyAnswer(resp.StatusCode, "", fmt.Sprintf("device-code refresh: HTTP %d", resp.StatusCode))
	}
	var refusal *RefusalError
	if errors.As(err, &refusal) && (envelope.Error == "invalid_grant" || envelope.Error == "access_denied") {
		return nil, ErrAccessDenied
	}
	return nil, err
}

// PollDeadlineError is Poll's failure when its context ends before the user
// completes the flow. Last is the outcome of the last poll, nil when none
// completed: ErrAuthorizationPending or ErrSlowDown when the identity
// provider was waiting for the user, so the device code expired unapproved,
// and a transport error or an *UnavailableError when it was not answering.
// It unwraps to the context's error.
type PollDeadlineError struct {
	Err  error
	Last error
}

func (e *PollDeadlineError) Error() string {
	if e.Last == nil {
		return e.Err.Error()
	}
	return fmt.Sprintf("%v (last poll: %v)", e.Err, e.Last)
}

func (e *PollDeadlineError) Unwrap() error { return e.Err }

// Poll keeps requesting the token endpoint until the user completes
// the flow, the device code expires, the user denies, or ctx is
// canceled. Honors slow_down by adding 5s to the polling interval per
// RFC 8628 §3.5, and polls again after the interval through an
// *UnavailableError answer, such as a 5xx, so a passing outage of the
// identity provider does not end the user's sign-in. A context that ends
// first is a *PollDeadlineError.
func (f DeviceCodeFlow) Poll(ctx context.Context, auth *DeviceAuth) (*Tokens, error) {
	interval := auth.Interval
	var last error
	for {
		tokens, err := f.PollOnce(ctx, auth)
		if err == nil {
			return tokens, nil
		}
		var unavailable *UnavailableError
		switch {
		case errors.Is(err, ErrAuthorizationPending), errors.As(err, &unavailable):
			// Wait the prescribed interval and retry.
		case errors.Is(err, ErrSlowDown):
			interval += 5 * time.Second
		case ctx.Err() != nil:
			// The request itself ran into the deadline.
			return nil, &PollDeadlineError{Err: ctx.Err(), Last: last}
		default:
			return nil, err
		}
		last = err
		select {
		case <-ctx.Done():
			return nil, &PollDeadlineError{Err: ctx.Err(), Last: last}
		case <-time.After(interval):
		}
	}
}

func (f DeviceCodeFlow) client() *http.Client {
	if f.Client != nil {
		return f.Client
	}
	return outbound.Default().Client(cryptoprofile.Identity)
}

// errorEnvelope matches the OAuth 2.0 error response (RFC 6749 §5.2).
type errorEnvelope struct {
	Error       string `json:"error"`
	Description string `json:"error_description,omitempty"`
	URI         string `json:"error_uri,omitempty"`
}
