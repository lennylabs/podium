package sign

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/lennylabs/podium/pkg/spi"
	"github.com/lennylabs/podium/pkg/version"
)

// RegistryManagedKey implements §4.7.9's registry-managed key model. A
// registry deployment holds one signing keypair, Ed25519 or ML-DSA-87, loaded
// from the key file at PODIUM_SIGN_KEY_PATH, and every process serving one
// store signs under it across every tenant. Sign produces a detached signature
// under PrivateKey alone. Verify accepts a signature any key of the
// verification key set verifies under that key's own algorithm: PublicKey (or
// the key derived from PrivateKey) followed by Trusted. A rotation moves the
// retired public key into Trusted, so envelopes it made keep verifying while
// new ones are made under the new key.
//
// Context is the FIPS 204 context of the provider's purpose (ContextArtifact,
// ContextDelivery, or ContextAuditAnchor). An ML-DSA-87 key signs and verifies
// only under a non-empty Context, so a provider built without a purpose never
// accepts an ML-DSA-87 signature. Ed25519 ignores it.
//
// Signature envelope: JSON { "key_id", "signature" }. The key_id names the
// signing key so a verifier tries that key first; it is not covered by the
// signature and never on its own refuses an envelope.
//
// Spec: §4.7.9.
type RegistryManagedKey struct {
	// PrivateKey is the signing key: a 64-byte Ed25519 private key or a
	// 32-byte ML-DSA-87 seed. Required for Sign.
	PrivateKey PrivateKey
	// PublicKey is the signing key's public half. Verify derives it from
	// PrivateKey when this is unset.
	PublicKey PublicKey
	// Trusted holds the verification-only keys: the key file's verify:
	// lines on the registry, and the whole resolved set on a consumer, which
	// holds no signing key.
	Trusted []PublicKey
	// Context is the purpose context ML-DSA-87 signatures carry.
	Context string
}

// ID returns "registry-managed".
func (RegistryManagedKey) ID() string { return "registry-managed" }

// ErrRegistryManagedUnavailable signals the provider holds no key for the
// operation. Structured per §9.3. Sign returns it when PrivateKey is unset;
// Verify and VerifiedKeyID return it when the verification key set is empty.
var ErrRegistryManagedUnavailable = &spi.Error{Code: "config.signature_provider_unavailable", Message: "sign: registry-managed key not configured"}

// registryManagedEnvelope is the JSON encoding Sign produces for a
// registry-managed signature. §4.7.9 specifies the envelope format and the
// signed message, the 32-byte SHA-256 digest that the attested sha256:<hex>
// value encodes. Verifiers read an envelope through
// decodeRegistryManagedEnvelope and never through this struct.
//
// Spec: §4.7.9
type registryManagedEnvelope struct {
	KeyID     string `json:"key_id,omitempty"`
	Signature string `json:"signature"`
}

// Sign signs contentHash with the configured private key under its own
// algorithm and the provider's Context. The returned envelope carries the
// base64-encoded signature and the key_id of the signing key's public half,
// derived from PrivateKey whatever PublicKey holds, so the id always names the
// key that signed. A contentHash that is not a sha256: or sha384: value in the
// registryManagedMessage form is refused and nothing is signed.
//
// Spec: §4.7.9.
func (k RegistryManagedKey) Sign(_ context.Context, contentHash string) (string, error) {
	if len(k.PrivateKey) == 0 {
		return "", ErrRegistryManagedUnavailable
	}
	hashBytes, err := registryManagedMessage(contentHash)
	if err != nil {
		return "", err
	}
	sig, err := k.PrivateKey.sign(k.Context, hashBytes)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(registryManagedEnvelope{
		KeyID:     k.PrivateKey.Public().KeyID(),
		Signature: base64.StdEncoding.EncodeToString(sig),
	})
	if err != nil {
		return "", err
	}
	return string(body), nil
}

