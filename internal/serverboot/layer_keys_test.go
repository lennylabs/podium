package serverboot

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/store"
)

// keyMigrationStore answers MigrateKeys with err and records what the call
// allowed.
type keyMigrationStore struct {
	store.Store
	err     error
	allowed []bool
}

func (s *keyMigrationStore) MigrateKeys(_ context.Context, allow bool, _ store.VectorKeyTarget) (store.KeyMigrationReport, error) {
	s.allowed = append(s.allowed, allow)
	if s.err != nil {
		return store.KeyMigrationReport{}, s.err
	}
	return store.KeyMigrationReport{Parts: []store.KeyPart{{Record: "layer-keys-1"}, {Record: "layer-keys-1/public", Changes: []string{"vector_pending key"}}}}, nil
}

// Spec: §13.4 (Key migrations), §6.10 — a start allows the key migration to
// change the store only on the SQLite store in the signing key file's
// directory with a bound listener; a refused part outside it is reported as
// config.layer_keys_migration_required naming the command, one on that store
// whose listener did not bind as the bind failure, and a store from a newer
// release as config.store_from_newer_release naming the record and the
// restore.
func TestKeyMigrationsAtStart(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PODIUM_SIGN_KEY_PATH", filepath.Join(dir, "sign.key"))
	inDir := &Config{storeType: "sqlite", sqlitePath: filepath.Join(dir, "podium.db")}
	outside := &Config{storeType: "postgres"}
	required := &store.KeyMigrationRequiredError{Parts: []store.KeyPart{{Record: "layer-keys-1/acme", Changes: []string{"manifests key"}}}}
	newer := &store.NewerReleaseError{Records: []string{"layer-copies-1"}}
	bindErr := errors.New("address already in use")
	var got []string
	for _, c := range []struct {
		name    string
		cfg     *Config
		err     error
		bindErr error
	}{
		{"in the key directory", inDir, nil, nil},
		{"in the key directory, unbound", inDir, required, bindErr},
		{"outside", outside, required, nil},
		{"newer", outside, newer, nil},
		{"other", outside, errors.New("db down"), nil},
	} {
		st := &keyMigrationStore{err: c.err}
		err := keyMigrationsAtStart(context.Background(), st, c.cfg, store.VectorKeyTarget{}, c.bindErr, "127.0.0.1:8080")
		got = append(got, fmt.Sprintf("%s: allowed=%v err=%v", c.name, st.allowed, err))
	}
	view := strings.Join(got, "\n")
	for _, want := range []string{
		"in the key directory: allowed=[true] err=<nil>",
		"in the key directory, unbound: allowed=[false] err=serve: bind 127.0.0.1:8080: address already in use",
		"outside: allowed=[false] err=config.layer_keys_migration_required: the store postgres",
		"podium-server layer-keys migrate, or podium admin layer-keys migrate",
		"Parts that must change: layer-keys-1/acme (manifests key)",
		"newer: allowed=[false] err=config.store_from_newer_release: the store postgres records the key migration layer-copies-1",
		"restore the backup taken before the upgrade",
		"other: allowed=[false] err=key migration: db down",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("start key migrations:\n%s\nmissing %q", view, want)
		}
	}
}

// Spec: §13.4 (Key migrations) — layer-keys takes the one subcommand migrate;
// a help request exits 0 with the usage text, any other argument list is a
// usage error that exits 2 before the configuration is read, and any other
// failure exits 1.
func TestLayerKeysArgumentsAndExitCodes(t *testing.T) {
	var out bytes.Buffer
	var got []string
	for _, args := range [][]string{nil, {"migrate", "now"}, {"upgrade"}, {"--help"}} {
		err := runLayerKeys(context.Background(), args, &out)
		var stderr bytes.Buffer
		code := LayerKeysExitCode(&stderr, err)
		got = append(got, fmt.Sprintf("%q usage=%v help=%v code=%d usage-text=%v", args, errors.Is(err, ErrLayerKeysUsage),
			errors.Is(err, flag.ErrHelp), code, strings.Contains(stderr.String(), "usage: layer-keys migrate")))
	}
	var stderr bytes.Buffer
	got = append(got, fmt.Sprintf("nil=%d other=%d", LayerKeysExitCode(&stderr, nil), LayerKeysExitCode(&stderr, errors.New("db down"))))
	want := strings.Join([]string{
		`[] usage=true help=false code=2 usage-text=true`,
		`["migrate" "now"] usage=true help=false code=2 usage-text=true`,
		`["upgrade"] usage=true help=false code=2 usage-text=true`,
		`["--help"] usage=false help=true code=0 usage-text=true`,
		`nil=0 other=1`,
	}, "\n")
	if strings.Join(got, "\n") != want || out.Len() != 0 {
		t.Errorf("layer-keys arguments:\n%s\nwant:\n%s\nstdout %q", strings.Join(got, "\n"), want, out.String())
	}
}

