package sync

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/outbound"
)

// Spec: §13.12 (Evaluation: at use), §7.4 — a connection to the registry
// that the cnsa2 profile refuses is reported as the refusal under both
// cache modes that dial: offline-first neither answers offline nor
// succeeds, and always-revalidate does not report an unreachable registry.
// The refusal stays in the error chain and names its surface. The server
// offers only the hybrid group with a cipher suite Go always picks, so the
// strict registry-client policy refuses the session at the cipher suite
// check.
func TestRun_RefusedConnectionIsNotOffline(t *testing.T) {
	t.Parallel()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	srv.TLS = &tls.Config{CurvePreferences: []tls.CurveID{tls.SecP384r1MLKEM1024}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	s, err := cryptoprofile.Parse("cnsa2", true, "")
	if err != nil {
		t.Fatal(err)
	}
	roots := srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	client := &http.Client{Transport: outbound.New(s).TransportWith(cryptoprofile.RegistryClient, outbound.TLSMaterial{RootCAs: roots})}
	for _, mode := range []string{"offline-first", "always-revalidate"} {
		res, err := Run(Options{RegistryPath: srv.URL, Delivery: neverDelivery, Target: t.TempDir(), AdapterID: "none", HTTPClient: client, CacheMode: mode})
		if res != nil && res.Offline {
			t.Errorf("%s: a refused connection answered offline", mode)
		}
		r, ok := outbound.AsRefusal(err)
		if !ok || r.Surface != cryptoprofile.RegistryClient {
			t.Errorf("%s: err = %v, want the registry-client refusal in the chain", mode, err)
			continue
		}
		if errors.Is(err, ErrRegistryUnreachable) || !strings.Contains(err.Error(), cryptoprofile.CodeMaterializeViolation+": ") || !strings.Contains(err.Error(), "registry-client surface") {
			t.Errorf("%s: err = %v, want materialize.crypto_profile_violation naming the surface", mode, err)
		}
	}
}

// Spec: §13.12 (Evaluation: at use), §6.10 — an attestation bundle fetch
// whose connection the cnsa2 profile refuses drops the record with
// materialize.crypto_profile_violation and details.surface, rather than
// network.registry_unreachable.
func TestRefusalDrop_RefusedBundleFetch(t *testing.T) {
	t.Parallel()
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.TLS = &tls.Config{CurvePreferences: []tls.CurveID{tls.SecP384r1MLKEM1024}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	s, err := cryptoprofile.Parse("cnsa2", true, "")
	if err != nil {
		t.Fatal(err)
	}
	roots := srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	src := attest.HTTPBundleSource{BaseURL: srv.URL, Client: &http.Client{
		Transport: outbound.New(s).TransportWith(cryptoprofile.RegistryClient, outbound.TLSMaterial{RootCAs: roots})}}
	_, err = src.Bundle(context.Background(), "sha256:00")
	d := refusalDrop("finance/pay", err)
	if d.Code != cryptoprofile.CodeMaterializeViolation || d.Details["surface"] != string(cryptoprofile.RegistryClient) {
		t.Fatalf("drop = %+v, want materialize.crypto_profile_violation with the registry-client surface", d)
	}
}