// SignStored signs the message a stored-row signature of the signing key
// covers: contentHash under an Ed25519 key, and contentDigest under an
// ML-DSA-87 key, so no stored signature covers a weaker digest than its key
// implies. The registry signs a row through it at ingest, at the §13.4
// rewrite, and in sign-stored-rows, and podium sign <artifact> signs the
// served record's values through it. An ML-DSA-87 key refuses an empty
// contentDigest and signs nothing.
//
// Spec: §4.7.9, §13.4.
func (k RegistryManagedKey) SignStored(ctx context.Context, contentHash, contentDigest string) (string, error) {
	if k.SigningAlgorithm() != AlgorithmMLDSA87 {
		return k.Sign(ctx, contentHash)
	}
	if contentDigest == "" {
		return "", fmt.Errorf("sign: an ML-DSA-87 key signs a stored row over its content digest, and none is available")
	}
	return k.Sign(ctx, contentDigest)
}

// SigningAlgorithm returns the algorithm of the signing key, or "" when the
// provider holds no private key.
//
// Spec: §4.7.9 (Key formats).
func (k RegistryManagedKey) SigningAlgorithm() Algorithm {
	return k.PrivateKey.Algorithm()
}

// Verify checks that signature is a valid signature for contentHash under a
// key of the verification key set, each key under its own algorithm. It is VerifiedKeyID without the
// key_id of the verifying key. A contentHash that is not a sha256: or sha384:
// value in the registryManagedMessage form is refused with ErrSignatureInvalid
// before any signature is checked.
//
// Spec: §4.7.9.
func (k RegistryManagedKey) Verify(ctx context.Context, contentHash, signature string) error {
	_, err := k.VerifiedKeyID(ctx, contentHash, signature)
	return err
}

// VerifiedKeyID verifies signature over contentHash under the verification key
// set and returns the key_id of the key that verified it. It tries the key the
// envelope's key_id names first, when the set holds one, and then every other
// key, because the key_id is unauthenticated: a forged or absent id changes
// only the order of the attempts. A signature no key verifies is refused with
// ErrSignatureInvalid, and an empty set returns ErrRegistryManagedUnavailable.
//
// Spec: §4.7.9.
func (k RegistryManagedKey) VerifiedKeyID(_ context.Context, contentHash, signature string) (string, error) {
	return k.verifiedKeyID(signature, []attestedValue{
		{AlgorithmEd25519, contentHash},
		{AlgorithmMLDSA87, contentHash},
	})
}

// VerifiedStoredKeyID verifies a stored-row envelope, whose message follows
// the key that made it: an Ed25519 key is tried over contentHash and an
// ML-DSA-87 key over contentDigest, so no signature is accepted over a weaker
// digest than its key implies. An empty contentDigest tries no ML-DSA-87 key,
// which is how a caller that has not read the row's bytes checks the Ed25519
// keys alone. It otherwise behaves as VerifiedKeyID.
//
// Spec: §4.7.9, §13.4 — stored-row admission, check (2).
func (k RegistryManagedKey) VerifiedStoredKeyID(_ context.Context, contentHash, contentDigest, signature string) (string, error) {
	values := []attestedValue{{AlgorithmEd25519, contentHash}}
	if contentDigest != "" {
		values = append(values, attestedValue{AlgorithmMLDSA87, contentDigest})
	}
	return k.verifiedKeyID(signature, values)
}

// HasAlgorithm reports whether the verification key set holds a key of alg.
//
// Spec: §4.7.9.
func (k RegistryManagedKey) HasAlgorithm(alg Algorithm) bool {
	for _, pub := range k.candidates() {
		if pub.Algorithm() == alg {
			return true
		}
	}
	return false
}

// OnlyAlgorithm returns a verifier over the keys of k's verification key set
// whose algorithm is alg, under k's Context. It holds no private key, so it
// signs nothing. A consumer verifies a delivery signature through it with
// the algorithm the record version names (DeliveryAlgorithm), so a version 4
// envelope is tried only under the set's ML-DSA-87 keys and a version 2 or
// version 3 envelope only under its Ed25519 keys. A set with no key of alg
// yields a verifier with no key, whose Verify refuses with
// ErrRegistryManagedUnavailable.
//
// Spec: §4.7.10 (Delivery signature envelope).
func (k RegistryManagedKey) OnlyAlgorithm(alg Algorithm) RegistryManagedKey {
	out := RegistryManagedKey{Context: k.Context}
	for _, pub := range k.candidates() {
		if pub.Algorithm() == alg {
			out.Trusted = append(out.Trusted, pub)
		}
	}
	return out
}

