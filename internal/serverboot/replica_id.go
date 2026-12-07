package serverboot

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"
)

// replicaNameEnv names the §13.12 setting that names a replica in the run
// claims it wins.
const replicaNameEnv = "PODIUM_REPLICA_NAME"

// maxReplicaNameBytes is the longest PODIUM_REPLICA_NAME the registry accepts.
const maxReplicaNameBytes = 128

// replicaNameConfig is the §13.12 replica name from PODIUM_REPLICA_NAME. err
// holds a value that is too long, is not UTF-8, or holds a control or format
// character; validate
// refuses the start with it, and `podium config show --server` reports it.
type replicaNameConfig struct {
	name   string
	source string
	err    error
}

// replicaNameFromEnv reads PODIUM_REPLICA_NAME through getenv. Surrounding
// white space is removed, and an empty value counts as unset.
//
// Spec: §13.1.3, §13.12
func replicaNameFromEnv(getenv func(string) string) replicaNameConfig {
	raw := strings.TrimSpace(getenv(replicaNameEnv))
	if raw == "" {
		return replicaNameConfig{source: "default"}
	}
	if !validReplicaName(raw) {
		return replicaNameConfig{source: replicaNameEnv,
			err: fmt.Errorf("config.invalid: %s must be valid UTF-8 of at most %d bytes with no control or format character", replicaNameEnv, maxReplicaNameBytes)}
	}
	return replicaNameConfig{name: raw, source: replicaNameEnv}
}

// validReplicaName reports whether name fits the §13.12 rule: at most 128
// bytes of valid UTF-8 with no control character (Cc) and no format character
// (Cf). Postgres refuses a string that is not UTF-8, so such a name would fail
// every claim, and a format character such as U+202E reorders the log line
// that names the replica.
//
// Spec: §13.12
func validReplicaName(name string) bool {
	if len(name) > maxReplicaNameBytes || !utf8.ValidString(name) {
		return false
	}
	return strings.IndexFunc(name, func(r rune) bool { return unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Cf, r) }) < 0
}

// display is the value `podium config show` prints. An invalid value is not
// echoed, because it can hold control characters.
func (c replicaNameConfig) display() string {
	switch {
	case c.err != nil:
		return "(invalid)"
	case c.name == "":
		return "(host name and a generated identifier)"
	default:
		return c.name
	}
}

// resolve returns the name the process records as the holder of the §13.1.3
// run claims it wins: the configured name, or newReplicaID when none is set.
//
// Spec: §13.1.3
func (c replicaNameConfig) resolve() string {
	if c.name != "" {
		return c.name
	}
	return newReplicaID(os.Hostname)
}

// newReplicaID returns the default replica name: the host name and an
// identifier the process generates at its start, so two processes on one host
// differ. A host name the system cannot report reads as "unknown".
//
// Spec: §13.1.3
func newReplicaID(hostname func() (string, error)) string {
	host, err := hostname()
	if err != nil || host == "" {
		host = "unknown"
	}
	var b [4]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never returns an error
	return host + "/" + hex.EncodeToString(b[:])
}
