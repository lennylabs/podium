package serverboot

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"strings"

	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// keyMigrationsAtStart runs the §13.4 key migrations a start may run, before
// anything else reads or writes the store. A part whose tables are already in
// the per-layer form writes only its record, so every start runs it. A part
// that must change a key, an index, or rows runs at a start only on the SQLite
// store in the directory of the signing key file, and only when the start's
// listener bound. Such a start whose listener did not bind runs no such part
// and reports the bind failure. A listener that did not bind usually means
// another registry process, often the previous release, holds the configured
// address and serves that file; rebuilding its tables under it would change
// the store a running process reads and writes. The §13.4 content-hash
// rewrite applies the same condition ("the first start of the new version
// that binds its listen address"). The check does not detect a process that
// serves the file on another address. Every other such start exits with
// config.layer_keys_migration_required and writes nothing. A store that
// records a key migration this build does not know is refused with
// config.store_from_newer_release.
//
// Spec: §13.4 (Key migrations), §6.10
func keyMigrationsAtStart(ctx context.Context, st store.Store, cfg *Config, vec store.VectorKeyTarget, bindErr error, configuredBind string) error {
	coLocated := false
	if keyPath, err := registrySigningKeyPath(envValue("PODIUM_SIGN_KEY_PATH")); err == nil {
		coLocated = keyCoLocatedWithStore(cfg, keyPath)
	}
	report, err := st.MigrateKeys(ctx, coLocated && bindErr == nil, vec)
	var required *store.KeyMigrationRequiredError
	switch {
	case errors.As(err, &required) && coLocated && bindErr != nil:
		return fmt.Errorf("serve: bind %s: %w", configuredBind, bindErr)
	case err != nil:
		return KeyMigrationError(storeLabel(cfg), err)
	}
	logKeyMigrationReport("registry start", report)
	return nil
}

// vectorKeyTarget returns the vector store as the vector-keys-1 migration
// reaches it. A collocated backend (pgvector, sqlite-vec) is changed in place;
// sqlite-vec shares the SQLite metadata store's file, so its parts' records
// join their transactions. A managed backend (Pinecone, Qdrant Cloud,
// Weaviate Cloud) is reached through the re-key work list in the metadata
// store, so the capture needs no connection to it. A configured collocated
// backend that the registry did not open, because it or the embedding
// provider failed or no embedding provider is configured, is opened for the
// migration alone, with no schema setup, and closed by the returned func;
// when that open fails too, the target reports it unavailable, so the
// migration records no part whose vectors it did not change. No configured
// backend has no vector to change.
//
// Spec: §13.4 (Key migrations)
func vectorKeyTarget(cfg *Config, vec vector.Provider, openErr error) (store.VectorKeyTarget, func()) {
	shares := cfg.storeType == "sqlite" && cfg.sqlitePath != "" && cfg.sqlitePath != ":memory:"
	if km, ok := vec.(vector.KeyMigrator); ok {
		return store.VectorKeyTarget{Collocated: km, SharesDatabase: shares && vec.ID() == "sqlite-vec"}, func() {}
	}
	if _, ok := vector.OldIDsOf(vec); ok || isManagedVectorBackend(cfg.vectorBackend) {
		return store.VectorKeyTarget{Managed: true}, func() {}
	}
	var keys interface {
		vector.KeyMigrator
		Close() error
	}
	var err error
	switch {
	case vec != nil:
		return store.VectorKeyTarget{}, func() {}
	case cfg.vectorBackend == "pgvector":
		keys, err = vector.OpenPgVectorForKeys(cfg.pgvectorDSN)
	case cfg.vectorBackend == "sqlite-vec" && cfg.sqlitePath != "" && cfg.sqlitePath != ":memory:":
		keys, err = vector.OpenSQLiteVecForKeys(cfg.sqlitePath)
	default:
		return store.VectorKeyTarget{}, func() {}
	}
	if err != nil {
		if openErr != nil {
			err = fmt.Errorf("%w (the registry's own open: %v)", err, openErr)
		}
		return store.VectorKeyTarget{Unavailable: fmt.Errorf("the vector backend %s did not open: %w", cfg.vectorBackend, err)}, func() {}
	}
	return store.VectorKeyTarget{Collocated: keys, SharesDatabase: shares && cfg.vectorBackend == "sqlite-vec"}, func() { _ = keys.Close() }
}

