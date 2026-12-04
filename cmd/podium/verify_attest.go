package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/sync"
	"github.com/lennylabs/podium/pkg/version"
)

// verifyArtifact is the <artifact> form of `podium verify` after the load
// returned body. It decodes the record by the §4.7.10 procedure and runs the
// step 7 comparison before anything else reads the record: the record is
// serialized, hashed, and compared with delivery_hash through the
// sign.DeliveryCheck that podium-mcp and server-source podium sync run. A
// record that fails is not bound to the request, because its members are
// not the ones the hash, and so the signature, covers. The signature is
// verified next and reported on stderr (§4.7.9): the delivery signature over
// the compared hash, and with explicitSig also the explicit envelope over the
// content hash that the compared record frames, which is what `podium sign
// <artifact>` signs. A --signature run whose response carries no delivery
// signature verifies the envelope and stops there, because nothing
// authenticates the rest of the record. Only an authenticated record is
// bound to the request, and the binding and the attestation check report on
// stdout. The provider that providerName names resolves after the
// comparison, so a response that fails it is refused whatever the provider.
// The result line on stderr reads as success only when the command exits 0.
//
// Spec: §4.7.9, §4.7.10 (step 7), §4.7.11 (Request binding)
func verifyArtifact(stdout, stderr io.Writer, att *sync.Attestation, registry string, request attest.Request,
	body []byte, providerName, explicitSig string) int {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	token := readCLIToken(registry)
	served, err := sync.DecodeServed(ctx, doJSONClient, token, body)
	if err != nil {
		_, _ = fmt.Fprintf(stdout, "request binding: refused: the response does not decode: %v\n", err)
		_, _ = fmt.Fprintf(stderr, "verify failed: %v\n", err)
		return 1
	}
	// The comparison alone: under never the check applies no signature.
	if err := (sign.DeliveryCheck{Policy: sign.PolicyNever}).Verify(ctx, served.Record, served.Hash, ""); err != nil {
		_, _ = fmt.Fprintln(stdout, "request binding: not run: the record does not reproduce its delivery hash")
		_, _ = fmt.Fprintf(stderr, "verify failed: %v\n", err)
		return 1
	}
	// Spec: §4.7.10 (step 7), §4.7.11 — the signature is verified before
	// the binding and the attestation check, which neither print nor fetch
	// a bundle for a record whose signature does not verify.
	notRun := func(err error) int {
		_, _ = fmt.Fprintln(stdout, "request binding: not run: the signature does not verify")
		_, _ = fmt.Fprintf(stderr, "verify failed: %v\n", err)
		return 1
	}
	if served.Signature == "" && explicitSig == "" {
		return notRun(fmt.Errorf("artifact %s has no delivery signature; the registry runs without a signing key", request.ID))
	}
	provider, err := loadSignatureProvider(providerName, keyForVerify)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	if err := verifyServedSignature(ctx, served, provider, explicitSig); err != nil {
		return notRun(err)
	}
	// Spec: §4.7.9 — with --signature, a response that carries no delivery
	// signature leaves the record unauthenticated: the envelope covers the
	// content hash alone, not the ID, the version, the layer, or the served
	// documents, so neither the binding nor the attestation check runs.
	if served.Signature == "" {
		_, _ = fmt.Fprintln(stdout, "request binding: not run: the record is not authenticated; the response carries no delivery signature")
		_, _ = fmt.Fprintln(stderr, "verify failed: the envelope verifies over the content hash, and the record is not authenticated because the response carries no delivery signature")
		return 1
	}
	if code := verifyAttestation(ctx, stdout, att, registry, token, request, served); code != 0 {
		_, _ = fmt.Fprintln(stderr, "verify failed: the delivery signature verifies, and the record is refused on standard output")
		return code
	}
	_, _ = fmt.Fprintln(stderr, "verify ok")
	return 0
}

