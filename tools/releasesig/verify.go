package main

import (
	"crypto/ecdsa"
	"crypto/mldsa"
	"crypto/sha512"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// runVerify checks a signed release directory as a user would: both
// signatures over SHA384SUMS under the committed keys, and every asset in
// the directory against the digest the file lists for it, with no asset
// unlisted and no listed asset missing. The release workflow runs it in
// the sign job, so a signature that does not verify against the published
// keys stops the GitHub Release and the PyPI and npm packages, which wait
// on that job. The container image is already pushed by then, because
// SHA384SUMS names its digest; RELEASING.md gives the maintainer's steps
// for that case.
func runVerify(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("dir", "", "release directory")
	mldsaPath := fs.String("ml-dsa-87-key", "", "committed ML-DSA-87 public key (PEM)")
	p384Path := fs.String("p384-key", "", "committed P-384 public key (PEM)")
	if err := fs.Parse(args); err != nil || *dir == "" || *mldsaPath == "" || *p384Path == "" || fs.NArg() != 0 {
		return usageError("verify takes -dir, -ml-dsa-87-key, and -p384-key")
	}
	mldsaKey, err := readReleaseKey(*mldsaPath, algMLDSA87)
	if err != nil {
		return err
	}
	p384Key, err := readReleaseKey(*p384Path, algP384)
	if err != nil {
		return err
	}
	sums, err := os.ReadFile(filepath.Join(*dir, sumsFile))
	if err != nil {
		return fmt.Errorf("read %s: %w", sumsFile, err)
	}
	if err := verifySignatures(*dir, sums, mldsaKey, p384Key); err != nil {
		return err
	}
	n, err := verifyAssets(*dir, sums)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "%s: both signatures verify and %d assets match\n", *dir, n)
	return nil
}

// verifySignatures checks the ML-DSA-87 and ECDSA P-384 signatures over
// the SHA384SUMS bytes.
func verifySignatures(dir string, sums []byte, mldsaKey, p384Key releaseKey) error {
	mldsaSig, err := os.ReadFile(filepath.Join(dir, mldsaSigFile))
	if err != nil {
		return fmt.Errorf("read %s: %w", mldsaSigFile, err)
	}
	if err := verifyMLDSA87(mldsaKey.pub.(*mldsa.PublicKey), sums, mldsaSig); err != nil {
		return fmt.Errorf("%s does not verify under the ML-DSA-87 release key: %w", mldsaSigFile, err)
	}
	p384Sig, err := os.ReadFile(filepath.Join(dir, p384SigFile))
	if err != nil {
		return fmt.Errorf("read %s: %w", p384SigFile, err)
	}
	digest := sha512.Sum384(sums)
	if !ecdsa.VerifyASN1(p384Key.pub.(*ecdsa.PublicKey), digest[:], p384Sig) {
		return fmt.Errorf("%s does not verify under the P-384 release key", p384SigFile)
	}
	return nil
}

// verifyAssets compares the assets in dir with the digests SHA384SUMS
// lists, and returns the number of assets.
func verifyAssets(dir string, sums []byte) (int, error) {
	listed, err := parseSums(sums)
	if err != nil {
		return 0, err
	}
	names, err := listAssets(dir)
	if err != nil {
		return 0, err
	}
	for _, name := range names {
		want, ok := listed[name]
		if !ok {
			return 0, fmt.Errorf("%s does not list %s", sumsFile, name)
		}
		got, err := fileSHA384(filepath.Join(dir, name))
		if err != nil {
			return 0, err
		}
		if got != want {
			return 0, fmt.Errorf("the SHA-384 digest of %s differs from the one %s lists", name, sumsFile)
		}
		delete(listed, name)
	}
	for name := range listed {
		return 0, fmt.Errorf("%s lists %s, which the directory does not hold", sumsFile, name)
	}
	return len(names), nil
}
