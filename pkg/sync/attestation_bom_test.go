package sync

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/lennylabs/podium/pkg/attest"
)

// encodeText returns s in the encoding yaml.v3 detects from its mark.
func encodeText(s, encoding string) []byte {
	if encoding == "utf-8" {
		return []byte(s)
	}
	var order binary.AppendByteOrder = binary.LittleEndian
	if encoding == "utf-16be" {
		order = binary.BigEndian
	}
	var out []byte
	for _, u := range utf16.Encode([]rune(s)) {
		out = order.AppendUint16(out, u)
	}
	return out
}

// Spec: §7.5.2 (defaults.attestation), §7.6.3 — yaml.v3 strips one byte
// order mark at the start of a stream and misreads the columns after a
// second one, so that "\ufeff\ufeffx: 1\ndefaults: ..." reads no defaults.
// The readers refuse a second mark in every encoding that yaml.v3 reads, as
// the SDKs do, and read a file with one mark.
func TestReadAttestationBlock_SecondByteOrderMark(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "sync.yaml")
	for _, encoding := range []string{"utf-8", "utf-16le", "utf-16be"} {
		for _, body := range []string{
			"defaults:\n  attestation:\n    policy: require\n",
			"x: 1\ndefaults:\n  attestation:\n    policy: require\n",
		} {
			if err := os.WriteFile(path, encodeText("\ufeff"+body, encoding), 0o600); err != nil {
				t.Fatal(err)
			}
			if b, err := ReadAttestationBlock(path); err != nil || b == nil || b.Policy != attest.ModeRequire {
				t.Errorf("%s, one mark, %q: %+v, %v; want require", encoding, body, b, err)
			}
			doubled := encodeText("\ufeff\ufeff"+body, encoding)
			if err := os.WriteFile(path, doubled, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := ReadAttestationBlock(path); err == nil || !strings.HasPrefix(err.Error(), attest.CodePolicyUnavailable) {
				t.Errorf("%s, two marks, %q: %v; want %s", encoding, body, err, attest.CodePolicyUnavailable)
			}
			if err := CheckRepeatedKeys(doubled); err == nil {
				t.Errorf("%s, two marks, %q: CheckRepeatedKeys admits the file", encoding, body)
			}
		}
	}
}
