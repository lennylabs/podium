package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/outbound"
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
// <artifact>` signs. --provider names the provider of the envelope; with
// one, the delivery signature is checked under the registry-managed
// verification key set. A --signature run whose response carries no delivery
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
	served, err := sync.DecodeServed(ctx, jsonClient(), token, body)
	// Spec: §4.7.10 step 2 — a record of a later version is not bound,
	// because this build cannot read it, and the refusal is the upgrade
	// notice rather than a decoding failure.
	var unsupported *version.RecordVersionUnsupportedError
	if errors.As(err, &unsupported) {
		_, _ = fmt.Fprintf(stdout, "request binding: not run: the registry served delivery record version %d, which this client does not implement\n", unsupported.Served)
		_, _ = fmt.Fprintf(stderr, "verify failed: %v\n", err)
		return 1
	}
	// Spec: §4.7.10 step 2 — a version 2 record is refused with
	// materialize.request_mismatch before any other member is read.
	if f, ok := attest.FailureOf(err); ok {
		_, _ = fmt.Fprintf(stdout, "request binding: refused: %v\n", f)
		_, _ = fmt.Fprintf(stderr, "verify failed: %v\n", f)
		return 1
	}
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
	unauthenticated := "request binding: not run: the record is not authenticated; the response carries no delivery signature"
	if served.Signature == "" && explicitSig == "" {
		_, _ = fmt.Fprintln(stdout, unauthenticated)
		_, _ = fmt.Fprintf(stderr, "verify failed: artifact %s has no delivery signature; the registry runs without a signing key\n", request.ID)
		return 1
	}
	// Spec: §4.7.9 — without --signature the provider checks the delivery
	// signature, and with it the envelope; each purpose has its own
	// ML-DSA-87 context.
	use := keyForDelivery
	if explicitSig != "" {
		use = keyForVerify
	}
	provider, err := loadSignatureProvider(providerName, use)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	// Spec: §4.7.9 — without --signature the delivery signature is checked
	// under the provider the invocation names. With --signature, --provider
	// names the provider of the envelope, and the delivery signature, always
	// a registry-managed envelope, is checked by the step 7 policy under the
	// verification key set, so a Sigstore bundle can accompany it.
	delivery := provider
	if explicitSig != "" && served.Signature != "" {
		if delivery, err = registryManagedVerifier(sign.ContextDelivery); err != nil {
			_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
	}
	if served.Signature != "" {
		if err := (sign.DeliveryCheck{Policy: sign.PolicyAlways, Verifier: delivery, RequireVersion4: outbound.Default().Settings().Strict(cryptoprofile.Signing)}).Verify(ctx, served.Record, served.Hash, served.Signature); err != nil {
			// Spec: §13.12 (Evaluation) — a version 3 record the cnsa2
			// profile refuses keeps its own code.
			if _, ok := cryptoprofile.UseSurface(err); ok {
				_, _ = fmt.Fprintln(stdout, "request binding: not run: the cryptography profile refuses the record")
				_, _ = fmt.Fprintf(stderr, "verify failed: %v\n", err)
				return 1
			}
			return notRun(signatureFailure("the delivery signature", err))
		}
	}
	if explicitSig != "" {
		if err := verifyEnvelope(ctx, provider, served.Record, explicitSig); err != nil {
			return notRun(signatureFailure("the envelope", err))
		}
	}
	// Spec: §4.7.9 — with --signature, a response that carries no delivery
	// signature leaves the record unauthenticated: the envelope covers the
	// content hash alone, not the ID, the version, the layer, or the served
	// documents, so neither the binding nor the attestation check runs.
	if served.Signature == "" {
		_, _ = fmt.Fprintln(stdout, unauthenticated)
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

// signatureFailure gives a failed signature check of `podium verify
// <artifact>` one format: the §6.10 code, the signature that failed, and the
// provider's reason with the code words it already carries removed, so the
// delivery signature and the envelope read alike and no code is repeated.
//
// Spec: §4.7.9, §6.10
func signatureFailure(what string, err error) error {
	detail := err.Error()
	for _, prefix := range []string{"materialize.signature_invalid: ", "signature_invalid: "} {
		detail = strings.TrimPrefix(detail, prefix)
	}
	return fmt.Errorf("materialize.signature_invalid: %s does not verify: %s", what, detail)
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
		BaseURL: registry, Client: jsonClient(), MaxBytes: att.Limits.MaxBytes,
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
// that met a requirement, one line per bundle, numbered by the requirement
// it met.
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
	for _, a := range res.Accepted {
		at := "none"
		if !a.AttestedTime.IsZero() {
			at = a.AttestedTime.UTC().Format(time.RFC3339)
		}
		_, _ = fmt.Fprintf(w, "requirement %d: bundle %s signer instance=%q issuer=%q identity=%q attested_time=%s\n",
			a.Requirement, a.Digest, a.Instance, a.Issuer, a.Identity, at)
	}
}

// storedRowVerifier is the registry-managed verifier's stored-row check, whose
// message follows the key: the content hash under an Ed25519 key and the
// content digest under an ML-DSA-87 key. sign.RegistryManagedKey satisfies it.
type storedRowVerifier interface {
	VerifiedStoredKeyID(ctx context.Context, contentHash, contentDigest, signature string) (string, error)
}

// verifyEnvelope checks the --signature envelope of the <artifact> form over
// the message a stored-row signature of each trusted key covers, taken from
// the record the delivery check has already authenticated. A provider without
// the stored-row check, such as sigstore-keyless, verifies over the content
// hash.
//
// Spec: §4.7.9 — podium verify <artifact> --signature.
func verifyEnvelope(ctx context.Context, provider sign.Provider, rec version.DeliveryRecord, envelope string) error {
	if v, ok := provider.(storedRowVerifier); ok {
		_, err := v.VerifiedStoredKeyID(ctx, rec.ContentHash, rec.ContentDigest, envelope)
		return err
	}
	return provider.Verify(ctx, rec.ContentHash, envelope)
}
