package main

import (
	"bufio"
	"bytes"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// The release signature files. The release publishes them beside the
// assets that SHA384SUMS lists, and the workflow that `podium attest init`
// writes downloads SHA384SUMS and its P-384 signature by these names.
const (
	sumsFile       = "SHA384SUMS"
	mldsaSigFile   = sumsFile + ".ml-dsa-87.sig"
	p384SigFile    = sumsFile + ".p384.sig"
	sha384HexWidth = 2 * sha512.Size384
)

// assetName is the form of a release asset name that a SHA384SUMS line
// carries: no white space, no path separator, and no leading dot, so a
// line splits into its digest and its name at the two spaces between them.
var assetName = regexp.MustCompile(`\A[A-Za-z0-9_+-][A-Za-z0-9._+-]*\z`)

// isSignatureFile reports whether name is SHA384SUMS or one of its
// signatures, which the file does not list.
func isSignatureFile(name string) bool {
	return name == sumsFile || strings.HasPrefix(name, sumsFile+".")
}

// listAssets returns the names of the release assets in dir, sorted. Every
// entry other than the signature files must be a regular file with a name
// that a SHA384SUMS line carries, so no asset is published unlisted.
func listAssets(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", dir, err)
	}
	var names []string
	for _, e := range entries {
		if isSignatureFile(e.Name()) {
			continue
		}
		if !e.Type().IsRegular() {
			return nil, fmt.Errorf("%s is not a regular file", filepath.Join(dir, e.Name()))
		}
		if !assetName.MatchString(e.Name()) {
			return nil, fmt.Errorf("the asset name %q holds a character a SHA384SUMS line cannot carry", e.Name())
		}
		names = append(names, e.Name())
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("%s holds no asset", dir)
	}
	sort.Strings(names)
	return names, nil
}

// fileSHA384 returns the lowercase hex SHA-384 digest of a file.
func fileSHA384(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha512.New384()
	// A read error after a successful open, such as an I/O error on the
	// runner's disk, has no portable trigger in a test.
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// runSums writes dir/SHA384SUMS in the format sha384sum writes and reads:
// one line per asset, sorted by name, holding the hex digest, two spaces,
// and the name.
func runSums(args []string, stdout io.Writer) error {
	if len(args) != 1 {
		return usageError("sums takes one directory")
	}
	dir := args[0]
	names, err := listAssets(dir)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	for _, name := range names {
		sum, err := fileSHA384(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(&buf, "%s  %s\n", sum, name)
	}
	if err := os.WriteFile(filepath.Join(dir, sumsFile), buf.Bytes(), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", sumsFile, err)
	}
	_, _ = fmt.Fprintf(stdout, "wrote %s with %d assets\n", filepath.Join(dir, sumsFile), len(names))
	return nil
}

// parseSums reads a SHA384SUMS file into a map from asset name to digest.
// A malformed line and a name listed twice are refused.
func parseSums(data []byte) (map[string]string, error) {
	sums := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for n := 1; sc.Scan(); n++ {
		digest, name, ok := strings.Cut(sc.Text(), "  ")
		if !ok || len(digest) != sha384HexWidth || strings.ToLower(digest) != digest || !assetName.MatchString(name) {
			return nil, fmt.Errorf("%s line %d is not a digest and an asset name", sumsFile, n)
		}
		if _, err := hex.DecodeString(digest); err != nil {
			return nil, fmt.Errorf("%s line %d is not a digest and an asset name", sumsFile, n)
		}
		if _, dup := sums[name]; dup {
			return nil, fmt.Errorf("%s lists %s twice", sumsFile, name)
		}
		sums[name] = digest
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return sums, nil
}
