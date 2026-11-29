package attest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

// AttestationDir is the attestation directory of a layer, relative to the
// layer root, as a slash path.
//
// Spec: §4.6, §4.7.11
const AttestationDir = ".podium/attestations"

// BundleFileSuffix ends the name of every bundle file of an attestation
// directory. Every file with the suffix is a bundle file, whatever the rest
// of its name.
//
// Spec: §4.7.11
const BundleFileSuffix = ".sigstore.json"

// The §13.12 defaults of the attestation directory limits.
const (
	// DefaultMaxBundleBytes is the default of PODIUM_ATTESTATION_MAX_BYTES.
	// A statement of 1024 subjects gives a bundle of about 200 KB.
	DefaultMaxBundleBytes = 1 << 20
	// DefaultMaxBundles is the default of PODIUM_ATTESTATION_MAX_BUNDLES.
	DefaultMaxBundles = 64
	// MaxBundleBytesLimit is the largest PODIUM_ATTESTATION_MAX_BYTES, 1
	// GiB. A bundle file is read into memory whole, and the bound also keeps
	// the read limit, one byte above the setting, from overflowing.
	MaxBundleBytesLimit = 1 << 30
	// MaxBundlesLimit is the largest PODIUM_ATTESTATION_MAX_BUNDLES.
	MaxBundlesLimit = 4096
)

// The §13.12 settings of the attestation directory limits.
const (
	MaxBytesSetting   = "PODIUM_ATTESTATION_MAX_BYTES"
	MaxBundlesSetting = "PODIUM_ATTESTATION_MAX_BUNDLES"
)

// Limits are the bounds of one attestation directory: the size of one bundle
// file and the number of bundle files.
type Limits struct {
	MaxBytes   int64
	MaxBundles int
}

// ReadLimits reads PODIUM_ATTESTATION_MAX_BYTES and
// PODIUM_ATTESTATION_MAX_BUNDLES through getenv. An unset or blank value
// takes the default, and a value that is not plain decimal digits in the
// setting's range is an error that names the setting.
//
// Spec: §13.12
func ReadLimits(getenv func(string) string) (Limits, error) {
	maxBytes, err := boundedSetting(getenv, MaxBytesSetting, DefaultMaxBundleBytes, MaxBundleBytesLimit)
	if err != nil {
		return Limits{}, err
	}
	maxBundles, err := boundedSetting(getenv, MaxBundlesSetting, DefaultMaxBundles, MaxBundlesLimit)
	if err != nil {
		return Limits{}, err
	}
	return Limits{MaxBytes: int64(maxBytes), MaxBundles: maxBundles}, nil
}

// plainDecimal is a decimal integer of at least 1 written in digits alone,
// with no sign and no leading zero.
var plainDecimal = regexp.MustCompile(`\A[1-9][0-9]*\z`)

// boundedSetting parses the setting name as a decimal integer from 1 to
// most, or returns def when it is unset or blank. It parses with strconv.Atoi
// so the result is an int without a narrowing conversion. Both limits are at
// most 1 GiB, which fits an int on every platform Go supports, so a value
// Atoi rejects as out of range is also above most and takes the same error.
func boundedSetting(getenv func(string) string, name string, def, most int) (int, error) {
	raw := strings.TrimSpace(getenv(name))
	if raw == "" {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if !plainDecimal.MatchString(raw) || err != nil || n > most {
		return 0, fmt.Errorf("%s must be a decimal integer from 1 to %d, written in digits with no sign or leading zero, got %q", name, most, raw)
	}
	return n, nil
}

// ErrNoBundle reports a bundle file that holds no JSON value.
var ErrNoBundle = errors.New("attest: the file holds no bundle")

// AttestationDigest returns the §4.7.11 attestation digest of a bundle: the
// SHA-256 digest of its bytes as stored, written sha256:<hex>.
//
// Spec: §4.7.11
func AttestationDigest(bundle []byte) string {
	return FileDigest(bundle)
}

// BundleFileName returns the name `podium attest import` gives a bundle:
// the 64 lowercase hexadecimal digits of its attestation digest followed by
// .sigstore.json. The name leaves out the sha256: prefix, because : is not
// valid in a Windows file name.
//
// Spec: §4.7.11, §7.3.5
func BundleFileName(bundle []byte) string {
	sum := sha256.Sum256(bundle)
	return hex.EncodeToString(sum[:]) + BundleFileSuffix
}

// IsBundleFileName reports whether name is the name of a bundle file.
//
// Spec: §4.7.11
func IsBundleFileName(name string) bool {
	return strings.HasSuffix(name, BundleFileSuffix)
}

// SplitBundles returns the bundles that raw holds: one bundle, or several in
// the JSON Lines format that GitHub's attestation action writes. It reads raw
// as a sequence of JSON values and returns each value's bytes without the
// white space around it, which is the form `podium attest import` writes. A
// file that is not such a sequence, and one that holds no value, returns an
// error. Each value is returned as it was written, so a caller applies the
// §4.7.10 JSON rule through the bundle parse.
//
// Spec: §7.3.5
func SplitBundles(raw []byte) ([][]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var out [][]byte
	for {
		var v json.RawMessage
		err := dec.Decode(&v)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("attest: value %d is not JSON: %w", len(out)+1, err)
		}
		out = append(out, bytes.TrimSpace(v))
	}
	if len(out) == 0 {
		return nil, ErrNoBundle
	}
	return out, nil
}
