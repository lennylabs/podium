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

// KeyMigrationError renders a refused key migration of the store named label
// with its §6.10 code and the operator's next step. The registry start, the
// layer-keys command, and podium admin migrate-to-standard report through it.
//
// Spec: §13.4 (Key migrations), §6.10
func KeyMigrationError(label string, err error) error {
	var required *store.KeyMigrationRequiredError
	var newer *store.NewerReleaseError
	var unreachable *store.VectorUnavailableError
	switch {
	case errors.As(err, &unreachable):
		return fmt.Errorf("config.vector_store_unavailable: the key migration part %s of the store %s cannot run: %v; a part is recorded only after the run has checked every database where the key migration looks for a vector table, so this run wrote nothing; make the database reachable, or correct or unset the variable that names it, such as PODIUM_PGVECTOR_DSN, when the deployment keeps no vector table there",
			unreachable.Record, label, unreachable.Err)
	case errors.As(err, &newer):
		return fmt.Errorf("config.store_from_newer_release: the store %s records the key migration %s, which this release does not know, so a newer release has migrated it and this release cannot run on it; run that release, or restore the backup taken before the upgrade to that release and run this one on the restored store; this run wrote nothing",
			label, strings.Join(newer.Records, ", "))
	case errors.As(err, &required):
		return fmt.Errorf("config.layer_keys_migration_required: the store %s holds tables in the form a release before the per-layer keys wrote, and outside the SQLite store in the directory of the signing key file a start does not change them; with every registry process of the previous release stopped and the store backed up, run podium-server layer-keys migrate, or podium admin layer-keys migrate, and start the registry again; this start wrote nothing. Parts that must change: %s",
			label, required.PartList())
	}
	return fmt.Errorf("key migration: %w", err)
}

// logKeyMigrationReport logs each part a run committed.
func logKeyMigrationReport(prefix string, report store.KeyMigrationReport) {
	for _, p := range report.Parts {
		if len(p.Changes) == 0 {
			log.Printf("%s: key migration part %s recorded; it checked its tables and found nothing to change", prefix, p.Record)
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

// withoutVectorSearch drops the vector backend, the embedding provider, and
// the semantic overlap check from a configuration the layer-keys command
// reads. The command makes no embedding request and reaches the collocated
// vector tables through the store's own databases (vectorKeyTarget), so a
// registry configured with an embedding provider migrates without that
// provider's API key and without PODIUM_NO_EMBEDDINGS.
//
// Spec: §13.4 (Key migrations)
func withoutVectorSearch(c *Config) {
	c.vectorBackend, c.embeddingProvider = "none", "none"
	c.embeddingProviderExplicit = false
	c.semanticOverlap.Enabled = false
}

// runLayerKeys is RunLayerKeys with the summary writer injected.
func runLayerKeys(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		return flag.ErrHelp
	}
	if len(args) != 1 || args[0] != "migrate" {
		return fmt.Errorf("%w: want the subcommand migrate and no other argument, got %q", ErrLayerKeysUsage, strings.Join(args, " "))
	}
	cfg, err := loadConfigWith(withoutVectorSearch)
	if err != nil {
		return err
	}
	st, err := openStore(cfg)
	if err != nil {
		return OpenStoreError(storeLabel(cfg), "open store", err)
	}
	if closer, ok := st.(io.Closer); ok {
		defer func() { _ = closer.Close() }()
	}
	target, closeTarget := vectorKeyTarget(cfg, nil)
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
