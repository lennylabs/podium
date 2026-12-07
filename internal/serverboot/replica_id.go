package serverboot

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"unicode"
)

// replicaNameEnv names the §13.12 setting that names a replica in the run
// claims it wins.
const replicaNameEnv = "PODIUM_REPLICA_NAME"

// maxReplicaNameBytes is the longest PODIUM_REPLICA_NAME the registry accepts.
const maxReplicaNameBytes = 128

// replicaNameConfig is the §13.12 replica name from PODIUM_REPLICA_NAME. err
// holds a value that is too long or holds a control character; validate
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
	if len(raw) > maxReplicaNameBytes || strings.IndexFunc(raw, unicode.IsControl) >= 0 {
		return replicaNameConfig{source: replicaNameEnv,
			err: fmt.Errorf("config.invalid: %s must be at most %d bytes with no control character", replicaNameEnv, maxReplicaNameBytes)}
	}
	return replicaNameConfig{name: raw, source: replicaNameEnv}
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
	return newReplicaID()
}

// newReplicaID returns the default replica name: the host name and an
// identifier the process generates at its start, so two processes on one host
// differ. A host name the system cannot report reads as "unknown".
//
// Spec: §13.1.3
func newReplicaID() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "unknown"
	}
	var b [4]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never returns an error
	return host + "/" + hex.EncodeToString(b[:])
}
