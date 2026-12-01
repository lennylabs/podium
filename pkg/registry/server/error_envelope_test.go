package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lennylabs/podium/pkg/registry/core"
)

func TestErrorEnvelopeFor_MapsCoreErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"not-found", core.ErrNotFound, "registry.not_found"},
		{"wrapped-not-found", &wrapErr{err: core.ErrNotFound}, "registry.not_found"},
		{"unavailable", core.ErrUnavailable, "registry.unavailable"},
		{"invalid-argument", core.ErrInvalidArgument, "registry.invalid_argument"},
		{"unknown", errors.New("mystery"), "registry.unknown"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := errorEnvelopeFor(context.Background(), "ops/item", c.err)
			if env == nil || env.Code != c.want {
				t.Errorf("got %+v, want code=%s", env, c.want)
			}
		})
	}
}

func TestErrorEnvelopeFor_UnavailableMarksRetryable(t *testing.T) {
	t.Parallel()
	env := errorEnvelopeFor(context.Background(), "ops/item", core.ErrUnavailable)
	if !env.Retryable {
		t.Errorf("Retryable = false; want true for ErrUnavailable")
	}
}

type wrapErr struct {
	err error
}

func (w *wrapErr) Error() string { return "wrapped: " + w.err.Error() }
func (w *wrapErr) Unwrap() error { return w.err }

// spec: SS 6.10 — codes for transient conditions report
// retryable=true; hard-cap and not-found codes report false.
func TestEnrichEnvelope_RetryableByCode(t *testing.T) {
	t.Parallel()
	cases := map[string]bool{
		"registry.unavailable":            true,
		"quota.search_qps_exceeded":       true,
		"quota.materialize_rate_exceeded": true,
		"registry.read_only":              true,
		"quota.layer_count_exceeded":      false,
		"domain.not_found":                false,
		"registry.not_found":              false,
		"registry.invalid_argument":       false,
		"auth.forbidden":                  false,
		// §6.3.4: both browser-flow codes are permanent for the request that
		// took them.
		"auth.csrf_invalid":    false,
		"auth.exchange_failed": false,
	}
	for code, want := range cases {
		e := &ErrorResponse{Code: code, Message: "x"}
		enrichEnvelope(e)
		if e.Retryable != want {
			t.Errorf("code %q: retryable=%v, want %v", code, e.Retryable, want)
		}
	}
}

// spec: SS 6.10 — auth.untrusted_runtime carries the verbatim
// remediation hint from the spec example.
func TestEnrichEnvelope_SuggestedActionSpecExample(t *testing.T) {
	t.Parallel()
	e := &ErrorResponse{Code: "auth.untrusted_runtime", Message: "untrusted"}
	enrichEnvelope(e)
	const want = "Add the runtime's signing key with 'podium admin runtime register --keys-file', then restart the registry."
	if e.SuggestedAction != want {
		t.Errorf("suggested_action = %q, want %q", e.SuggestedAction, want)
	}
}

// Spec: §6.10 — auth.token_expired and auth.untrusted_token carry the
// verbatim remediation the amended entries state. Each names both accepted
// credential locations, because the registry verifies the same token whether
// a gateway forwarded it in the configured token header or the registry
// obtained it through the §6.3.4 exchange.
func TestEnrichEnvelope_SuggestedActionCredentialLocations(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"auth.token_expired":   "Refresh the token. For 'injected-session-token' the runtime reissues it; for 'oidc-jwt' a gateway forwards a new token, and a browser session is renewed by signing in again.",
		"auth.untrusted_token": "Verify the token reaching the registry comes from the issuer and audience configured for 'oidc-jwt' (PODIUM_OAUTH_ISSUER, PODIUM_OAUTH_AUDIENCE). A gateway-forwarded token is corrected at the gateway; a browser session is re-established by signing in again.",
	}
	for code, want := range cases {
		e := &ErrorResponse{Code: code, Message: "x"}
		enrichEnvelope(e)
		if e.SuggestedAction != want {
			t.Errorf("code %q: suggested_action = %q, want %q", code, e.SuggestedAction, want)
		}
	}
}

