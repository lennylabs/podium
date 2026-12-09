package serverboot

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/internal/testharness/auditharness"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/version"
)

// bootFixture is one standalone boot the rehash tests drive: an isolated home,
// a sqlite store, a one-artifact layer path, and the address its last boot
// listened on.
type bootFixture struct {
	home       string
	sqlitePath string
	layerPath  string
	keyPath    string
	auditPath  string
	// postgresDSN, when set, names the Postgres database the fixture's
	// registry stores into in place of sqlitePath (audit_schema_test.go).
	postgresDSN string
	// addr is the address the last successful boot listened on, which
	// bootWith reads from run's log before it calls serving, or the address
	// holdBind holds. A boot that fails before serving leaves it unchanged.
	addr string
}

func newBootFixture(t *testing.T) *bootFixture {
	t.Helper()
	home := t.TempDir()
	layerPath := filepath.Join(home, "registry")
	testharness.WriteTree(t, layerPath, testharness.WriteTreeOption{
		Path:    "alpha/ARTIFACT.md",
		Content: artifactBody,
	})
	f := &bootFixture{
		home:       home,
		sqlitePath: filepath.Join(home, "podium.db"),
		layerPath:  layerPath,
		keyPath:    filepath.Join(home, "registry-signing.key"),
		auditPath:  filepath.Join(home, "audit.log"),
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PODIUM_CONFIG_FILE", "")
	t.Setenv("PODIUM_POSTGRES_DSN", "")
	t.Setenv("PODIUM_S3_ENDPOINT", "")
	t.Setenv("PODIUM_REGISTRY_STORE", "sqlite")
	t.Setenv("PODIUM_SQLITE_PATH", f.sqlitePath)
	t.Setenv("PODIUM_LAYER_PATH", layerPath)
	t.Setenv("PODIUM_AUDIT_LOG_PATH", f.auditPath)
	// Port 0: run binds a port the kernel picks and holds it from then on.
	// A port a test picked, released, and passed to run could be taken by
	// another listener in between, whose /healthz answer bootWith would read
	// as this registry being ready.
	t.Setenv("PODIUM_BIND", "127.0.0.1:0")
	// The registry signs by default (§13.10), so a fixture that is not about
	// signing turns it off; a case that signs sets registry-key and its key.
	t.Setenv("PODIUM_SIGN", "none")
	t.Setenv("PODIUM_SIGN_KEY_PATH", "")
	return f
}

// syncBuffer collects log output from run's own goroutine and the background
// daemons it starts, which write concurrently.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// boot runs one full start and returns everything the standard logger emitted
// during it together with run's error. A start that is refused returns its
// error without waiting for a listener that never answers.
func (f *bootFixture) boot(t *testing.T) (string, error) {
	t.Helper()
	return f.bootWith(t, nil)
}

// bootWith is boot with a callback that runs once the registry answers
// /healthz and before the context is cancelled, so a case can make requests
// against the serving process.
func (f *bootFixture) bootWith(t *testing.T, serving func()) (string, error) {
	t.Helper()
	logs := &syncBuffer{}
	prev := log.Writer()
	log.SetOutput(logs)
	defer log.SetOutput(prev)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- run(ctx, func() {}) }()

	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-errc:
			return logs.String(), err
		default:
		}
		// healthOK's own readiness rule: the listener is open long
		// before the boot finishes, so readiness is /healthz answering
		// rather than a dial succeeding. The address comes from run's
		// listening line (listeningAddr).
		if addr := listeningAddr(logs); addr != "" && healthOK(addr, 200*time.Millisecond) {
			f.addr = addr
			if serving != nil {
				serving()
			}
			cancel()
			select {
			case err := <-errc:
				return logs.String(), err
			case <-time.After(20 * time.Second):
				t.Fatal("run did not return after the context was cancelled")
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("run neither bound its listener nor returned")
	return "", nil
}

// holdBind listens on a loopback port, points PODIUM_BIND and f.addr at it,
// and returns the listener, so the next boot's bind fails while the caller
// holds it.
func (f *bootFixture) holdBind(t *testing.T) net.Listener {
	t.Helper()
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("hold a bind address: %v", err)
	}
	f.addr = held.Addr().String()
	t.Setenv("PODIUM_BIND", f.addr)
	return held
}

// releaseBind closes the listener holdBind returned and points PODIUM_BIND
// back at port 0 for the next boot.
func (f *bootFixture) releaseBind(t *testing.T, held net.Listener) {
	t.Helper()
	if err := held.Close(); err != nil {
		t.Fatalf("release the bind address: %v", err)
	}
	t.Setenv("PODIUM_BIND", "127.0.0.1:0")
}

