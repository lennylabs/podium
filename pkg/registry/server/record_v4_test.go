package server_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/version"
)

// genSigner returns a registry delivery signer of alg under the delivery
// context, as the registry builds it from its key file.
func genSigner(t *testing.T, alg sign.Algorithm) sign.RegistryManagedKey {
	t.Helper()
	priv, err := sign.GenerateKey(alg)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	return sign.RegistryManagedKey{PrivateKey: priv, Context: sign.ContextDelivery}
}

// loadWith sends a load_artifact GET for team/plain with the given header
// field lines of X-Podium-Delivery-Record and returns the parsed response,
// its raw body, and its entity tag.
func loadWith(t *testing.T, url string, lines ...string) (version.Served, []byte, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url+"/v1/load_artifact?id=team/plain", nil)
	for _, l := range lines {
		req.Header.Add(server.DeliveryRecordHeader, l)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	served, err := version.ParseLoadResponse(raw)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("lines %q: %d %s (%v)", lines, resp.StatusCode, raw, err)
	}
	return served, raw, resp.Header.Get("ETag")
}

// Spec: §4.7.10 (Record version negotiation, Delivery signature envelope),
// §7.2 (Delivery record version) — a registry whose signing key is ML-DSA-87
// serves version 4 to every request, whatever version it names and in
// whatever form, a request that names none and a reserved list form
// included. The record frames the layer and the content digest, the
// delivery hash is the version 4 SHA-384 digest, and the delivery signature
// is an ML-DSA-87 signature under podium/delivery/v1 that only the ML-DSA-87
// key verifies.
func TestLoadArtifact_MLDSA87RegistryServesVersion4(t *testing.T) {
	t.Parallel()
	signer := genSigner(t, sign.AlgorithmMLDSA87)
	ts := deliveryServer(t, signer)
	pub := signer.PrivateKey.Public()
	for _, lines := range [][]string{{"4"}, {"3"}, {"2"}, {"03"}, {"2147483648"}, nil, {"3", "4"}} {
		served, raw, _ := loadWith(t, ts.URL, lines...)
		rec := served.Record
		if rec.RecordVersion != version.DeliveryRecordV4 {
			t.Fatalf("lines %q: record version %d, body %s", lines, rec.RecordVersion, raw)
		}
		if rec.ContentDigest == "" || version.DeliveryHash(rec) != served.Hash || !strings.HasPrefix(served.Hash, "sha384:") {
			t.Errorf("lines %q: content digest %q, hash %q", lines, rec.ContentDigest, served.Hash)
		}
		check := sign.DeliveryCheck{Policy: sign.PolicyAlways, Verifier: sign.RegistryManagedKey{Trusted: []sign.PublicKey{pub}, Context: sign.ContextDelivery}}
		if err := check.Verify(context.Background(), rec, served.Hash, served.Signature); err != nil {
			t.Errorf("lines %q: version 4 record does not verify: %v", lines, err)
		}
		// The envelope is bound to the delivery context.
		artifactCtx := sign.RegistryManagedKey{Trusted: []sign.PublicKey{pub}, Context: sign.ContextArtifact}
		if err := artifactCtx.Verify(context.Background(), served.Hash, served.Signature); err == nil {
			t.Errorf("lines %q: the delivery signature verifies under the artifact context", lines)
		}
	}
	// Spec: §7.6.2 — every batch entry carries version 4 as well, whatever
	// the body member holds.
	for _, body := range []string{`{"ids":["team/plain"]}`, `{"ids":["team/plain"],"delivery_record":3}`, `{"ids":["team/plain"],"delivery_record":"4"}`} {
		resp, err := http.Post(ts.URL+"/v1/artifacts:batchLoad", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		entries, err := version.ParseBatchResponse(raw)
		if err != nil || len(entries) != 1 || entries[0].Err != nil {
			t.Fatalf("batch %s: %v %v", body, err, entries)
		}
		if got := entries[0].Served.Record.RecordVersion; got != version.DeliveryRecordV4 {
			t.Errorf("batch %s: record version %d, want 4", body, got)
		}
	}
}

// Spec: §4.7.10 (Record version negotiation), §7.2 (Delivery record version)
// — a registry with an Ed25519 signing key, and one with no delivery signer
// (signing mode none), serve version 3 to every request, whatever version it
// names and in whatever form, a request that names none and a reserved list
// form included, and every batch entry carries version 3 whatever the body
// member holds. Every response and entry carries the delivery_record member.
func TestLoadArtifact_Ed25519AndUnsignedRegistriesServeVersion3(t *testing.T) {
	t.Parallel()
	for name, signer := range map[string]sign.Provider{
		"Ed25519": genSigner(t, sign.AlgorithmEd25519),
		"none":    nil,
	} {
		ts := deliveryServer(t, signer)
		for _, lines := range [][]string{{"3"}, {"4"}, {"2147483647"}, {"2"}, {"03"}, {"+4"}, {"4.0"}, {"2147483648"}, {"3", "4"}, {"3", "3"}, nil} {
			served, raw, _ := loadWith(t, ts.URL, lines...)
			if served.Record.RecordVersion != version.DeliveryRecordV3 || !strings.Contains(string(raw), `"delivery_record": 3`) {
				t.Errorf("%s: lines %q received version %d: %s", name, lines, served.Record.RecordVersion, raw)
			}
			if version.DeliveryHash(served.Record) != served.Hash {
				t.Errorf("%s: lines %q: delivery hash does not reproduce", name, lines)
			}
			if signer == nil && served.Signature != "" {
				t.Errorf("%s: served a delivery signature", name)
			}
		}
		for _, member := range []string{``, `,"delivery_record":3`, `,"delivery_record":4`, `,"delivery_record":4.0`, `,"delivery_record":2`,
			`,"delivery_record":3.5`, `,"delivery_record":2147483648`, `,"delivery_record":"4"`} {
			body := `{"ids":["team/plain"]` + member + `}`
			resp, err := http.Post(ts.URL+"/v1/artifacts:batchLoad", "application/json", strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			entries, err := version.ParseBatchResponse(raw)
			if err != nil || len(entries) != 1 || entries[0].Err != nil || entries[0].Served.Record.RecordVersion != version.DeliveryRecordV3 {
				t.Errorf("%s: batch %s: %v %v %s", name, body, err, entries, raw)
			}
		}
	}
}

// Spec: §7.2 (Response caching), §6.5 — the entity tag covers the served
// record version: the tag a registry with an Ed25519 key publishes for a
// version 3 response of a copy differs from the tag the same copy carries
// from an ML-DSA-87 registry, so a revalidation that sends the version 3 tag
// receives the full version 4 response rather than 304.
func TestLoadArtifact_EntityTagCoversTheServedVersion(t *testing.T) {
	t.Parallel()
	dir := deliveryTree(t)
	newServer := func(signer sign.Provider) string {
		srv, err := server.NewFromFilesystem(dir, server.WithDeliverySigner(signer))
		if err != nil {
			t.Fatal(err)
		}
		ts := httptest.NewServer(srv.Handler())
		t.Cleanup(ts.Close)
		return ts.URL
	}
	edURL := newServer(genSigner(t, sign.AlgorithmEd25519))
	mlURL := newServer(genSigner(t, sign.AlgorithmMLDSA87))
	_, _, tag3 := loadWith(t, edURL, version.DeliveryRecordHeaderValue())
	_, _, tag4 := loadWith(t, mlURL, version.DeliveryRecordHeaderValue())
	if tag3 == "" || tag3 == tag4 {
		t.Fatalf("version 3 tag %q, version 4 tag %q; want two different tags", tag3, tag4)
	}
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		req, _ := http.NewRequest(method, mlURL+"/v1/load_artifact?id=team/plain", nil)
		req.Header.Set(server.DeliveryRecordHeader, "3")
		req.Header.Set("If-None-Match", tag3)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || resp.Header.Get("ETag") != tag4 {
			t.Errorf("%s with the version 3 tag: status %d, tag %q; want 200 and %q", method, resp.StatusCode, resp.Header.Get("ETag"), tag4)
		}
	}
	// The version 4 tag revalidates against the version 4 registry.
	req, _ := http.NewRequest(http.MethodGet, mlURL+"/v1/load_artifact?id=team/plain", nil)
	req.Header.Set("If-None-Match", tag4)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotModified {
		t.Errorf("revalidation with the version 4 tag: status %d, want 304", resp.StatusCode)
	}
	var body struct {
		DeliveryRecord int `json:"delivery_record"`
	}
	_, raw, _ := loadWith(t, mlURL)
	if err := json.Unmarshal(raw, &body); err != nil || body.DeliveryRecord != version.DeliveryRecordV4 {
		t.Errorf("delivery_record member = %d (%v), want 4", body.DeliveryRecord, err)
	}
}
