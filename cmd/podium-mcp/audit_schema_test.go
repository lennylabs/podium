package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/audit"
)

// Spec: §6.2, §8.6 (Audit schema version) — the local stream writes v1 with
// no setting and v2 under PODIUM_AUDIT_SCHEMA=2; a setting other than 2 is
// refused with config.invalid naming it, and it is checked only while
// PODIUM_AUDIT_SINK enables the stream.
func TestNewAuditSink_SchemaVersion(t *testing.T) {
	open := func(t *testing.T, setting string, sinkSet bool) (*audit.Stream, error) {
		t.Setenv("PODIUM_AUDIT_SCHEMA", setting)
		return newAuditSink(&config{auditSink: filepath.Join(t.TempDir(), "mcp.log"), auditSinkSet: sinkSet}, nil)
	}
	plain, err := open(t, "", true)
	if err != nil || plain.Version() != audit.SchemaVersion {
		t.Fatalf("no setting: %v, %v; want version 1", plain.Version(), err)
	}
	set, err := open(t, "2", true)
	if err != nil || set.Version() != audit.SchemaVersion2 {
		t.Fatalf("PODIUM_AUDIT_SCHEMA=2: %v, %v; want version 2", set.Version(), err)
	}
	if _, err := open(t, "1", true); err == nil || !strings.HasPrefix(err.Error(), "config.invalid: PODIUM_AUDIT_SCHEMA") {
		t.Errorf("PODIUM_AUDIT_SCHEMA=1: %v, want config.invalid naming the setting", err)
	}
	if stream, err := open(t, "1", false); stream != nil || err != nil {
		t.Errorf("no local stream: %v, %v; want the setting unchecked", stream, err)
	}
}
