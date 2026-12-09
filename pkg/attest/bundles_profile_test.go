package attest_test

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/outbound"
)

// refusingBundleSource returns a bundle source whose client the cnsa2
// profile refuses at its server: the server negotiates a cipher suite the
// registry-client surface refuses.
func refusingBundleSource(t *testing.T) attest.HTTPBundleSource {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.TLS = &tls.Config{CurvePreferences: []tls.CurveID{tls.SecP384r1MLKEM1024}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	s, err := cryptoprofile.Parse("cnsa2", true, "")
	if err != nil {
		t.Fatal(err)
	}
	roots := srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	client := &http.Client{Transport: outbound.New(s).TransportWith(cryptoprofile.RegistryClient, outbound.TLSMaterial{RootCAs: roots})}
	return attest.HTTPBundleSource{BaseURL: srv.URL, Client: client}
}

// Spec: §13.12 (Evaluation: at use), §6.10 — a bundle fetch whose
// connection the cnsa2 profile refuses fails with
// materialize.crypto_profile_violation and the refusal's surface rather
// than network.registry_unreachable, and the check reports that failure.
func TestHTTPBundleSource_RefusedConnection(t *testing.T) {
	t.Parallel()
	src := refusingBundleSource(t)
	_, err := src.Bundle(context.Background(), "sha256:00")
	wantFailure(t, err, cryptoprofile.CodeMaterializeViolation, "")
	f, _ := attest.FailureOf(err)
	if f.Details()["surface"] != string(cryptoprofile.RegistryClient) {
		t.Fatalf("details = %v, want the registry-client surface", f.Details())
	}
	if surface, ok := cryptoprofile.UseSurface(err); !ok || surface != cryptoprofile.RegistryClient {
		t.Fatalf("the refusal is not in the chain: %v", err)
	}

	fx := newConsumerFixture(t)
	c := fx.checker(t, requireRule("require", "finance/**"))
	fx.setReferences(t, fx.bundle)
	_, err = fx.verify(&attest.Checker{Policy: c.Policy, Bundles: src}, "finance/pay", "")
	wantFailure(t, err, cryptoprofile.CodeMaterializeViolation, "")
}