// attestedValue is the value the keys of one algorithm verify a signature
// over.
type attestedValue struct {
	alg   Algorithm
	value string
}

// verifiedKeyID runs the shared verification. It decodes the envelope, refuses
// a value that is not in the registryManagedMessage form before any signature
// is checked, and then tries each key of the set, named key first, over the
// value of its algorithm. A key whose algorithm has no value is not tried. A
// signature no key verifies is refused with ErrSignatureInvalid, and an empty
// set returns ErrRegistryManagedUnavailable.
func (k RegistryManagedKey) verifiedKeyID(signature string, values []attestedValue) (string, error) {
	candidates := k.candidates()
	if len(candidates) == 0 {
		return "", ErrRegistryManagedUnavailable
	}
	keyID, sig, err := decodeRegistryManagedEnvelope(signature)
	if err != nil {
		return "", err
	}
	msgs := make(map[Algorithm][]byte, len(values))
	for _, v := range values {
		msg, err := registryManagedMessage(v.value)
		if err != nil {
			return "", fmt.Errorf("%w: %v", ErrSignatureInvalid, err)
		}
		msgs[v.alg] = msg
	}
	for _, pub := range namedKeyFirst(candidates, keyID) {
		if msg, ok := msgs[pub.Algorithm()]; ok && pub.verify(k.Context, msg, sig) {
			return pub.KeyID(), nil
		}
	}
	return "", fmt.Errorf("%w: signature does not verify under any trusted key", ErrSignatureInvalid)
}

// decodeRegistryManagedEnvelope applies the §4.7.9 envelope rules to
// signature and returns its key_id and its decoded signature bytes. It reads
// signature and key_id by exact name and treats a null member as absent, so a
// case variant such as SIGNATURE is an ignored unknown member. The JSON rule
// and the canonical base64 rule come from pkg/version because encoding/json
// struct decoding matches names case-insensitively and base64.StdEncoding
// skips CR and LF and accepts a non-zero pad bit. No length check runs here:
// each algorithm's verification fails for a signature that is not its length
// (64 bytes for Ed25519, 4627 for ML-DSA-87), so such a value reaches the
// "does not verify" refusal. Every refusal wraps ErrSignatureInvalid.
//
// Spec: §4.7.9
func decodeRegistryManagedEnvelope(signature string) (keyID string, sig []byte, err error) {
	members, err := version.DecodeJSONObject([]byte(signature))
	if err != nil {
		return "", nil, fmt.Errorf("%w: parse envelope: %v", ErrSignatureInvalid, err)
	}
	sigText, ok, err := envelopeString(members, "signature")
	if err != nil {
		return "", nil, err
	}
	if !ok {
		return "", nil, fmt.Errorf("%w: envelope has no signature", ErrSignatureInvalid)
	}
	if keyID, _, err = envelopeString(members, "key_id"); err != nil {
		return "", nil, err
	}
	if sig, err = version.DecodeBase64(sigText); err != nil {
		return "", nil, fmt.Errorf("%w: signature decode: %v", ErrSignatureInvalid, err)
	}
	return keyID, sig, nil
}

// envelopeString reads the exact-name member name of an envelope as a string.
// It reports false for an absent or null member and refuses a value of any
// other JSON type with ErrSignatureInvalid.
func envelopeString(members map[string]json.RawMessage, name string) (string, bool, error) {
	raw := bytes.TrimSpace(members[name])
	if len(raw) == 0 || string(raw) == "null" {
		return "", false, nil
	}
	if raw[0] != '"' {
		return "", false, fmt.Errorf("%w: envelope member %s is not a string", ErrSignatureInvalid, name)
	}
	var s string
	// DecodeJSONObject admitted the text, so a value that begins with a quote
	// is a valid JSON string and this decode does not fail. The check keeps a
	// future decoder change from reading as an empty member.
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false, fmt.Errorf("%w: envelope member %s: %v", ErrSignatureInvalid, name, err)
	}
	return s, true, nil
}

