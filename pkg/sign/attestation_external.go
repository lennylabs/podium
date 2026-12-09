package sign

import (
	"crypto/mldsa"
	"crypto/sha3"
	"encoding/json"
	"fmt"
	"strconv"
)

// externalMuSize is the length in bytes of the FIPS 204 external mu.
const externalMuSize = 64

// StatementPAE returns the DSSE version 1 pre-authentication encoding of a
// statement file, with the payload type of an in-toto statement and the
// file's bytes, its final line feed included, as the payload. A signer that
// signs outside Podium signs these bytes.
//
// Spec: §7.3.5 (External signing), §4.7.11 (Key-based signers)
func StatementPAE(statement []byte) []byte {
	out := []byte("DSSEv1 " + strconv.Itoa(len(inTotoPayloadType)) + " " + inTotoPayloadType + " " + strconv.Itoa(len(statement)) + " ")
	return append(out, statement...)
}

// ExternalMu returns the 64-byte FIPS 204 external mu of message under pk
// and the empty context: SHAKE256(SHAKE256(pk, 64) || 0x00 || 0x00 ||
// message, 64). A signing service in its external-mu mode signs it and
// produces the signature that signing message itself produces, so a service
// with a limit on the message size can sign a large statement.
//
// Spec: §7.3.5 (External signing)
func ExternalMu(pk *mldsa.PublicKey, message []byte) []byte {
	tr := sha3.SumSHAKE256(pk.Bytes(), externalMuSize)
	h := sha3.NewSHAKE256()
	_, _ = h.Write(tr)
	// The domain separator 0 of pure ML-DSA, then the length of the empty
	// context.
	_, _ = h.Write([]byte{0x00, 0x00})
	_, _ = h.Write(message)
	mu := make([]byte, externalMuSize)
	_, _ = h.Read(mu)
	return mu
}

// keySignedBundleJSON is the version 0.3 bundle BuildKeySignedBundle
// writes. encoding/json writes []byte members as standard base64, which is
// the protobuf JSON form of a bytes field, and writes the members in this
// order, so one statement and signature give one byte sequence and one
// attestation digest.
type keySignedBundleJSON struct {
	MediaType            string `json:"mediaType"`
	VerificationMaterial struct {
		PublicKey struct {
			Hint string `json:"hint"`
		} `json:"publicKey"`
	} `json:"verificationMaterial"`
	DSSEEnvelope struct {
		Payload     []byte `json:"payload"`
		PayloadType string `json:"payloadType"`
		Signatures  []struct {
			Sig []byte `json:"sig"`
		} `json:"signatures"`
	} `json:"dsseEnvelope"`
}

// BuildKeySignedBundle builds the key-signed bundle of version 0.3 whose
// DSSE envelope carries statement as its payload with the in-toto payload
// type and sig as its one signature, with no keyid, and whose verification
// material is a public key hint that holds key's identifier, with no
// certificate, log entry, or timestamp. It checks nothing: the caller
// applies VerifyKeySignedAttestation to the result, which checks the
// statement and the signature.
//
// Spec: §7.3.5 (Importing bundles), §4.7.11 (Key-based signers)
func BuildKeySignedBundle(statement, sig []byte, key AttestationPublicKey) ([]byte, error) {
	var b keySignedBundleJSON
	b.MediaType = attestationMediaTypeV03
	b.VerificationMaterial.PublicKey.Hint = key.ID()
	b.DSSEEnvelope.Payload = statement
	b.DSSEEnvelope.PayloadType = inTotoPayloadType
	b.DSSEEnvelope.Signatures = []struct {
		Sig []byte `json:"sig"`
	}{{Sig: sig}}
	out, err := json.Marshal(b)
	if err != nil {
		// Every member is a string or bytes, which always encode.
		return nil, fmt.Errorf("attestation: encode the key-signed bundle: %w", err)
	}
	return out, nil
}

// ParseStatement reads payload as an in-toto Statement v1 of the §4.7.11
// bundle format, under the §4.7.10 JSON rule and by exact member name. It
// applies no reserved-name rule, which belongs to the kind of bundle that
// carries the statement. A refusal is an *AttestationRefusal with the
// reason payload.
//
// Spec: §4.7.11 (Bundle format), §7.3.5 (Importing bundles)
func ParseStatement(payload []byte) (AttestationStatement, error) {
	return parseStatementPayload(payload)
}

// SignedTimeSubjectPrefix is the prefix of the §4.7.11 signed-time subject
// name, .podium/signed-at/.
const SignedTimeSubjectPrefix = reservedSignedAtPrefix
