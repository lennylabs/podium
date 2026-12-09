package serverboot

import (
	"context"
	"errors"
	"fmt"

	"github.com/lennylabs/podium/internal/buildinfo"
	"github.com/lennylabs/podium/pkg/store"
)

// OpenStoreError renders a failed open of the store named label. An open
// that the §13.4 floor check refused becomes config.store_from_newer_release
// with the floor, the build's floor level and version, and the remedies; any
// other failure is wrapped with op. The registry start, the layer-keys and
// sign-stored-rows commands, the SCIM admin commands, and podium admin
// migrate-to-standard report through it.
//
// Spec: §13.4 (Rollback floors), §6.10
func OpenStoreError(label, op string, err error) error {
	var floor *store.FloorError
	if !errors.As(err, &floor) {
		return fmt.Errorf("%s: %w", op, err)
	}
	remedy := fmt.Sprintf("run a release at or above %s", floor.Highest)
	written := fmt.Sprintf("a release at or above %s has written it", floor.Highest)
	if floor.Highest == "" {
		remedy = "run the release that recorded it"
		written = "a release this build does not know has written it"
	}
	return fmt.Errorf("config.store_from_newer_release: the store %s records %s (podium %s), so %s and this build cannot run on it; %s, or restore the backup taken before the upgrade to that release and run this build on the restored store; this run wrote nothing",
		label, floor.Subject(), buildinfo.Version, written, remedy)
}

// floorRecorder is the store surface recordRollbackFloor writes through.
type floorRecorder interface {
	RecordRollbackFloor(ctx context.Context, auditMarker bool) error
}

// recordRollbackFloor records the build's §13.4 rollback floor, leaving a
// present record as it is. The stored-value rewrite calls it before its first
// write, and a start calls it again after its last refusal and before the
// package digest fill, the repo form rewrite, and the ingest write anything,
// so a refused start records no floor and a serving start always holds one. A key-migration part records
// the floor in its own transaction, which makes this call a no-op after a
// start that committed one. With auditMarker set, or on a store that was new
// at open, the same transaction records the §8.6 audit marker.
//
// Spec: §8.6 (Audit schema version), §13.4 (Rollback floors)
func recordRollbackFloor(ctx context.Context, st floorRecorder, auditMarker bool) error {
	if err := st.RecordRollbackFloor(ctx, auditMarker); err != nil {
		return fmt.Errorf("rollback floor: record %s: %w", store.FloorRecord(), err)
	}
	return nil
}
