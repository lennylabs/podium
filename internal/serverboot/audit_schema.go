package serverboot

import (
	"context"
	"fmt"
	"log"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/store"
)

// auditMarkerReader is the store surface the audit version decision reads.
type auditMarkerReader interface {
	NewAtOpen() bool
	DataMigrationApplied(ctx context.Context, name string) (bool, error)
}

// configuredAuditSchema is the audit version the configuration asks for: 2
// under PODIUM_AUDIT_SCHEMA=2 or the cnsa2 profile, and 0, which asks for
// nothing, otherwise.
//
// Spec: §8.6 (Audit schema version), §13.12
func configuredAuditSchema(cfg *Config) int {
	if cfg.cryptoProfile.CNSA2() {
		return audit.SchemaVersion2
	}
	return cfg.auditSchema
}

// auditSchemaAtOpen decides the §8.6 audit version of a run that opened st,
// after the open and before the run opens its audit stream or writes
// anything: 2 when the configuration asks for it, when the store was new at
// open, or when the store holds the audit marker, and 1 otherwise. A marker
// that cannot be read refuses the run rather than lowering its version.
//
// Spec: §8.6 (Audit schema version)
func auditSchemaAtOpen(ctx context.Context, st auditMarkerReader, cfg *Config) (int, error) {
	if configuredAuditSchema(cfg) >= audit.SchemaVersion2 || st.NewAtOpen() {
		return audit.SchemaVersion2, nil
	}
	marked, err := st.DataMigrationApplied(ctx, store.DeploymentMarkerAuditSchema2)
	if err != nil {
		return 0, fmt.Errorf("audit schema: read the audit marker %s: %w", store.DeploymentMarkerAuditSchema2, err)
	}
	if marked {
		return audit.SchemaVersion2, nil
	}
	return audit.SchemaVersion, nil
}

// auditMarkerWanted reports whether the run records the audit marker with
// its floor record: its stream writes v2, whether the store, the setting, or
// the stream's file destination set it, so a deployment moved to v2 stays on
// v2 when the setting is removed.
//
// Spec: §8.6 (Audit schema version)
func auditMarkerWanted(stream *audit.Stream) bool {
	return stream.Version() >= audit.SchemaVersion2
}

// logAuditSchema logs the record version the stream writes, so an operator
// can tell which schema the deployment's receivers get.
func logAuditSchema(prefix string, stream *audit.Stream) {
	log.Printf("%s: audit records use schema version %d (audit-event.v%d)", prefix, stream.Version(), stream.Version())
}
