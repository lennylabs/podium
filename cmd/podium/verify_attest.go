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
// not the ones the hash, and so the signature, covers. The binding and the
// attestation check then report on stdout, and the signature is checked
// apart and reported on stderr (§4.7.9): without explicitSig the delivery
// signature over the compared hash, and with it the explicit envelope over
// the content hash that the compared record frames, which is what `podium
// sign <artifact>` signs. The provider that providerName names resolves
// after the comparison, so a response that fails it is refused whatever the
// provider. The result line on stderr reads as success only when the command
// exits 0.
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
	attestCode := verifyAttestation(ctx, stdout, att, registry, token, request, served)
	if err := verifyServedSignature(ctx, served, providerName, explicitSig, request.ID); err != nil {
		_, _ = fmt.Fprintf(stderr, "%v\n", err)
		return 1
	}
	if attestCode != 0 {
		_, _ = fmt.Fprintln(stderr, "verify failed: the delivery signature verifies, and the record is refused on standard output")
		return attestCode
	}
	_, _ = fmt.Fprintln(stderr, "verify ok")
	return 0
}

// verifyServedSignature checks the signature half of `podium verify
// <artifact>` on a record whose hash comparison passed. Without explicitSig
// it applies the always policy to the served delivery pair through
// sign.DeliveryCheck, refusing an absent signature before it resolves a
// provider; with it, the provider verifies the explicit envelope over the
// framed content hash. The error is the line the command writes on stderr.
//
// Spec: §4.7.9, §4.7.10 (step 7)
func verifyServedSignature(ctx context.Context, served version.Served, providerName, explicitSig, artifact string) error {
	if explicitSig == "" && served.Signature == "" {
		return fmt.Errorf("verify failed: artifact %s has no delivery signature; the registry runs without a signing key", artifact)
	}
	provider, err := loadSignatureProvider(providerName, keyForVerify)
	if err != nil {
		return fmt.Errorf("error: %w", err)
	}
	if explicitSig != "" {
		err = provider.Verify(ctx, served.Record.ContentHash, explicitSig)
	} else {
		err = sign.DeliveryCheck{Policy: sign.PolicyAlways, Verifier: provider}.Verify(ctx, served.Record, served.Hash, served.Signature)
	}
	if err != nil {
		return fmt.Errorf("verify failed: %w", err)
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
