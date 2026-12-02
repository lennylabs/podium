package vector_test

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/lennylabs/podium/pkg/vector"
)

// Spec: §13.4 (Key migrations) — the migration-only open of sqlite-vec
// reports a file whose vec_index it cannot bring to the columns and the
// transitional index of the current schema, rather than handing the key
// migration a table it cannot change.
func TestOpenSQLiteVecForKeys_ReadOnlyFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes a read-only file")
	}
	for name, create := range map[string]string{
		"missing columns": `CREATE TABLE vec_index (tenant_id TEXT NOT NULL, artifact_id TEXT NOT NULL, version TEXT NOT NULL,
			rowid INTEGER NOT NULL, PRIMARY KEY (tenant_id, artifact_id, version))`,
		"missing index": `CREATE TABLE vec_index (tenant_id TEXT NOT NULL, artifact_id TEXT NOT NULL, version TEXT NOT NULL,
			rowid INTEGER NOT NULL, model_id TEXT NOT NULL DEFAULT '', layer TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (tenant_id, artifact_id, version))`,
	} {
		path := filepath.Join(t.TempDir(), "podium.db")
		db, err := sql.Open("sqlite3", path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(create); err != nil {
			t.Fatal(err)
		}
		_ = db.Close()
		if err := os.Chmod(path, 0o444); err != nil {
			t.Fatal(err)
		}
		v, err := vector.OpenSQLiteVecForKeys(path)
		if err == nil {
			_ = v.Close()
			t.Errorf("%s: opened a read-only file it cannot change", name)
		}
	}
}