// openStoreDirect opens the fixture's sqlite store outside any server process,
// which is where the tests seed the previous release's state.
func (f *bootFixture) openStoreDirect(t *testing.T) *store.SQLite {
	t.Helper()
	st, err := store.OpenSQLite(f.sqlitePath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// downgradeRows moves every stored row back to the digest the previous release
// computed over its bytes, through RehashManifest with the framed hash as the
// compare value, and clears the completion record. sign re-mints each signed
// row's envelope over the pre-framing hash, as the previous release's ingest
// did. It runs while no server process holds the store.
func downgradeRows(t *testing.T, st store.Store, keyPath string) []store.ManifestRecord {
	t.Helper()
	ctx := context.Background()
	var signer interface {
		Sign(context.Context, string) (string, error)
	}
	if keyPath != "" {
		p, err := loadRegistrySigner(keyPath, true)
		if err != nil {
			t.Fatalf("load signing key: %v", err)
		}
		signer = p
	}
	tenants, err := st.ListTenants(ctx)
	if err != nil {
		t.Fatalf("list tenants: %v", err)
	}
	var out []store.ManifestRecord
	for _, tenant := range tenants {
		recs, err := st.ListManifestsIncludingDeleted(ctx, tenant.ID)
		if err != nil {
			t.Fatalf("list manifests: %v", err)
		}
		for _, rec := range recs {
			resources := map[string][]byte{}
			for _, ref := range rec.Resources {
				resources[ref.Path] = ref.Inline
			}
			old := "sha256:" + preFramingContentHash(rec.Frontmatter, rec.SkillRaw, resources)
			sig := ""
			if rec.Signature != "" && signer != nil {
				if sig, err = signer.Sign(ctx, old); err != nil {
					t.Fatalf("re-sign: %v", err)
				}
			}
			if err := st.RehashManifest(ctx, rec.TenantID, rec.Layer, rec.ArtifactID, rec.Version, rec.ContentHash, rec.Signature, old, sig); err != nil {
				t.Fatalf("downgrade %s: %v", rec.ArtifactID, err)
			}
			rec.ContentHash, rec.Signature = old, sig
			out = append(out, rec)
		}
	}
	if err := st.SetDataMigrationApplied(ctx, store.DataMigrationContentHashFraming, false); err != nil {
		t.Fatalf("clear marker: %v", err)
	}
	if len(out) == 0 {
		t.Fatal("the first start stored no row to downgrade")
	}
	return out
}

// writeEd25519KeyFile writes an Ed25519 key file at path, the key a release
// before 0.9.0 generated on first run. A case that models a store the previous
// release signed starts from it, because a registry now generates an
// ML-DSA-87 key (§13.12), which signs the content digest rather than the
// content hash the previous release's envelopes cover.
func writeEd25519KeyFile(t *testing.T, path string) {
	t.Helper()
	priv, err := sign.GenerateKey(sign.AlgorithmEd25519)
	if err != nil {
		t.Fatal(err)
	}
	if err := sign.WriteKeyFile(path, sign.KeyFile{Private: priv, Public: priv.Public()}); err != nil {
		t.Fatal(err)
	}
}

// verifyStoredRow verifies rec's stored envelope under key by the message its
// key covers: the content hash under an Ed25519 key and the content digest of
// the stored bytes under an ML-DSA-87 key (§4.7.9, §13.4).
func verifyStoredRow(key sign.RegistryManagedKey, rec store.ManifestRecord) error {
	resources := map[string][]byte{}
	for _, ref := range rec.Resources {
		resources[ref.Path] = ref.Inline
	}
	_, digest := version.CanonicalDigests(rec.Frontmatter, rec.SkillRaw, resources)
	_, err := key.VerifiedStoredKeyID(context.Background(), rec.ContentHash, digest, rec.Signature)
	return err
}

func framedHashOfRecord(rec store.ManifestRecord) string {
	resources := map[string][]byte{}
	for _, ref := range rec.Resources {
		resources[ref.Path] = ref.Inline
	}
	return "sha256:" + version.CanonicalContentHash(rec.Frontmatter, rec.SkillRaw, resources)
}

// Spec: §4.7.6, §8.1, §13.4 — run rewrites every stored row on the first start
// of this version that binds, before the bootstrap ingest, and signs and audits
// each row it rewrites. The ingest's own line is the assertion that the pass
// precedes it: an ingest that met a row still at the previous digest would
// report a conflict for it rather than counting it idempotent.
func TestRun_RehashesStoredRowsBeforeTheBootstrapIngest(t *testing.T) {
	f := newBootFixture(t)
	t.Setenv("PODIUM_SIGN", "registry-key")
	t.Setenv("PODIUM_SIGN_KEY_PATH", f.keyPath)
	writeEd25519KeyFile(t, f.keyPath)

	if _, err := f.boot(t); err != nil {
		t.Fatalf("first start: %v", err)
	}
	st := f.openStoreDirect(t)
	rows := downgradeRows(t, st, f.keyPath)
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	logs, err := f.boot(t)
	if err != nil {
		t.Fatalf("second start: %v", err)
	}
	after := f.openStoreDirect(t)
	ctx := context.Background()
	signer, serr := loadRegistrySigner(f.keyPath, true)
	if serr != nil {
		t.Fatalf("load signing key: %v", serr)
	}
	for _, seeded := range rows {
		rec, err := after.GetManifest(ctx, seeded.TenantID, seeded.Layer, seeded.ArtifactID, seeded.Version)
		if err != nil {
			t.Fatalf("get manifest: %v", err)
		}
		if got, want := rec.ContentHash, framedHashOfRecord(seeded); got != want {
			t.Errorf("%s content_hash = %s, want %s", rec.ArtifactID, got, want)
		}
		if err := verifyStoredRow(signer, rec); err != nil {
			t.Errorf("%s envelope does not verify under the configured key: %v", rec.ArtifactID, err)
		}
	}
	applied, err := after.DataMigrationApplied(ctx, store.DataMigrationContentHashFraming)
	if err != nil || !applied {
		t.Errorf("marker applied = %v (err %v), want true", applied, err)
	}
	auditLog, err := os.ReadFile(f.auditPath)
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	var systemSigned int
	for _, line := range strings.Split(string(auditLog), "\n") {
		if strings.Contains(line, "artifact.signed") && strings.Contains(line, `"identity":"system"`) {
			systemSigned++
		}
	}
	if systemSigned != len(rows) {
		t.Errorf("audit log holds %d system-caller artifact.signed lines, want %d", systemSigned, len(rows))
	}
	if !strings.Contains(logs, "idempotent="+strconv.Itoa(len(rows))) {
		t.Errorf("bootstrap ingest line does not count %d idempotent artifact(s); logs:\n%s", len(rows), logs)
	}
}

// Spec: §4.7.6, §13.4 — rewriting a signed row while no signer is configured
// would strand its envelope, so run refuses the start with the store as it was
// and the completion record unset.
func TestRun_RefusesToStrandAStoredSignature(t *testing.T) {
	f := newBootFixture(t)
	t.Setenv("PODIUM_SIGN", "registry-key")
	t.Setenv("PODIUM_SIGN_KEY_PATH", f.keyPath)
	if _, err := f.boot(t); err != nil {
		t.Fatalf("first start: %v", err)
	}
	st := f.openStoreDirect(t)
	rows := downgradeRows(t, st, f.keyPath)
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	t.Setenv("PODIUM_SIGN", "none")
	_, err := f.boot(t)
	if err == nil || !strings.Contains(err.Error(), "PODIUM_SIGN=none") {
		t.Fatalf("run = %v, want a refusal naming PODIUM_SIGN=none", err)
	}
	after := f.openStoreDirect(t)
	ctx := context.Background()
	for _, seeded := range rows {
		rec, gerr := after.GetManifest(ctx, seeded.TenantID, seeded.Layer, seeded.ArtifactID, seeded.Version)
		if gerr != nil {
			t.Fatalf("get manifest: %v", gerr)
		}
		if rec.ContentHash != seeded.ContentHash || rec.Signature != seeded.Signature {
			t.Errorf("%s was written by a refused start", rec.ArtifactID)
		}
	}
	applied, aerr := after.DataMigrationApplied(ctx, store.DataMigrationContentHashFraming)
	if aerr != nil || applied {
		t.Errorf("marker applied = %v (err %v), want false", applied, aerr)
	}
}

// Spec: §8.6, §13.12, §13.4 — each anchor refusal runs before the §13.4
// first-start rewrite and before the bootstrap ingest. Registry signing is on,
// so a refusal placed after the rewrite would re-sign the downgraded rows, set
// the completion record, and log the ingest.
func TestRun_AnchorKeyRefusalPrecedesTheRewrite(t *testing.T) {
	cases := []struct {
		name     string
		wantCode string
		// configure sets the anchor environment for the second start and
		// returns the anchor key path.
		configure func(t *testing.T, f *bootFixture) string
	}{
		{name: "shared", wantCode: "config.audit_anchor_key_shared", configure: func(t *testing.T, f *bootFixture) string {
			return f.keyPath
		}},
		{name: "unavailable", wantCode: "config.audit_anchor_key_unavailable", configure: func(t *testing.T, f *bootFixture) string {
			pub, _, err := ed25519.GenerateKey(rand.Reader)
			if err != nil {
				t.Fatalf("GenerateKey: %v", err)
			}
			path := filepath.Join(f.home, "public-only.key")
			if err := sign.WriteKeyFile(path, sign.KeyFile{Public: sign.PublicKey(pub)}); err != nil {
				t.Fatalf("WriteKeyFile: %v", err)
			}
			return path
		}},
		{name: "sink", wantCode: "config.audit_sink_unavailable", configure: func(t *testing.T, f *bootFixture) string {
			logDir := filepath.Join(f.home, "audit-dir")
			if err := os.Mkdir(logDir, 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PODIUM_AUDIT_LOG_PATH", logDir)
			return filepath.Join(f.home, "absent-audit.key")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newBootFixture(t)
			t.Setenv("PODIUM_SIGN", "registry-key")
			t.Setenv("PODIUM_SIGN_KEY_PATH", f.keyPath)
			if _, err := f.boot(t); err != nil {
				t.Fatalf("first start: %v", err)
			}
			st := f.openStoreDirect(t)
			rows := downgradeRows(t, st, f.keyPath)
			if err := st.Close(); err != nil {
				t.Fatalf("close store: %v", err)
			}

			anchorPath := tc.configure(t, f)
			t.Setenv("PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS", "60")
			t.Setenv("PODIUM_AUDIT_SIGNING_KEY_PATH", anchorPath)
			logs, err := f.boot(t)
			if err == nil || !strings.HasPrefix(err.Error(), tc.wantCode) {
				t.Fatalf("run = %v, want a %s refusal", err, tc.wantCode)
			}
			if tc.name == "sink" {
				if _, serr := os.Stat(anchorPath); !os.IsNotExist(serr) {
					t.Errorf("anchor key %s exists after a sink refusal (stat err %v)", anchorPath, serr)
				}
			}
			after := f.openStoreDirect(t)
			ctx := context.Background()
			for _, seeded := range rows {
				rec, gerr := after.GetManifest(ctx, seeded.TenantID, seeded.Layer, seeded.ArtifactID, seeded.Version)
				if gerr != nil {
					t.Fatalf("get manifest: %v", gerr)
				}
				if rec.ContentHash != seeded.ContentHash || rec.Signature != seeded.Signature {
					t.Errorf("%s was written by a refused start", rec.ArtifactID)
				}
			}
			applied, aerr := after.DataMigrationApplied(ctx, store.DataMigrationContentHashFraming)
			if aerr != nil || applied {
				t.Errorf("marker applied = %v (err %v), want false", applied, aerr)
			}
			if strings.Contains(logs, "ingested layer ") {
				t.Errorf("a refused start ran the bootstrap ingest; logs:\n%s", logs)
			}
		})
	}
}

// Spec: §8.3, §13.12 — a file destination that cannot be opened refuses the
// start with config.audit_sink_unavailable whatever the anchoring setting,
// so no registry runs with no audit stream. With anchoring on the refusal
// comes before the anchor key is read, so no key is generated.
func TestRun_UnopenableSinkRefusesWhateverAnchoring(t *testing.T) {
	for _, tc := range []struct {
		name     string
		interval string
	}{
		{name: "anchoring off", interval: "0"},
		{name: "anchoring on", interval: "60"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBootFixture(t)
			anchorKey := filepath.Join(f.home, "anchor", "audit.key")
			t.Setenv("PODIUM_AUDIT_LOG_PATH", f.home)
			t.Setenv("PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS", tc.interval)
			t.Setenv("PODIUM_AUDIT_SIGNING_KEY_PATH", anchorKey)
			logs, err := f.bootWith(t, func() { t.Error("the registry served with an unopenable audit file") })
			if err == nil || !strings.HasPrefix(err.Error(), "config.audit_sink_unavailable:") ||
				!strings.Contains(err.Error(), "PODIUM_AUDIT_LOG_PATH") || !strings.Contains(err.Error(), f.home) {
				t.Fatalf("run = %v, want a config.audit_sink_unavailable refusal naming PODIUM_AUDIT_LOG_PATH and %s", err, f.home)
			}
			if strings.Contains(logs, "warning: audit sink disabled") {
				t.Errorf("logs report a disabled sink rather than a refusal:\n%s", logs)
			}
			if _, statErr := os.Stat(anchorKey); !errors.Is(statErr, fs.ErrNotExist) {
				t.Errorf("anchor key %s exists or is unreadable (%v), want it absent", anchorKey, statErr)
			}
		})
	}
}

// downgradedSignedStore boots the fixture once with registry signing on and
// moves every stored row back to the previous release's signed digest, so the
// next start runs the §13.4 rewrite. Signing stays on for that start, under
// the previous release's Ed25519 key.
func downgradedSignedStore(t *testing.T, f *bootFixture) []store.ManifestRecord {
	t.Helper()
	t.Setenv("PODIUM_SIGN", "registry-key")
	t.Setenv("PODIUM_SIGN_KEY_PATH", f.keyPath)
	writeEd25519KeyFile(t, f.keyPath)
	if _, err := f.boot(t); err != nil {
		t.Fatalf("first start: %v", err)
	}
	st := f.openStoreDirect(t)
	rows := downgradeRows(t, st, f.keyPath)
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	return rows
}

// Spec: §13.12, §13.4 — every unusable audit configuration refuses the start
// with config.audit_sink_unavailable before the §13.4 first-start rewrite,
// the anchor key load, and the bootstrap ingest, so the refused start changes
// no stored row. A refusal placed after the rewrite would re-sign the
// downgraded rows and set the completion record.
//
// Matrix: §6.10 (config.audit_sink_unavailable)
func TestRun_AuditConfigRefusalPrecedesTheRewrite(t *testing.T) {
	const password = "pw-q8zr"
	cases := []struct {
		name string
		// configure sets the audit environment of the second start.
		configure func(t *testing.T, f *bootFixture)
		anchoring bool
		wantText  string
	}{
		{name: "unreadable headers file", wantText: "PODIUM_AUDIT_HEADERS_FILE", configure: func(t *testing.T, f *bootFixture) {
			t.Setenv("PODIUM_AUDIT_HEADERS_FILE", filepath.Join(f.home, "absent-headers"))
		}},
		{name: "zero queue bound", wantText: "PODIUM_AUDIT_QUEUE_MAX_BYTES", configure: func(t *testing.T, f *bootFixture) {
			t.Setenv("PODIUM_AUDIT_QUEUE_MAX_BYTES", "0")
		}},
		{name: "directory beside an HTTP destination", wantText: "PODIUM_AUDIT_LOG_PATH", configure: func(t *testing.T, f *bootFixture) {
			dir := filepath.Join(f.home, "audit-dir")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PODIUM_AUDIT_LOG_PATH", dir+",http://127.0.0.1:1/audit")
		}},
		{name: "userinfo URL with anchoring on", anchoring: true, wantText: "PODIUM_AUDIT_LOG_PATH", configure: func(t *testing.T, f *bootFixture) {
			t.Setenv("PODIUM_AUDIT_LOG_PATH", f.auditPath+",https://alice:"+password+"@127.0.0.1:1/audit")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newBootFixture(t)
			rows := downgradedSignedStore(t, f)
			tc.configure(t, f)
			anchorKey := filepath.Join(f.home, "absent-audit.key")
			t.Setenv("PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS", "0")
			if tc.anchoring {
				t.Setenv("PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS", "60")
				t.Setenv("PODIUM_AUDIT_SIGNING_KEY_PATH", anchorKey)
			}
			logs, err := f.boot(t)
			if err == nil || !strings.HasPrefix(err.Error(), "config.audit_sink_unavailable") || !strings.Contains(err.Error(), tc.wantText) {
				t.Fatalf("run = %v, want a config.audit_sink_unavailable refusal naming %s", err, tc.wantText)
			}
			f.assertStoreUnchanged(t, rows)
			if strings.Contains(logs, "ingested layer ") {
				t.Errorf("a refused start ran the bootstrap ingest; logs:\n%s", logs)
			}
			if !tc.anchoring {
				return
			}
			if _, statErr := os.Stat(anchorKey); !errors.Is(statErr, fs.ErrNotExist) {
				t.Errorf("anchor key %s exists or is unreadable (%v), want it absent", anchorKey, statErr)
			}
			if strings.Contains(err.Error(), password) {
				t.Errorf("the refusal echoes the URL password: %v", err)
			}
		})
	}
}

// auditGoroutines returns the goroutine stacks that hold a pkg/audit frame.
func auditGoroutines() []string {
	buf := make([]byte, 1<<20)
	n := runtime.Stack(buf, true)
	var out []string
	for _, g := range strings.Split(string(buf[:n]), "\n\n") {
		if strings.Contains(g, auditPackagePath+".") {
			out = append(out, g)
		}
	}
	return out
}

// auditPackagePath is the import path whose frames auditGoroutines looks for.
const auditPackagePath = "github.com/lennylabs/podium/pkg/audit"

// Spec: §8.3, §13.4 — a refusal after the §13.4 rewrite still runs the
// stream's deferred Shutdown: the artifact.signed records the rewrite
// appended reach the receiver, and no audit goroutine outlives run. The check
// names the audit package rather than calling goleak.VerifyNone, because a
// boot that run abandons part-way can leave goroutines from other packages.
func TestRun_LateRefusalClosesTheAuditStream(t *testing.T) {
	f := newBootFixture(t)
	rows := downgradedSignedStore(t, f)
	rcv := auditharness.NewReceiver(t)
	t.Setenv("PODIUM_AUDIT_LOG_PATH", rcv.URL())
	t.Setenv("PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS", "0")
	// A SCIM directory file of an earlier release that does not parse is
	// refused after the rewrite: the import reads the store, so the refusal
	// cannot move ahead of it as a configuration refusal does (§13.12).
	legacy := filepath.Join(f.home, "scim.json")
	if err := os.WriteFile(legacy, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PODIUM_SCIM_STORE_PATH", legacy)

	_, err := f.boot(t)
	if err == nil || !strings.HasPrefix(err.Error(), "config.scim_store_unavailable") {
		t.Fatalf("run = %v, want a config.scim_store_unavailable refusal", err)
	}
	signed := 0
	for _, rec := range rcv.Records(t) {
		if rec.Type == "artifact.signed" {
			signed++
		}
	}
	if signed != len(rows) {
		t.Errorf("the receiver holds %d artifact.signed record(s), want %d", signed, len(rows))
	}
	deadline := time.Now().Add(2 * time.Second)
	leaked := auditGoroutines()
	for len(leaked) > 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		leaked = auditGoroutines()
	}
	if len(leaked) > 0 {
		t.Errorf("audit goroutines outlive run:\n%s", strings.Join(leaked, "\n\n"))
	}
}

// Spec: §4.7.6, §13.4 — a start whose listener could not bind does not run the
// pass. Rewriting and re-signing the store another process is still serving,
// only to exit on the bind error, is the one failure the guard prevents. The
// key location shares the store's directory, so the unmigrated-store refusal
// and the pre-ingest record check leave the start alone and the error is the
// bind failure.
func TestRun_BindFailureDoesNotRewriteTheStore(t *testing.T) {
	f := newBootFixture(t)
	t.Setenv("PODIUM_SIGN_KEY_PATH", f.keyPath)
	if _, err := f.boot(t); err != nil {
		t.Fatalf("first start: %v", err)
	}
	st := f.openStoreDirect(t)
	rows := downgradeRows(t, st, "")
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	held := f.holdBind(t)
	defer func() { _ = held.Close() }()

	_, runErr := f.boot(t)
	if runErr == nil || !strings.Contains(runErr.Error(), "serve: bind") || strings.Contains(runErr.Error(), "sign-stored-rows") {
		t.Fatalf("run = %v, want the bind error", runErr)
	}
	after := f.openStoreDirect(t)
	ctx := context.Background()
	for _, seeded := range rows {
		rec, gerr := after.GetManifest(ctx, seeded.TenantID, seeded.Layer, seeded.ArtifactID, seeded.Version)
		if gerr != nil {
			t.Fatalf("get manifest: %v", gerr)
		}
		if rec.ContentHash != seeded.ContentHash {
			t.Errorf("%s was rewritten by a start that never bound", rec.ArtifactID)
		}
	}
	applied, aerr := after.DataMigrationApplied(ctx, store.DataMigrationContentHashFraming)
	if aerr != nil || applied {
		t.Errorf("marker applied = %v (err %v), want false", applied, aerr)
	}
}

// Spec: §4.7.9, §13.4 — the generated-key refusal precedes both the signing-key
// loader and the bind error, and a refused start leaves no key file that would
// disarm it on the next start.
func TestRun_BindFailureStillRefusesAGeneratedKey(t *testing.T) {
	f := newBootFixture(t)
	t.Setenv("PODIUM_SIGN", "registry-key")
	t.Setenv("PODIUM_SIGN_KEY_PATH", f.keyPath)
	if _, err := f.boot(t); err != nil {
		t.Fatalf("first start: %v", err)
	}
	st := f.openStoreDirect(t)
	rows := downgradeRows(t, st, f.keyPath)
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	absent := filepath.Join(f.home, "absent-signing.key")
	t.Setenv("PODIUM_SIGN_KEY_PATH", absent)

	assert := func(t *testing.T, runErr error) {
		t.Helper()
		if runErr == nil || !strings.Contains(runErr.Error(), "PODIUM_SIGN_KEY_PATH") {
			t.Fatalf("run = %v, want a refusal naming PODIUM_SIGN_KEY_PATH", runErr)
		}
		if _, err := os.Stat(absent); err == nil {
			t.Error("a key file exists after a refused start")
		}
		after := f.openStoreDirect(t)
		ctx := context.Background()
		for _, seeded := range rows {
			rec, gerr := after.GetManifest(ctx, seeded.TenantID, seeded.Layer, seeded.ArtifactID, seeded.Version)
			if gerr != nil {
				t.Fatalf("get manifest: %v", gerr)
			}
			if rec.ContentHash != seeded.ContentHash || rec.Signature != seeded.Signature {
				t.Errorf("%s was written by a refused start", rec.ArtifactID)
			}
		}
		applied, aerr := after.DataMigrationApplied(ctx, store.DataMigrationContentHashFraming)
		if aerr != nil || applied {
			t.Errorf("marker applied = %v (err %v), want false", applied, aerr)
		}
	}

	held := f.holdBind(t)
	_, runErr := f.boot(t)
	assert(t, runErr)
	f.releaseBind(t, held)

	_, runErr = f.boot(t)
	assert(t, runErr)
}

// defaultKeyDirStore points the fixture's store at <home>/.podium/standalone,
// the directory the default signing key resolves to, so the §13.12
// persistence refusal passes a start with PODIUM_SIGN_KEY_PATH unset.
func (f *bootFixture) defaultKeyDirStore(t *testing.T) {
	t.Helper()
	f.sqlitePath = filepath.Join(f.home, ".podium", "standalone", "podium.db")
	if err := os.MkdirAll(filepath.Dir(f.sqlitePath), 0o700); err != nil {
		t.Fatalf("create the default key directory: %v", err)
	}
	t.Setenv("PODIUM_SQLITE_PATH", f.sqlitePath)
}

// Spec: §4.7.9 / §13.4 / §13.10 — the default signing mode reaches the
// generated-key refusal: a start with no signing variable set, no key file,
// and a signed stored row while the rewrite has not completed is refused.
// The store sits beside the default key so the persistence refusal, which
// run calls first, passes and the start reaches refuseGeneratedSigningKey.
func TestRun_DefaultSigningRefusesAGeneratedKey(t *testing.T) {
	f := newBootFixture(t)
	f.defaultKeyDirStore(t)
	t.Setenv("PODIUM_SIGN", "registry-key")
	t.Setenv("PODIUM_SIGN_KEY_PATH", f.keyPath)
	if _, err := f.boot(t); err != nil {
		t.Fatalf("first start: %v", err)
	}
	st := f.openStoreDirect(t)
	rows := downgradeRows(t, st, f.keyPath)
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	t.Setenv("PODIUM_SIGN", "")
	t.Setenv("PODIUM_SIGN_KEY_PATH", "")
	_, err := f.boot(t)
	if err == nil || !strings.Contains(err.Error(), "names no file") {
		t.Fatalf("run = %v, want the generated-key refusal", err)
	}
	defaultKey := filepath.Join(f.home, ".podium", "standalone", "registry-signing.key")
	if _, serr := os.Stat(defaultKey); serr == nil {
		t.Error("a key file exists at the default path after a refused start")
	}
	after := f.openStoreDirect(t)
	for _, seeded := range rows {
		rec, gerr := after.GetManifest(context.Background(), seeded.TenantID, seeded.Layer, seeded.ArtifactID, seeded.Version)
		if gerr != nil {
			t.Fatalf("get manifest: %v", gerr)
		}
		if rec.ContentHash != seeded.ContentHash || rec.Signature != seeded.Signature {
			t.Errorf("%s was written by a refused start", rec.ArtifactID)
		}
	}
}

// Spec: §4.7.9 / §13.4 — a key file that is present but did not sign the stored
// rows passes the generated-key refusal. The start is not refused, the pass
// classifies those rows signature_unverified and records completion, and the
// rows keep their stored hash: the accepted failure mode §4.7.9 records.
func TestRun_WrongKeyPresentLeavesSignedRowsUnverified(t *testing.T) {
	f := newBootFixture(t)
	t.Setenv("PODIUM_SIGN", "registry-key")
	t.Setenv("PODIUM_SIGN_KEY_PATH", f.keyPath)
	if _, err := f.boot(t); err != nil {
		t.Fatalf("first start: %v", err)
	}
	st := f.openStoreDirect(t)
	rows := downgradeRows(t, st, f.keyPath)
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	other := filepath.Join(f.home, "other-signing.key")
	if _, err := loadRegistrySigner(other, true); err != nil {
		t.Fatalf("generate the other key: %v", err)
	}
	t.Setenv("PODIUM_SIGN_KEY_PATH", other)
	logs, err := f.boot(t)
	if err != nil {
		t.Fatalf("start with another key present = %v, want no refusal", err)
	}
	if !strings.Contains(logs, "signature_unverified") {
		t.Errorf("logs do not classify the rows signature_unverified:\n%s", logs)
	}
	after := f.openStoreDirect(t)
	ctx := context.Background()
	for _, seeded := range rows {
		rec, gerr := after.GetManifest(ctx, seeded.TenantID, seeded.Layer, seeded.ArtifactID, seeded.Version)
		if gerr != nil {
			t.Fatalf("get manifest: %v", gerr)
		}
		if rec.ContentHash != seeded.ContentHash {
			t.Errorf("%s content_hash = %s, want the stored %s", rec.ArtifactID, rec.ContentHash, seeded.ContentHash)
		}
	}
	applied, aerr := after.DataMigrationApplied(ctx, store.DataMigrationContentHashFraming)
	if aerr != nil || !applied {
		t.Errorf("marker applied = %v (err %v), want true", applied, aerr)
	}
}

// onlyRow returns the one manifest row the fixture's single-artifact layer
// stores, across every tenant.
func onlyRow(t *testing.T, st store.Store) store.ManifestRecord {
	t.Helper()
	ctx := context.Background()
	tenants, err := st.ListTenants(ctx)
	if err != nil {
		t.Fatalf("list tenants: %v", err)
	}
	var out []store.ManifestRecord
	for _, tenant := range tenants {
		recs, err := st.ListManifestsIncludingDeleted(ctx, tenant.ID)
		if err != nil {
			t.Fatalf("list manifests: %v", err)
		}
		out = append(out, recs...)
	}
	if len(out) != 1 {
		t.Fatalf("store holds %d row(s), want 1", len(out))
	}
	return out[0]
}

// Spec: §13.12 / §4.7.9 — a store outside the directory the default key
// resolves to needs PODIUM_SIGN_KEY_PATH. A first start on home A with the
// default SQLite store generates A's key and signs its row. A second start on a
// fresh home B pointing at A's store is refused by the persistence refusal and
// generates no key under B. A third start on B with PODIUM_SIGN_KEY_PATH naming
// A's key starts, and the row's signature verifies under that key.
func TestRun_StoreOutsideTheKeyDirectoryNeedsAKeyPath(t *testing.T) {
	f := newBootFixture(t)
	f.defaultKeyDirStore(t)
	t.Setenv("PODIUM_SIGN", "")
	if _, err := f.boot(t); err != nil {
		t.Fatalf("first start on home A: %v", err)
	}
	keyA := filepath.Join(f.home, ".podium", "standalone", "registry-signing.key")
	if _, err := os.Stat(keyA); err != nil {
		t.Fatalf("the first start generated no key under home A: %v", err)
	}
	st := f.openStoreDirect(t)
	rec := onlyRow(t, st)
	if rec.Signature == "" {
		t.Fatal("the first start stored the row unsigned")
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	homeB := t.TempDir()
	t.Setenv("HOME", homeB)
	t.Setenv("USERPROFILE", homeB)
	_, err := f.boot(t)
	if err == nil || !strings.Contains(err.Error(), "PODIUM_SIGN_KEY_PATH") || !strings.Contains(err.Error(), "PODIUM_SIGN=none") {
		t.Fatalf("second start on home B = %v, want the persistence refusal naming PODIUM_SIGN_KEY_PATH and PODIUM_SIGN=none", err)
	}
	if _, serr := os.Stat(filepath.Join(homeB, ".podium", "standalone", "registry-signing.key")); serr == nil {
		t.Error("a refused start generated a key under home B")
	}
	after := f.openStoreDirect(t)
	got := onlyRow(t, after)
	if got.ContentHash != rec.ContentHash || got.Signature != rec.Signature {
		t.Error("the refused start wrote the stored row")
	}
	if err := after.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	t.Setenv("PODIUM_SIGN_KEY_PATH", keyA)
	if _, err := f.boot(t); err != nil {
		t.Fatalf("third start on home B with A's key: %v", err)
	}
	final := f.openStoreDirect(t)
	row := onlyRow(t, final)
	signer, err := loadRegistrySigner(keyA, true)
	if err != nil {
		t.Fatalf("load A's key: %v", err)
	}
	if err := verifyStoredRow(signer, row); err != nil {
		t.Errorf("the row's signature does not verify under A's key: %v", err)
	}
}

// downgradeOneRow moves one stored row back to the digest the previous release
// computed over its bytes, leaving it unsigned, and clears the completion
// record. It runs while no server process holds the store.
func downgradeOneRow(t *testing.T, st store.Store, rec store.ManifestRecord) store.ManifestRecord {
	t.Helper()
	ctx := context.Background()
	resources := map[string][]byte{}
	for _, ref := range rec.Resources {
		resources[ref.Path] = ref.Inline
	}
	old := "sha256:" + preFramingContentHash(rec.Frontmatter, rec.SkillRaw, resources)
	if err := st.RehashManifest(ctx, rec.TenantID, rec.Layer, rec.ArtifactID, rec.Version, rec.ContentHash, rec.Signature, old, ""); err != nil {
		t.Fatalf("downgrade %s: %v", rec.ArtifactID, err)
	}
	if err := st.SetDataMigrationApplied(ctx, store.DataMigrationContentHashFraming, false); err != nil {
		t.Fatalf("clear marker: %v", err)
	}
	rec.ContentHash, rec.Signature = old, ""
	return rec
}

// allRows returns every stored manifest row across every tenant.
func allRows(t *testing.T, st store.Store) []store.ManifestRecord {
	t.Helper()
	ctx := context.Background()
	tenants, err := st.ListTenants(ctx)
	if err != nil {
		t.Fatalf("list tenants: %v", err)
	}
	var out []store.ManifestRecord
	for _, tenant := range tenants {
		recs, err := st.ListManifestsIncludingDeleted(ctx, tenant.ID)
		if err != nil {
			t.Fatalf("list manifests: %v", err)
		}
		out = append(out, recs...)
	}
	return out
}

// Spec: §13.4 — a signing-off start leaves the rewrite's signer nil, so over a
// store holding only unsigned rows it completes the rewrite, moves the
// pre-framing row to the framed digest with no signature, sets the record,
// and logs neither signing summary line. A boot that stored the zero key in
// the signer field would send the unsigned rows to Sign and log both. The
// store sits in the directory of the default key location, as the
// zero-configuration standalone store does, so the case pins the boot rewrite
// of a signing-off store in that directory.
func TestRun_SigningOffRewritesUnsignedRowsWithoutSigning(t *testing.T) {
	f := newBootFixture(t)
	f.defaultKeyDirStore(t)
	testharness.WriteTree(t, f.layerPath, testharness.WriteTreeOption{
		Path:    "beta/ARTIFACT.md",
		Content: artifactBody,
	})
	if _, err := f.boot(t); err != nil {
		t.Fatalf("first start: %v", err)
	}
	st := f.openStoreDirect(t)
	rows := allRows(t, st)
	if len(rows) != 2 {
		t.Fatalf("the first start stored %d row(s), want 2", len(rows))
	}
	downgraded := downgradeOneRow(t, st, rows[0])
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	logs, err := f.boot(t)
	if err != nil {
		t.Fatalf("second start: %v", err)
	}
	after := f.openStoreDirect(t)
	ctx := context.Background()
	for _, seeded := range rows {
		rec, gerr := after.GetManifest(ctx, seeded.TenantID, seeded.Layer, seeded.ArtifactID, seeded.Version)
		if gerr != nil {
			t.Fatalf("get manifest: %v", gerr)
		}
		if rec.ContentHash != framedHashOfRecord(seeded) || rec.Signature != "" {
			t.Errorf("%s = (%s, signed %v), want the framed hash and no signature", rec.ArtifactID, rec.ContentHash, rec.Signature != "")
		}
	}
	if downgraded.ContentHash == framedHashOfRecord(downgraded) {
		t.Fatal("the downgraded row was already at the framed digest")
	}
	applied, aerr := after.DataMigrationApplied(ctx, store.DataMigrationContentHashFraming)
	if aerr != nil || !applied {
		t.Errorf("marker applied = %v (err %v), want true", applied, aerr)
	}
	if strings.Contains(logs, "unsigned left") || strings.Contains(logs, "verify key") {
		t.Errorf("a signing-off start logged a signing summary line:\n%s", logs)
	}
}

// loadStatus fetches the fixture's one artifact from the serving registry and
// returns the HTTP status and the response body.
func (f *bootFixture) loadStatus(t *testing.T) (int, string) {
	t.Helper()
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Get("http://" + f.addr + "/v1/load_artifact?id=alpha")
	if err != nil {
		t.Fatalf("load_artifact: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read load_artifact body: %v", err)
	}
	return resp.StatusCode, string(body)
}

// Spec: §4.7.9, §13.4 — a rotation keeps the retired key's rows admitted while
// its public key is on a verify: line, and a restart after that line is removed
// refuses the same row with materialize.signature_invalid.
// Matrix: §6.10 (materialize.signature_invalid)
func TestRun_RotationAdmitsRetiredKeyRowsUntilTheVerifyLineGoes(t *testing.T) {
	f := newBootFixture(t)
	t.Setenv("PODIUM_SIGN", "registry-key")
	t.Setenv("PODIUM_SIGN_KEY_PATH", f.keyPath)
	if _, err := f.boot(t); err != nil {
		t.Fatalf("first start: %v", err)
	}
	retired, err := sign.ReadKeyFile(f.keyPath)
	if err != nil {
		t.Fatalf("read key file: %v", err)
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	rotated := sign.KeyFile{Private: sign.PrivateKey(priv), Public: sign.PublicKey(pub), Verify: []sign.PublicKey{retired.Public}}
	if err := sign.WriteKeyFile(f.keyPath, rotated); err != nil {
		t.Fatalf("write rotated key file: %v", err)
	}

	var status int
	var body string
	if _, err := f.bootWith(t, func() { status, body = f.loadStatus(t) }); err != nil {
		t.Fatalf("start with the retired key on a verify: line: %v", err)
	}
	if status != http.StatusOK {
		t.Errorf("load with the retired key on a verify: line = %d, want 200: %s", status, body)
	}

	rotated.Verify = nil
	if err := sign.WriteKeyFile(f.keyPath, rotated); err != nil {
		t.Fatalf("drop the verify: line: %v", err)
	}
	if _, err := f.bootWith(t, func() { status, body = f.loadStatus(t) }); err != nil {
		t.Fatalf("start without the verify: line: %v", err)
	}
	if status == http.StatusOK || !strings.Contains(body, "materialize.signature_invalid") {
		t.Errorf("load after the verify: line left = %d %s, want materialize.signature_invalid", status, body)
	}
}

// clearSignatures removes the envelope from every stored row, leaving each at
// its framed digest, and clears the completion record, which is the state of a
// store the previous release wrote with signing off. It runs while no server
// process holds the store.
func clearSignatures(t *testing.T, st store.Store) {
	t.Helper()
	ctx := context.Background()
	for _, rec := range allRows(t, st) {
		if err := st.RehashManifest(ctx, rec.TenantID, rec.Layer, rec.ArtifactID, rec.Version, rec.ContentHash, rec.Signature, rec.ContentHash, ""); err != nil {
			t.Fatalf("clear %s signature: %v", rec.ArtifactID, err)
		}
	}
	if err := st.SetDataMigrationApplied(ctx, store.DataMigrationContentHashFraming, false); err != nil {
		t.Fatalf("clear marker: %v", err)
	}
}

// Spec: §13.4, §13.12 — the first-start rewrite over the SQLite store in the
// key file's directory mints a first envelope for an unsigned framed row, sets
// the completion record, and logs the bare unsigned-left line with no
// sign-stored-rows hint.
func TestRun_FirstStartMintsUnsignedRowsBesideTheKey(t *testing.T) {
	f := newBootFixture(t)
	t.Setenv("PODIUM_SIGN", "registry-key")
	t.Setenv("PODIUM_SIGN_KEY_PATH", f.keyPath)
	if _, err := f.boot(t); err != nil {
		t.Fatalf("first start: %v", err)
	}
	st := f.openStoreDirect(t)
	clearSignatures(t, st)
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	logs, err := f.boot(t)
	if err != nil {
		t.Fatalf("second start: %v", err)
	}
	after := f.openStoreDirect(t)
	rec := onlyRow(t, after)
	key, lerr := loadRegistrySigner(f.keyPath, false)
	if lerr != nil {
		t.Fatalf("load signing key: %v", lerr)
	}
	if verr := verifyStoredRow(key, rec); verr != nil {
		t.Errorf("minted envelope does not verify: %v", verr)
	}
	if applied, aerr := after.DataMigrationApplied(context.Background(), store.DataMigrationContentHashFraming); aerr != nil || !applied {
		t.Errorf("marker applied = %v (err %v), want true", applied, aerr)
	}
	if !strings.Contains(logs, "rehash: 0 unsigned left\n") {
		t.Errorf("log lacks the bare unsigned-left line; logs:\n%s", logs)
	}
	if strings.Contains(logs, "run sign-stored-rows") {
		t.Errorf("log names sign-stored-rows; logs:\n%s", logs)
	}
}

// Spec: §13.4, §13.12 — a key path that does not resolve is an error rather
// than a key outside the store's directory: mintUnsignedOnFirstRun returns it,
// and a signing start with PODIUM_SIGN_KEY_PATH and HOME both unset refuses to
// start and writes no row.
func TestRun_UnresolvedKeyPathRefusesTheStart(t *testing.T) {
	f := newBootFixture(t)
	t.Setenv("PODIUM_SIGN", "registry-key")
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")
	if _, err := sign.KeyFilePath(""); err == nil {
		t.Skip("the platform resolves a home directory without HOME")
	}

	cfg := &Config{storeType: "sqlite", sqlitePath: f.sqlitePath}
	mint, err := mintUnsignedOnFirstRun(cfg, "")
	if err == nil || mint || !strings.Contains(err.Error(), "serverboot: resolve signing key path") {
		t.Fatalf("mintUnsignedOnFirstRun = (%v, %v), want false and the resolve error", mint, err)
	}
	if _, err := f.boot(t); err == nil {
		t.Fatal("a signing start with no resolvable key path was not refused")
	}
	if _, statErr := os.Stat(f.sqlitePath); statErr == nil {
		st := f.openStoreDirect(t)
		if rows := allRows(t, st); len(rows) != 0 {
			t.Errorf("a refused start stored %d row(s)", len(rows))
		}
	}
}

// signedAuditLines counts the artifact.signed lines in the fixture's audit log.
func (f *bootFixture) signedAuditLines(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile(f.auditPath)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read audit log: %v", err)
	}
	return strings.Count(string(data), "artifact.signed")
}

// unmigratedSigningStore boots the fixture once with signing on and the key
// beside the store, then clears every signature and the completion record, so
// the store holds one unsigned row at the framed digest and no record. It
// returns that row.
func unmigratedSigningStore(t *testing.T, f *bootFixture) store.ManifestRecord {
	t.Helper()
	t.Setenv("PODIUM_SIGN", "registry-key")
	t.Setenv("PODIUM_SIGN_KEY_PATH", f.keyPath)
	if _, err := f.boot(t); err != nil {
		t.Fatalf("first start: %v", err)
	}
	st := f.openStoreDirect(t)
	clearSignatures(t, st)
	rec := onlyRow(t, st)
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	return rec
}

// assertStoreUnchanged checks that a refused start wrote no stored row and
// recorded no completion.
func (f *bootFixture) assertStoreUnchanged(t *testing.T, want []store.ManifestRecord) {
	t.Helper()
	st := f.openStoreDirect(t)
	ctx := context.Background()
	for _, seeded := range want {
		rec, err := st.GetManifest(ctx, seeded.TenantID, seeded.Layer, seeded.ArtifactID, seeded.Version)
		if err != nil {
			t.Fatalf("get manifest: %v", err)
		}
		if rec.ContentHash != seeded.ContentHash || rec.Signature != seeded.Signature {
			t.Errorf("%s was written by a refused start", rec.ArtifactID)
		}
	}
	if applied, err := st.DataMigrationApplied(ctx, store.DataMigrationContentHashFraming); err != nil || applied {
		t.Errorf("marker applied = %v (err %v), want false", applied, err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
}

// Spec: §13.4, §13.12 — while no completion is recorded, a start over a store
// that holds a manifest row and is not the SQLite store in the directory of the
// key location refuses in either signing mode, whatever the bind outcome and
// before the signing-key loader, and names sign-stored-rows. The §13.12
// persistence refusal and the generated-key refusal take precedence.
func TestRun_RefusesAnUnmigratedStoreOutsideTheKeyDirectory(t *testing.T) {
	requireAll := func(t *testing.T, err error, wants ...string) {
		t.Helper()
		if err == nil {
			t.Fatalf("run = nil, want a refusal naming %v", wants)
		}
		for _, want := range wants {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("run = %v, want it to name %q", err, want)
			}
		}
	}
	requireNone := func(t *testing.T, err error, unwanted ...string) {
		t.Helper()
		for _, u := range unwanted {
			if strings.Contains(err.Error(), u) {
				t.Errorf("run = %v, want it not to name %q", err, u)
			}
		}
	}
	moveKey := func(t *testing.T, f *bootFixture) string {
		t.Helper()
		keyPath := filepath.Join(t.TempDir(), "registry-signing.key")
		if err := os.Rename(f.keyPath, keyPath); err != nil {
			t.Fatalf("move key file: %v", err)
		}
		t.Setenv("PODIUM_SIGN_KEY_PATH", keyPath)
		return keyPath
	}

	t.Run("a key file in another directory", func(t *testing.T) {
		f := newBootFixture(t)
		rec := unmigratedSigningStore(t, f)
		moveKey(t, f)
		signedBefore := f.signedAuditLines(t)
		logs, err := f.boot(t)
		requireAll(t, err, "sign-stored-rows", "--dry-run", "the same --include-unsigned setting", "--plan-digest",
			rec.TenantID+"/"+rec.ArtifactID+"@"+rec.Version)
		requireNone(t, err, "signing-key generate")
		f.assertStoreUnchanged(t, []store.ManifestRecord{rec})
		if got := f.signedAuditLines(t); got != signedBefore {
			t.Errorf("audit log gained %d artifact.signed line(s)", got-signedBefore)
		}
		if strings.Contains(logs, "rehash:") {
			t.Errorf("a refused start logged a rehash: line:\n%s", logs)
		}
	})

	t.Run("an absent key file in another directory", func(t *testing.T) {
		f := newBootFixture(t)
		rec := unmigratedSigningStore(t, f)
		absent := filepath.Join(t.TempDir(), "registry-signing.key")
		t.Setenv("PODIUM_SIGN_KEY_PATH", absent)
		_, err := f.boot(t)
		generate := "podium admin signing-key generate --key-file " + absent
		requireAll(t, err, "registry start:", generate, "--dry-run")
		if err != nil && strings.Index(err.Error(), generate) > strings.Index(err.Error(), "--dry-run") {
			t.Errorf("run = %v, want signing-key generate named before --dry-run", err)
		}
		if _, serr := os.Stat(absent); !os.IsNotExist(serr) {
			t.Errorf("stat %s = %v, want absence", absent, serr)
		}
		f.assertStoreUnchanged(t, []store.ManifestRecord{rec})
	})

	t.Run("a held bind address", func(t *testing.T) {
		f := newBootFixture(t)
		rec := unmigratedSigningStore(t, f)
		moveKey(t, f)
		held := f.holdBind(t)
		defer func() { _ = held.Close() }()
		_, runErr := f.boot(t)
		requireAll(t, runErr, "registry start:", "sign-stored-rows")
		requireNone(t, runErr, "serve: bind")
		f.assertStoreUnchanged(t, []store.ManifestRecord{rec})
	})

	t.Run("a signed row and an absent key file", func(t *testing.T) {
		f := newBootFixture(t)
		rec := unmigratedSigningStore(t, f)
		throwaway, err := loadRegistrySigner(filepath.Join(t.TempDir(), "throwaway.key"), true)
		if err != nil {
			t.Fatalf("generate a throwaway key: %v", err)
		}
		ctx := context.Background()
		sig, err := throwaway.Sign(ctx, rec.ContentHash)
		if err != nil {
			t.Fatalf("sign: %v", err)
		}
		st := f.openStoreDirect(t)
		if err := st.RehashManifest(ctx, rec.TenantID, rec.Layer, rec.ArtifactID, rec.Version, rec.ContentHash, "", rec.ContentHash, sig); err != nil {
			t.Fatalf("re-sign the row: %v", err)
		}
		if err := st.Close(); err != nil {
			t.Fatalf("close store: %v", err)
		}
		t.Setenv("PODIUM_SIGN_KEY_PATH", filepath.Join(t.TempDir(), "registry-signing.key"))
		_, runErr := f.boot(t)
		requireAll(t, runErr, "PODIUM_SIGN_KEY_PATH names no file")
		requireNone(t, runErr, "registry start:")
	})

	t.Run("the record present", func(t *testing.T) {
		f := newBootFixture(t)
		unmigratedSigningStore(t, f)
		moveKey(t, f)
		st := f.openStoreDirect(t)
		if err := st.SetDataMigrationApplied(context.Background(), store.DataMigrationContentHashFraming, true); err != nil {
			t.Fatalf("set marker: %v", err)
		}
		if err := st.Close(); err != nil {
			t.Fatalf("close store: %v", err)
		}
		if _, err := f.boot(t); err != nil {
			t.Fatalf("start over a recorded store = %v, want it to serve", err)
		}
	})

	t.Run("signing off with the default key location", func(t *testing.T) {
		f := newBootFixture(t)
		if _, err := f.boot(t); err != nil {
			t.Fatalf("first start: %v", err)
		}
		st := f.openStoreDirect(t)
		rows := downgradeRows(t, st, "")
		if err := st.Close(); err != nil {
			t.Fatalf("close store: %v", err)
		}
		logs, err := f.boot(t)
		requireAll(t, err, "sign-stored-rows", "--dry-run", "PODIUM_SIGN=none")
		requireNone(t, err, "--include-unsigned", "--plan-digest")
		f.assertStoreUnchanged(t, rows)
		if strings.Contains(logs, "rehash:") {
			t.Errorf("a refused start logged a rehash: line:\n%s", logs)
		}
	})

	t.Run("the persistence refusal first", func(t *testing.T) {
		f := newBootFixture(t)
		rec := unmigratedSigningStore(t, f)
		t.Setenv("PODIUM_SIGN_KEY_PATH", "")
		_, err := f.boot(t)
		requireAll(t, err, "PODIUM_SIGN_KEY_PATH", "PODIUM_SIGN=none")
		requireNone(t, err, "sign-stored-rows", "--dry-run")
		if _, serr := os.Stat(filepath.Join(f.home, ".podium", "standalone", "registry-signing.key")); !os.IsNotExist(serr) {
			t.Errorf("stat of the default key = %v, want absence", serr)
		}
		f.assertStoreUnchanged(t, []store.ManifestRecord{rec})
	})
}

// verifyOnlyRow checks that the store holds one row, that its envelope
// verifies under the key at keyPath, and that the completion record is set.
func (f *bootFixture) verifyOnlyRow(t *testing.T, keyPath string) {
	t.Helper()
	st := f.openStoreDirect(t)
	ctx := context.Background()
	rec := onlyRow(t, st)
	key, err := loadRegistrySigner(keyPath, false)
	if err != nil {
		t.Fatalf("load signing key: %v", err)
	}
	if err := verifyStoredRow(key, rec); err != nil {
		t.Errorf("the row's envelope does not verify: %v", err)
	}
	if applied, err := st.DataMigrationApplied(ctx, store.DataMigrationContentHashFraming); err != nil || !applied {
		t.Errorf("marker applied = %v (err %v), want true", applied, err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
}

// Spec: §13.4 — a store with no manifest row is exempt from the refusal: the
// first start outside the key directory records completion before it ingests,
// so the second start finds the record and serves.
func TestRun_EmptyStoreOutsideTheKeyDirectoryStarts(t *testing.T) {
	f := newBootFixture(t)
	keyPath := filepath.Join(t.TempDir(), "registry-signing.key")
	t.Setenv("PODIUM_SIGN", "registry-key")
	t.Setenv("PODIUM_SIGN_KEY_PATH", keyPath)
	if _, err := f.boot(t); err != nil {
		t.Fatalf("first start: %v", err)
	}
	f.verifyOnlyRow(t, keyPath)
	if _, err := f.boot(t); err != nil {
		t.Fatalf("second start: %v", err)
	}
}

// Spec: §13.4 — a governed start whose listener did not bind runs no rewrite,
// so it records no completion and fails before the bootstrap ingest, storing
// no row. The next start finds the store empty, records completion, and
// ingests.
func TestRun_EmptyStoreOutsideTheKeyDirectoryIngestsNothingOnABindFailure(t *testing.T) {
	f := newBootFixture(t)
	keyPath := filepath.Join(t.TempDir(), "registry-signing.key")
	t.Setenv("PODIUM_SIGN", "registry-key")
	t.Setenv("PODIUM_SIGN_KEY_PATH", keyPath)
	held := f.holdBind(t)
	_, runErr := f.boot(t)
	if runErr == nil || !strings.Contains(runErr.Error(), "serve: bind") {
		t.Fatalf("run = %v, want the bind error", runErr)
	}
	st := f.openStoreDirect(t)
	if rows := allRows(t, st); len(rows) != 0 {
		t.Errorf("a start that did not bind stored %d row(s)", len(rows))
	}
	if applied, aerr := st.DataMigrationApplied(context.Background(), store.DataMigrationContentHashFraming); aerr != nil || applied {
		t.Errorf("marker applied = %v (err %v), want false", applied, aerr)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	f.releaseBind(t, held)

	if _, err := f.boot(t); err != nil {
		t.Fatalf("second start: %v", err)
	}
	f.verifyOnlyRow(t, keyPath)
}

// Spec: §13.4, §4.7.9, §13.12 (Signing) — the zero-configuration standalone
// store sits in the directory of the default key location, so a signing start
// over its v0.4.0 unsigned rows with no key file yet is exempt from the
// refusal: it generates an ML-DSA-87 key, rewrites the row, mints its envelope
// over the content digest, and records completion.
func TestRun_ZeroConfigurationUpgradeGeneratesTheKey(t *testing.T) {
	f := newBootFixture(t)
	f.defaultKeyDirStore(t)
	if _, err := f.boot(t); err != nil {
		t.Fatalf("first start: %v", err)
	}
	st := f.openStoreDirect(t)
	rows := downgradeRows(t, st, "")
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	defaultKey := filepath.Join(f.home, ".podium", "standalone", "registry-signing.key")
	if _, err := os.Stat(defaultKey); !os.IsNotExist(err) {
		t.Fatalf("stat of the default key before the upgrade = %v, want absence", err)
	}

	t.Setenv("PODIUM_SIGN", "registry-key")
	if _, err := f.boot(t); err != nil {
		t.Fatalf("upgrade start: %v", err)
	}
	if _, err := os.Stat(defaultKey); err != nil {
		t.Fatalf("the upgrade start generated no key: %v", err)
	}
	if kf, err := sign.ReadKeyFile(defaultKey); err != nil || kf.Private.Algorithm() != sign.AlgorithmMLDSA87 {
		t.Errorf("the generated key file = %v, %s key; want an ML-DSA-87 key", err, kf.Private.Algorithm())
	}
	f.verifyOnlyRow(t, defaultKey)
	after := f.openStoreDirect(t)
	if got := onlyRow(t, after); got.ContentHash != framedHashOfRecord(rows[0]) {
		t.Errorf("content_hash = %s, want the framed digest %s", got.ContentHash, framedHashOfRecord(rows[0]))
	}
}
