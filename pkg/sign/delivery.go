package sign

import (
	"context"
	"errors"
	"fmt"

	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/version"
)

// DeliveryCheck is the §4.7.10 step 7 check every Go consumer of a
// registry-served record runs: the MCP server and server-source podium sync.
// Policy is the consumer's resolved §4.7.9 policy, and Verifier is the
// registry-managed verifier, nil under never.
type DeliveryCheck struct {
	// Policy is the resolved §4.7.9 verification policy.
	Policy VerificationPolicy
	// Verifier verifies delivery_signature. EnforceVerification never touches
	// it under never, so a check resolved under never may leave it nil.
	Verifier Provider
	// RequireVersion4 refuses a record below version 4, whose signature is
	// Ed25519, while the policy is above never: the cnsa2 profile without a
	// signing entry (§4.7.9).
	RequireVersion4 bool
}

// Verify recomputes the delivery hash of rec, compares it with servedHash, and
// then applies the policy to (servedHash, servedSig). The error message leads
// with the §6.10 code the consumer returns.
//
// The hash comparison runs first and under every policy. The signature attests
// delivery_hash, so verifying it says nothing about bytes that do not
// reproduce that hash; running the comparison first makes a record whose bytes
// were altered report materialize.content_hash_mismatch whatever its
// signature. A missing required signature and a signature that does not
// validate keep separate codes because their operator remedies differ.
//
// Spec: §4.7.10, §6.6 step 2
func (c DeliveryCheck) Verify(ctx context.Context, rec version.DeliveryRecord, servedHash, servedSig string) error {
	if servedHash == "" {
		return errors.New("materialize.content_hash_mismatch: the response carries no delivery_hash")
	}
	if got := version.DeliveryHash(rec); got != servedHash {
		return fmt.Errorf("materialize.content_hash_mismatch: recomputed delivery hash %s does not match served %s", got, servedHash)
	}
	// Spec: §4.7.9, §13.12 (Evaluation) — under cnsa2 a consumer that
	// verifies accepts only version 4 records, refused before the signature
	// check so the refusal names the profile.
	if c.RequireVersion4 && c.Policy != PolicyNever && rec.RecordVersion < version.DeliveryRecordV4 {
		return &cryptoprofile.UseError{Surface: cryptoprofile.Signing, Detail: fmt.Sprintf("the cnsa2 profile refuses delivery record version %d, whose signature is Ed25519; the registry serves version 4 once its signing key is ML-DSA-87, and the signing entry of PODIUM_CRYPTO_EXCEPTIONS admits version 3", rec.RecordVersion)}
	}
	verifier := deliveryVerifier(c.Verifier, rec.RecordVersion)
	if k, ok := verifier.(RegistryManagedKey); ok && len(k.Trusted) == 0 && c.Policy != PolicyNever && servedSig != "" {
		// Spec: §4.7.10 (Record version changes) — the key set is the
		// version 4 floor: a consumer that holds no Ed25519 key refuses a
		// version 3 record, and one that holds no ML-DSA-87 key cannot
		// verify a version 4 record.
		alg := DeliveryAlgorithm(rec.RecordVersion)
		return fmt.Errorf("materialize.signature_invalid: %w: a delivery record of version %d carries an %s signature, and the verification key set holds no %s key", ErrSignatureInvalid, rec.RecordVersion, alg, alg)
	}
	if err := EnforceVerification(ctx, c.Policy, verifier, servedHash, servedSig); err != nil {
		if errors.Is(err, ErrSignatureMissing) {
			return fmt.Errorf("materialize.signature_missing: %w", err)
		}
		return fmt.Errorf("materialize.signature_invalid: %w", err)
	}
	return nil
}

// DeliveryAlgorithm returns the algorithm of the delivery signature that a
// record of recordVersion carries: ML-DSA-87 for version 4, and Ed25519 for
// version 3 and version 2.
//
// Spec: §4.7.10 (Delivery signature envelope).
func DeliveryAlgorithm(recordVersion int) Algorithm {
	if recordVersion == version.DeliveryRecordV4 {
		return AlgorithmMLDSA87
	}
	return AlgorithmEd25519
}

// deliveryVerifier narrows a registry-managed verifier to the keys of the
// algorithm the record version names, so a delivery signature that a key of
// the other algorithm would verify is refused. Any other provider is returned
// unchanged: noop verifies nothing, and a Sigstore-keyless verifier refuses
// every delivery signature (§4.7.10).
//
// Spec: §4.7.10 (Delivery signature envelope).
func deliveryVerifier(p Provider, recordVersion int) Provider {
	switch k := p.(type) {
	case RegistryManagedKey:
		return k.OnlyAlgorithm(DeliveryAlgorithm(recordVersion))
	case *RegistryManagedKey:
		if k != nil {
			return k.OnlyAlgorithm(DeliveryAlgorithm(recordVersion))
		}
	}
	return p
}
