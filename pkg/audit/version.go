package audit

import (
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
)

// SchemaVersion2 is the §8.1 record format whose hash and prev_hash are
// SHA-384 values of 96 hexadecimal digits. Its members are those of
// SchemaVersion.
//
// Spec: §8.1, §8.6
const SchemaVersion2 = 2

// SchemaEnv names the setting that moves a process's audit stream to
// SchemaVersion2 and, on the registry, records the audit marker.
//
// Spec: §6.2, §8.6, §13.12
const SchemaEnv = "PODIUM_AUDIT_SCHEMA"

// v2Digits is the length of a v2 hash in hexadecimal digits.
const v2Digits = 2 * sha512.Size384

// ParseSchemaSetting reads the PODIUM_AUDIT_SCHEMA value. An empty value
// returns 0, which leaves the version to the other §8.6 rules, and the value
// 2 returns SchemaVersion2. Every other value, 1 and white space included,
// is refused with config.invalid naming the variable, because the setting
// only ever raises the version.
//
// Spec: §6.2, §13.12
func ParseSchemaSetting(raw string) (int, error) {
	switch raw {
	case "":
		return 0, nil
	case "2":
		return SchemaVersion2, nil
	}
	return 0, fmt.Errorf("config.invalid: %s takes the value 2 or no value, got %q", SchemaEnv, raw)
}

// ProcessSchema is the audit version a process asks for: 2 when
// PODIUM_AUDIT_SCHEMA is 2 or the process runs under the cnsa2 profile, and
// 0, which leaves the version to the other §8.6 rules, otherwise. A
// PODIUM_AUDIT_SCHEMA value ParseSchemaSetting refuses is refused under
// every profile.
//
// Spec: §8.6 (Audit schema version), §13.12
func ProcessSchema(raw string, cnsa2 bool) (int, error) {
	v, err := ParseSchemaSetting(raw)
	if err != nil || !cnsa2 {
		return v, err
	}
	return SchemaVersion2, nil
}

// recordVersion returns the version a record hashes under: a record without
// schema_version, or with 1, is v1.
//
// Spec: §8.6
func recordVersion(schemaVersion int) int {
	if schemaVersion <= SchemaVersion {
		return SchemaVersion
	}
	return schemaVersion
}

// chainDigest returns the hexadecimal hash of body followed by prev under the
// version's algorithm: SHA-256 for v1 and SHA-384 for v2. Callers pass a
// version of 1 or 2; verification refuses a higher version before it hashes.
//
// Spec: §8.6
func chainDigest(version int, body []byte, prev string) string {
	msg := append(body, []byte(prev)...)
	if version >= SchemaVersion2 {
		sum := sha512.Sum384(msg)
		return hex.EncodeToString(sum[:])
	}
	sum := sha256.Sum256(msg)
	return hex.EncodeToString(sum[:])
}

// eventHash returns e's chain hash over prev under e's version.
func eventHash(e Event, prev string) string {
	return chainDigest(recordVersion(e.SchemaVersion), e.canonicalBody(), prev)
}