// Spec: §13.4 (Key migrations) — the command runs every missing part with
// changes allowed and prints one line per part and a summary; a store from a
// newer release is refused with config.store_from_newer_release.
func TestLayerKeysMigrateRun(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PODIUM_REGISTRY_STORE", "sqlite")
	t.Setenv("PODIUM_SQLITE_PATH", filepath.Join(dir, "podium.db"))
	var out bytes.Buffer
	first := runLayerKeys(context.Background(), []string{"migrate"}, &out)
	second := runLayerKeys(context.Background(), []string{"migrate"}, &out)
	st, err := store.OpenSQLite(filepath.Join(dir, "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetDataMigrationApplied(context.Background(), "layer-copies-2", true); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	newer := runLayerKeys(context.Background(), []string{"migrate"}, &out)
	text := out.String()
	if first != nil || second != nil || !strings.Contains(text, "layer-keys: layer-keys-1: record only") ||
		!strings.Contains(text, "layer-keys: 0 part(s) committed") || newer == nil ||
		!strings.Contains(newer.Error(), "config.store_from_newer_release") {
		t.Errorf("migrate runs: %v %v newer=%v\n%s", first, second, newer, text)
	}
}

// Spec: §13.4 (Key migrations) — layer-keys migrate reads the configuration a
// registry start reads and fails, writing nothing, on a configuration the
// start refuses and on a store it cannot open.
func TestLayerKeysMigrateConfigurationFailures(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PODIUM_REGISTRY_STORE", "postgres")
	t.Setenv("PODIUM_POSTGRES_DSN", "")
	var out bytes.Buffer
	config := runLayerKeys(context.Background(), []string{"migrate"}, &out)
	t.Setenv("PODIUM_REGISTRY_STORE", "sqlite")
	t.Setenv("PODIUM_SQLITE_PATH", "/dev/null/podium.db")
	open := runLayerKeys(context.Background(), []string{"migrate"}, &out)
	if config == nil || !strings.Contains(config.Error(), "PODIUM_POSTGRES_DSN") || open == nil ||
		!strings.Contains(open.Error(), "open store") || out.Len() != 0 {
		t.Errorf("configuration failures: config=%v open=%v stdout=%q", config, open, out.String())
	}
}

// Spec: §13.4 (Key migrations) — layer-keys migrate opens neither the vector
// backend nor the embedding provider, so it runs without the embedding
// provider's API key, without PODIUM_NO_EMBEDDINGS, and with the semantic
// overlap check on, which a registry start with the same configuration
// refuses.
func TestLayerKeysMigrateNeedsNoEmbeddingConfiguration(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PODIUM_REGISTRY_STORE", "sqlite")
	t.Setenv("PODIUM_SQLITE_PATH", filepath.Join(dir, "podium.db"))
	t.Setenv("PODIUM_VECTOR_BACKEND", "pgvector")
	t.Setenv("PODIUM_PGVECTOR_DSN", "")
	t.Setenv("PODIUM_EMBEDDING_PROVIDER", "openai")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("PODIUM_NO_EMBEDDINGS", "")
	t.Setenv("PODIUM_LINT_SEMANTIC_OVERLAP", "on")
	if _, err := loadBootConfig(); err == nil || !strings.Contains(err.Error(), "OPENAI_API_KEY") {
		t.Fatalf("start configuration: err = %v, want the missing OPENAI_API_KEY", err)
	}
	var out bytes.Buffer
	if err := runLayerKeys(context.Background(), []string{"migrate"}, &out); err != nil ||
		!strings.Contains(out.String(), "layer-keys: layer-keys-1:") {
		t.Errorf("migrate without embedding configuration: %v\n%s", err, out.String())
	}
}
