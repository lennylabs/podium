package serverboot

import (
	"crypto/rand"
	"encoding/hex"
	"os"
)

// newReplicaID returns the name a registry process records as the holder of
// the §13.1.3 run claims it wins: its host name and an identifier it
// generates at its start, so two processes on one host differ. A host name
// the system cannot report reads as "unknown".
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
