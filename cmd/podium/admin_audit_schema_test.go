package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/audit"
)

// Spec: §8.6 (Audit schema version), §13.12 — an offline audit rewrite runs
// in a process whose version is 2 under PODIUM_AUDIT_SCHEMA=2 and 1 otherwise,
// and a setting other than 2 is refused.
func TestOpenOfflineAuditFile_SchemaVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	for _, c := range []struct {
		setting string
		want    int
	}{{"", audit.SchemaVersion}, {"2", audit.SchemaVersion2}} {
		t.Setenv("PODIUM_AUDIT_SCHEMA", c.setting)
		s, err := openOfflineAuditFile(path)
		if err != nil || s.Version() != c.want {
			t.Errorf("setting %q: version %d, %v; want %d", c.setting, s.Version(), err, c.want)
		}
	}
	t.Setenv("PODIUM_AUDIT_SCHEMA", "1")
	if _, err := openOfflineAuditFile(path); err == nil || !strings.HasPrefix(err.Error(), "config.invalid: PODIUM_AUDIT_SCHEMA") {
		t.Errorf("PODIUM_AUDIT_SCHEMA=1: %v, want config.invalid naming the setting", err)
	}
}