// spec: SS 6.10 — the quota and unavailable codes all carry a
// non-empty operator remediation; an unmapped code carries none and is
// left untouched.
func TestEnrichEnvelope_SuggestedActionCoverage(t *testing.T) {
	t.Parallel()
	withHint := []string{
		"registry.unavailable",
		"quota.search_qps_exceeded",
		"quota.materialize_rate_exceeded",
		"quota.layer_count_exceeded",
		"quota.storage_exceeded",
		// §6.3.4 / §6.10: the browser-flow codes, and the two oidc-jwt codes
		// whose remediation names both accepted credential locations.
		"auth.csrf_invalid",
		"auth.exchange_failed",
		"auth.token_expired",
		"auth.untrusted_token",
	}
	for _, code := range withHint {
		e := &ErrorResponse{Code: code, Message: "x"}
		enrichEnvelope(e)
		if e.SuggestedAction == "" {
			t.Errorf("code %q: suggested_action empty, want a remediation hint", code)
		}
	}
	e := &ErrorResponse{Code: "registry.not_found", Message: "x"}
	enrichEnvelope(e)
	if e.SuggestedAction != "" || e.Retryable {
		t.Errorf("registry.not_found enriched unexpectedly: %+v", e)
	}
}

// enrichEnvelope must not downgrade a retryable flag a caller already set,
// nor overwrite a caller-supplied suggested_action.
func TestEnrichEnvelope_PreservesCallerValues(t *testing.T) {
	t.Parallel()
	e := &ErrorResponse{Code: "registry.not_found", Message: "x", Retryable: true}
	enrichEnvelope(e)
	if !e.Retryable {
		t.Error("explicit retryable=true was downgraded")
	}
	e2 := &ErrorResponse{Code: "registry.unavailable", Message: "x", SuggestedAction: "custom"}
	enrichEnvelope(e2)
	if e2.SuggestedAction != "custom" {
		t.Errorf("caller suggested_action overwritten: %q", e2.SuggestedAction)
	}
}

// spec: SS 6.10 — the batch-load per-item envelope now also
// carries the remediation hint for retryable conditions.
func TestErrorEnvelopeFor_AssignsSuggestedAction(t *testing.T) {
	t.Parallel()
	if env := errorEnvelopeFor(context.Background(), "ops/item", core.ErrUnavailable); env.SuggestedAction == "" {
		t.Errorf("ErrUnavailable envelope missing suggested_action: %+v", env)
	}
}

// spec: SS 6.10 — writeCoreError's default branch maps an
// unclassified failure to registry.unavailable, which the envelope must
// report as retryable. Before the fix this branch emitted retryable=false.
func TestWriteCoreError_DefaultBranchRetryable(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	(&Server{}).writeCoreError(rec, httptest.NewRequest(http.MethodGet, "/v1/search_artifacts", nil), errors.New("backend exploded"))
	var got ErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Code != "registry.unavailable" {
		t.Fatalf("code = %q, want registry.unavailable", got.Code)
	}
	if !got.Retryable {
		t.Errorf("retryable = false, want true for registry.unavailable")
	}
	if got.SuggestedAction == "" {
		t.Errorf("suggested_action empty, want a remediation hint")
	}
}

// spec: §13.4 — a stored-row admission refusal carries a remediation hint
// and is not retryable, on the single-load path and on each batch item.
func TestAdmissionRefusal_EnvelopeCarriesTheRepair(t *testing.T) {
	t.Parallel()
	for _, sentinel := range []error{core.ErrContentHashMismatch, core.ErrStoredSignatureMissing, core.ErrStoredSignatureInvalid} {
		code := sentinel.Error()
		t.Run(code, func(t *testing.T) {
			e := &ErrorResponse{Code: code, Message: "x"}
			enrichEnvelope(e)
			if e.Retryable || e.SuggestedAction == "" {
				t.Errorf("single-load envelope = %+v, want retryable=false and a suggested_action", e)
			}
			env := errorEnvelopeFor(context.Background(), "ops/item", &wrapErr{err: sentinel})
			if env == nil || env.Code != code || env.Retryable || env.SuggestedAction == "" {
				t.Errorf("batch envelope = %+v, want code %s, retryable=false, and a suggested_action", env, code)
			}
		})
	}
}
