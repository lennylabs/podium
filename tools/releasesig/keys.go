package main

import (
	"bytes"
	"crypto/mldsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/lennylabs/podium/pkg/sign"
)

// placeholderMarker is the text a placeholder release key file carries on
// the line before its PEM block. The branch that adds release signing
// commits placeholder keys until the owner creates the key management
// service keys, and the release refuses to sign while either committed key
// is a placeholder, so a placeholder can never reach a published release.
const placeholderMarker = "PLACEHOLDER"

// The two release key algorithms, named as the -alg flag takes them.
const (
	algMLDSA87 = "ml-dsa-87"
	algP384    = "p384"
)

// errPlaceholder reports a committed key that is still a placeholder.
var errPlaceholder = errors.New("the committed key is a placeholder; replace it with the public key of the key management service key, as RELEASING.md describes")

// releaseKey is one committed release public key.
type releaseKey struct {
	key sign.AttestationPublicKey
	// pub is the parsed key: an *mldsa.PublicKey or an *ecdsa.PublicKey.
	pub         any
	der         []byte
	placeholder bool
}

// readReleaseKey reads a committed release public key: an optional
// placeholder line, then one PEM block of type PUBLIC KEY holding an
// ML-DSA-87 or ECDSA P-384 key, as alg names.
func readReleaseKey(path, alg string) (releaseKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return releaseKey{}, fmt.Errorf("read %s: %w", path, err)
	}
	text := string(raw)
	begin := strings.Index(text, "-----BEGIN ")
	if begin < 0 {
		return releaseKey{}, fmt.Errorf("%s holds no PEM block", path)
	}
	preamble := text[:begin]
	if strings.TrimSpace(preamble) != "" && !strings.HasPrefix(strings.TrimSpace(preamble), placeholderMarker) {
		return releaseKey{}, fmt.Errorf("%s holds text before its PEM block other than the placeholder line", path)
	}
	key, err := sign.ParseAttestationPublicKey(text[begin:])
	if err != nil {
		return releaseKey{}, fmt.Errorf("%s: %w", path, err)
	}
	want := map[string]sign.AttestationKeyAlgorithm{algMLDSA87: sign.AttestationKeyMLDSA87, algP384: sign.AttestationKeyP384}
	if key.Algorithm() != want[alg] {
		return releaseKey{}, fmt.Errorf("%s holds no %s key", path, alg)
	}
	// ParseAttestationPublicKey accepted exactly one PEM block holding the
	// canonical encoding of the key, so the block's bytes are the DER the
	// key management service returns for the same key.
	block, _ := pem.Decode([]byte(text[begin:]))
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return releaseKey{}, fmt.Errorf("%s: %w", path, err)
	}
	return releaseKey{key: key, pub: pub, der: block.Bytes, placeholder: strings.Contains(preamble, placeholderMarker)}, nil
}

// runCheckKey compares a committed release public key with the DER
// SubjectPublicKeyInfo that the key management service returns for the
// signing key. It fails when the committed key is a placeholder, when it
// is not of the named algorithm, and when the two differ, so a release
// never signs with a key that users cannot verify against the published
// one.
func runCheckKey(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("check-key", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	keyPath := fs.String("key", "", "committed public key (PEM)")
	alg := fs.String("alg", "", "ml-dsa-87 or p384")
	derPath := fs.String("der", "", "public key from the key management service (DER)")
	if err := fs.Parse(args); err != nil || *keyPath == "" || *derPath == "" || fs.NArg() != 0 {
		return usageError("check-key takes -key, -alg, and -der")
	}
	if *alg != algMLDSA87 && *alg != algP384 {
		return usageError(fmt.Sprintf("-alg %q: use ml-dsa-87 or p384", *alg))
	}
	committed, err := readReleaseKey(*keyPath, *alg)
	if err != nil {
		return err
	}
	if committed.placeholder {
		return fmt.Errorf("%s: %w", *keyPath, errPlaceholder)
	}
	kms, err := os.ReadFile(*derPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", *derPath, err)
	}
	if !bytes.Equal(kms, committed.der) {
		return fmt.Errorf("the %s key of the key management service differs from %s", *alg, *keyPath)
	}
	_, _ = fmt.Fprintf(stdout, "%s: the %s key matches the key management service\n", *keyPath, *alg)
	return nil
}

// runMu writes the 64-byte external mu of a file under the committed
// ML-DSA-87 key and the empty context. The key management service signs
// the mu in its EXTERNAL_MU mode, which yields the signature that signing
// the file itself yields, with no limit on the file's size.
func runMu(args []string, _ io.Writer) error {
	fs := flag.NewFlagSet("mu", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	keyPath := fs.String("key", "", "committed ML-DSA-87 public key (PEM)")
	in := fs.String("in", "", "file to sign")
	out := fs.String("out", "", "where to write the mu")
	if err := fs.Parse(args); err != nil || *keyPath == "" || *in == "" || *out == "" || fs.NArg() != 0 {
		return usageError("mu takes -key, -in, and -out")
	}
	committed, err := readReleaseKey(*keyPath, algMLDSA87)
	if err != nil {
		return err
	}
	msg, err := os.ReadFile(*in)
	if err != nil {
		return fmt.Errorf("read %s: %w", *in, err)
	}
	pk := committed.pub.(*mldsa.PublicKey)
	if err := os.WriteFile(*out, sign.ExternalMu(pk, msg), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", *out, err)
	}
	return nil
}

// verifyMLDSA87 verifies a pure ML-DSA-87 signature with the empty context.
func verifyMLDSA87(pk *mldsa.PublicKey, msg, sig []byte) error {
	return mldsa.Verify(pk, msg, sig, &mldsa.Options{})
}