// CurrentKeyID returns the key_id Sign embeds, that of PrivateKey's public
// half, or "" when the provider holds no private key.
//
// Spec: §4.7.9.
func (k RegistryManagedKey) CurrentKeyID() string {
	if len(k.PrivateKey) == 0 {
		return ""
	}
	return k.PrivateKey.Public().KeyID()
}

// VerifyKeyIDs returns the key_id of every verification-only key: each key of
// the set whose id differs from CurrentKeyID, in set order. With no private key
// every key of the set is verification-only. It reads only the provider's
// fields, so a key that verifies no stored row is still listed.
//
// Spec: §4.7.9.
func (k RegistryManagedKey) VerifyKeyIDs() []string {
	current := k.CurrentKeyID()
	var ids []string
	for _, pub := range k.candidates() {
		if id := pub.KeyID(); id != current {
			ids = append(ids, id)
		}
	}
	return ids
}

// signingPublicKey returns PublicKey, or the public half of PrivateKey when
// PublicKey is unset, or nil when the provider holds neither.
func (k RegistryManagedKey) signingPublicKey() PublicKey {
	if len(k.PublicKey) > 0 {
		return k.PublicKey
	}
	if len(k.PrivateKey) > 0 {
		return k.PrivateKey.Public()
	}
	return nil
}

// candidates returns the verification key set: the signing public key when
// the provider holds one, then Trusted, with repeated keys dropped.
func (k RegistryManagedKey) candidates() []PublicKey {
	all := k.Trusted
	if pub := k.signingPublicKey(); pub != nil {
		all = append([]PublicKey{pub}, k.Trusted...)
	}
	out := make([]PublicKey, 0, len(all))
	for _, pub := range all {
		if !containsKey(out, pub) {
			out = append(out, pub)
		}
	}
	return out
}

// namedKeyFirst returns keys with the key whose key_id equals id moved to the
// front, or keys unchanged when none matches.
func namedKeyFirst(keys []PublicKey, id string) []PublicKey {
	for i, pub := range keys {
		if id != "" && pub.KeyID() == id {
			ordered := append([]PublicKey{pub}, keys[:i]...)
			return append(ordered, keys[i+1:]...)
		}
	}
	return keys
}

// containsKey reports whether keys holds pub.
func containsKey(keys []PublicKey, pub PublicKey) bool {
	for _, k := range keys {
		if k.Equal(pub) {
			return true
		}
	}
	return false
}

// registryManagedDigestHexLen maps each tag the registry-managed signer and
// verifier accept to the number of hexadecimal digits its digest carries.
var registryManagedDigestHexLen = map[string]int{
	"sha256:": 64,
	"sha384:": 96,
}

// registryManagedMessage returns the message the registry-managed key signs
// for an attested value: the 32 bytes of a sha256: value or the 48 bytes of a
// sha384: value. It accepts exactly those two tags, each followed by its digit
// count of lowercase hexadecimal digits, and refuses every other value. The
// tag is part of the check rather than discarded, so a signature over a value
// of one tag never verifies for the same digits under another tag, such as
// sha3-256:, and a delivery hash of one record version never verifies as the
// other. Uppercase digits are refused because every attested value the
// registry serves is lowercase and a verifier compares the served text.
//
// Spec: §4.7.9
func registryManagedMessage(value string) ([]byte, error) {
	for tag, n := range registryManagedDigestHexLen {
		digits, ok := strings.CutPrefix(value, tag)
		if !ok {
			continue
		}
		if len(digits) != n || !isLowerHex(digits) {
			return nil, fmt.Errorf("attested value %q is not %s followed by %d lowercase hexadecimal digits", value, tag, n)
		}
		// isLowerHex admitted only hexadecimal digits of even count, so the
		// decode cannot fail.
		return hex.DecodeString(digits)
	}
	return nil, fmt.Errorf("attested value %q carries neither the sha256 tag nor the sha384 tag", value)
}

// isLowerHex reports whether s holds only the digits 0-9 and a-f.
func isLowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