// verifyServedSignature checks the signature half of `podium verify
// <artifact>` on a record whose hash comparison passed. A served delivery
// signature is verified under the always policy through sign.DeliveryCheck,
// and with explicitSig the provider also verifies the explicit envelope over
// the framed content hash, so the --signature form authenticates the record
// by the delivery signature and checks the envelope in addition.
//
// Spec: §4.7.9, §4.7.10 (step 7)
func verifyServedSignature(ctx context.Context, served version.Served, provider sign.Provider, explicitSig string) error {
	if served.Signature != "" {
		if err := (sign.DeliveryCheck{Policy: sign.PolicyAlways, Verifier: provider}).Verify(ctx, served.Record, served.Hash, served.Signature); err != nil {
			return err
		}
	}
	if explicitSig != "" {
		return provider.Verify(ctx, served.Record.ContentHash, explicitSig)
	}
	return nil
}

// verifyAttestation is the §4.7.11 part of `podium verify <artifact>`. It
// applies the well-formed rule and the request binding to the record that
// passed the delivery check, and runs the attestation check under the
// consumer trust policy that podium sync loads, reporting the result on w. It
// returns 0 when the binding passes and the check does not refuse the record,
// a failure under warn included, and 1 otherwise.
//
// Spec: §4.7.9, §4.7.11 (Request binding, Attestation check), §7.5 (Author
// attestation)
func verifyAttestation(ctx context.Context, w io.Writer, att *sync.Attestation, registry, token string, request attest.Request, served version.Served) int {
	artifact := request.ID
	mode := attest.ModeNone
	if att.Policy != nil {
		mode = att.Policy.Resolve(artifact).Mode
	}
	if err := sync.BindServed(request, served.Record); err != nil {
		_, _ = fmt.Fprintf(w, "request binding: refused: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintln(w, "request binding: ok")
	checker := (&sync.Attestation{Policy: att.Policy, Limits: att.Limits}).Checker(attest.HTTPBundleSource{
		BaseURL: registry, Client: doJSONClient, MaxBytes: att.Limits.MaxBytes,
		Prepare: func(r *http.Request) {
			if token != "" {
				r.Header.Set("Authorization", "Bearer "+token)
			}
			r.Header.Set(audit.ClientHeader, cliClientHeader())
		},
	})
	res, err := checker.Verify(ctx, attest.Delivery{Request: request, Served: served})
	if err != nil {
		_, _ = fmt.Fprintf(w, "attestation: mode %s\nattestation: refused: %v\n", mode, err)
		return 1
	}
	reportAttestationResult(w, mode, res)
	return 0
}

// reportAttestationResult reports the outcome of a check that did not
// refuse the record: the mode, the warnings under warn, the package digest
// that podium sync records, and the signer and attested time of each bundle
// that met a requirement.
func reportAttestationResult(w io.Writer, mode attest.Mode, res attest.Result) {
	_, _ = fmt.Fprintf(w, "attestation: mode %s\n", mode)
	if !res.Checked {
		_, _ = fmt.Fprintln(w, "attestation: not checked: the ID resolves to none")
		return
	}
	for _, f := range res.Warnings {
		_, _ = fmt.Fprintf(w, "attestation: warning: %s\n", f.WarningText(res.Resolution.ID))
	}
	if len(res.Warnings) == 0 {
		_, _ = fmt.Fprintln(w, "attestation: ok")
	}
	if res.PackageDigest != "" {
		_, _ = fmt.Fprintf(w, "package_digest: %s\n", res.PackageDigest)
	}
	for i, a := range res.Accepted {
		at := "none"
		if !a.AttestedTime.IsZero() {
			at = a.AttestedTime.UTC().Format(time.RFC3339)
		}
		_, _ = fmt.Fprintf(w, "requirement %d: bundle %s signer instance=%q issuer=%q identity=%q attested_time=%s\n",
			i+1, a.Digest, a.Instance, a.Issuer, a.Identity, at)
	}
}
