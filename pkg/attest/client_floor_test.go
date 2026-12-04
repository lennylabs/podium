package attest_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/clientfloor"
)

// floorRefusalBody is a §7.2.3 refusal envelope.
const floorRefusalBody = `{"code":"registry.client_version_unsupported","message":"Update podium-mcp.\u001b[0m","details":{"client":"mcp","version":"0.7.0","minimum":"0.8.0"},"retryable":false,"suggested_action":"Update the client to version 0.8.0 or later."}`

// Spec: §7.2.3 — a bundle fetch the client version floor refuses returns the
// refusal, with the rendered message and the details, rather than an
// attestation failure; any other 400 stays invalid with the constraint fetch.
func TestHTTPBundleSource_ClientFloorRefusal(t *testing.T) {
	t.Parallel()
	body := floorRefusalBody
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(ts.Close)
	src := attest.HTTPBundleSource{BaseURL: ts.URL}
	_, err := src.Bundle(context.Background(), "sha256:x")
	var ref *clientfloor.RefusalError
	if !errors.As(err, &ref) {
		t.Fatalf("err = %v (%T), want a *clientfloor.RefusalError", err, err)
	}
	if ref.Message != "Update podium-mcp.[0m" || ref.Details["minimum"] != "0.8.0" {
		t.Errorf("refusal = %+v", ref)
	}
	if _, ok := attest.FailureOf(err); ok {
		t.Error("the refusal is also an attestation failure")
	}
	body = `{"code":"registry.invalid_argument","message":"x"}`
	_, err = src.Bundle(context.Background(), "sha256:x")
	if f, ok := attest.FailureOf(err); !ok || f.Code != attest.CodeAttestationInvalid {
		t.Errorf("another 400 = %v, want materialize.attestation_invalid", err)
	}
}

// Spec: §7.2.3, §4.7.11 — a refused bundle fetch ends the check with the
// refusal under warn and under require: it is neither an attestation code
// nor a warning.
func TestChecker_ClientFloorRefusalUnderEveryMode(t *testing.T) {
	t.Parallel()
	f := newConsumerFixture(t)
	b := f.sign(t, "finance/pay@2.0.0", f.digest)
	f.setReferences(t, b)
	refusal := &clientfloor.RefusalError{ClientRefusal: clientfloor.ClientRefusal{Message: "Update podium-mcp."}}
	for _, mode := range []string{"warn", "require"} {
		c := f.checker(t, requireRule(mode, "finance/**"))
		c.Bundles = &mapSource{err: refusal}
		res, err := f.verify(c, "finance/pay", "")
		var ref *clientfloor.RefusalError
		if !errors.As(err, &ref) {
			t.Errorf("%s: err = %v (%T), want the refusal", mode, err, err)
		}
		if len(res.Warnings) != 0 {
			t.Errorf("%s: warnings = %v", mode, res.Warnings)
		}
	}
}