// KeyMigrationError renders a refused key migration of the store named label
// with its §6.10 code and the operator's next step. The registry start, the
// layer-keys command, and podium admin migrate-to-standard report through it.
//
// Spec: §13.4 (Key migrations), §6.10
func KeyMigrationError(label string, err error) error {
	var required *store.KeyMigrationRequiredError
	var newer *store.NewerReleaseError
	switch {
	case errors.As(err, &newer):
		return fmt.Errorf("config.store_from_newer_release: the store %s records the key migration %s, which this release does not know, so a newer release has migrated it and this release cannot run on it; run that release, or restore the backup taken before the upgrade to that release and run this one on the restored store; this run wrote nothing",
			label, strings.Join(newer.Records, ", "))
	case errors.As(err, &required):
		var parts []string
		for _, p := range required.Parts {
			parts = append(parts, p.Record+" ("+strings.Join(p.Changes, ", ")+")")
		}
		return fmt.Errorf("config.layer_keys_migration_required: the store %s holds tables in the form a release before the per-layer keys wrote, and outside the SQLite store in the directory of the signing key file a start does not change them; with every registry process of the previous release stopped and the store backed up, run podium-server layer-keys migrate, or podium admin layer-keys migrate, and start the registry again; this start wrote nothing. Parts that must change: %s",
			label, strings.Join(parts, "; "))
	}
	return fmt.Errorf("key migration: %w", err)
}

// logKeyMigrationReport logs each part a run committed.
func logKeyMigrationReport(prefix string, report store.KeyMigrationReport) {
	for _, p := range report.Parts {
		if len(p.Changes) == 0 {
			log.Printf("%s: key migration part %s recorded; its tables were already in the per-layer form", prefix, p.Record)
			continue
		}
		log.Printf("%s: key migration part %s migrated: %s", prefix, p.Record, strings.Join(p.Changes, ", "))
	}
}

// ErrLayerKeysUsage marks a layer-keys invocation whose arguments do not
// parse. A dispatcher maps it to exit status 2 and every other error to 1.
var ErrLayerKeysUsage = errors.New("layer-keys: usage")

// LayerKeysUsage is the usage text a dispatcher prints on a usage error.
const LayerKeysUsage = `usage: layer-keys migrate

Run every part of the per-layer key migrations that the store lacks, in order,
and exit without binding a listen address. It reads the configuration a
registry start reads. Stop every registry process of the previous release and
back up the store before the first run; a run that stops partway is resumed by
the next run.
`

// RunLayerKeys is the layer-keys command that podium-server and podium admin
// both expose. Its one subcommand, migrate, runs every missing part of every
// key migration this build knows, changing keys, indexes, and rows wherever
// the store holds them, and prints one line per part it committed.
//
// Spec: §13.4 (Key migrations)
func RunLayerKeys(ctx context.Context, args []string) error {
	return runLayerKeys(ctx, args, os.Stdout)
}

// LayerKeysExitCode writes err to stderr and returns the command's exit
// status: 0 on success and on a help request, 2 with the usage text on a
// usage error, and 1 on any other error.
func LayerKeysExitCode(stderr io.Writer, err error) int {
	if err == nil {
		return 0
	}
	if errors.Is(err, flag.ErrHelp) {
		_, _ = fmt.Fprint(stderr, LayerKeysUsage)
		return 0
	}
	_, _ = fmt.Fprintln(stderr, err)
	if errors.Is(err, ErrLayerKeysUsage) {
		_, _ = fmt.Fprint(stderr, LayerKeysUsage)
		return 2
	}
	return 1
}

// runLayerKeys is RunLayerKeys with the summary writer injected.
func runLayerKeys(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		return flag.ErrHelp
	}
	if len(args) != 1 || args[0] != "migrate" {
		return fmt.Errorf("%w: want the subcommand migrate and no other argument, got %q", ErrLayerKeysUsage, strings.Join(args, " "))
	}
	cfg, err := loadBootConfig()
	if err != nil {
		return err
	}
	st, err := openStore(cfg)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	if closer, ok := st.(io.Closer); ok {
		defer func() { _ = closer.Close() }()
	}
	vec, _, vecErr := openVectorAndEmbedder(cfg)
	if closer, ok := vec.(io.Closer); ok {
		defer func() { _ = closer.Close() }()
	}
	target, closeTarget := vectorKeyTarget(cfg, vec, vecErr)
	defer closeTarget()
	report, err := st.MigrateKeys(ctx, true, target)
	if err != nil {
		return KeyMigrationError(storeLabel(cfg), err)
	}
	for _, p := range report.Parts {
		changes := "record only"
		if len(p.Changes) > 0 {
			changes = strings.Join(p.Changes, ", ")
		}
		_, _ = fmt.Fprintf(stdout, "layer-keys: %s: %s\n", p.Record, changes)
	}
	_, _ = fmt.Fprintf(stdout, "layer-keys: %d part(s) committed; every key migration of this release is recorded on %s\n",
		len(report.Parts), storeLabel(cfg))
	return nil
}
