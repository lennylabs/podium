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
	return fmt.Errorf("config.store_from_newer_release: the store %s records %s, above this build's floor level %s (podium %s), so %s and this build cannot run on it; %s, or restore the backup taken before the upgrade to that release and run this build on the restored store; this run wrote nothing",
		label, floor.Subject(), floor.Level, buildinfo.Version, written, remedy)
}

// floorRecorder is the store surface recordRollbackFloor writes through.
type floorRecorder interface {
	SetDataMigrationApplied(ctx context.Context, name string, applied bool) error
}

// recordRollbackFloor records the build's §13.4 rollback floor, leaving a
// present record as it is. A start calls it after its refusals that precede
// the stored-value rewrite and before that rewrite, the package digest fill,
// and the repo form rewrite write anything, so a refused start records no
// floor and a serving start always holds one. A key-migration part records
// the floor in its own transaction, which makes this call a no-op after a
// start that committed one.
//
// Spec: §13.4 (Rollback floors)
func recordRollbackFloor(ctx context.Context, st floorRecorder) error {
	if err := st.SetDataMigrationApplied(ctx, store.FloorRecord(), true); err != nil {
		return fmt.Errorf("rollback floor: record %s: %w", store.FloorRecord(), err)
	}
	return nil
}
