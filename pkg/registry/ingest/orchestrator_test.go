package ingest_test

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/lennylabs/podium/pkg/layer/source"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// fakeProvider is an in-memory source.Provider backed by an fstest
// MapFS. It lets tests parameterize Reference and HistoryRewritten
// without spinning up a real git repo.
type fakeProvider struct {
	files            fs.FS
	reference        string
	historyRewritten bool
	calledWithPrior  string
	// calledWithRepo is the remote the orchestrator handed to Snapshot.
	calledWithRepo string
	// calledWithRef is the ref the orchestrator handed to Snapshot.
	calledWithRef string
}

func (p *fakeProvider) ID() string                   { return "fake" }
func (p *fakeProvider) Trigger() source.TriggerModel { return source.TriggerManual }
func (p *fakeProvider) Snapshot(_ context.Context, cfg source.LayerConfig) (*source.Snapshot, error) {
	p.calledWithPrior = cfg.PriorRef
	p.calledWithRepo = cfg.Repo
	p.calledWithRef = cfg.Ref
	return &source.Snapshot{
		Reference:        p.reference,
		Files:            p.files,
		CreatedAt:        time.Now().UTC(),
		HistoryRewritten: p.historyRewritten,
	}, nil
}

func agentManifestBody(desc string) string {
	return "---\ntype: agent\nversion: 1.0.0\ndescription: " + desc +
		"\nsensitivity: low\n---\n\nbody\n"
}

// Spec: §7.3.1 — SourceIngest threads the prior ref into the
// provider, ingests the snapshot, and updates LastIngestedRef on
// success. The layer config persists with the new commit SHA.
func TestSourceIngest_TracksLastIngestedRef(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	if err := st.CreateTenant(context.Background(), store.Tenant{ID: "t"}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	cfg := store.LayerConfig{
		TenantID:        "t",
		ID:              "team-shared",
		SourceType:      "fake",
		LastIngestedRef: "0123456789abcdef",
	}
	if err := st.PutLayerConfig(context.Background(), cfg); err != nil {
		t.Fatalf("PutLayerConfig: %v", err)
	}
	provider := &fakeProvider{
		files: fstest.MapFS{
			"company-glossary/ARTIFACT.md": &fstest.MapFile{
				Data: []byte(agentManifestBody("glossary")),
			},
		},
		reference: "fedcba9876543210",
	}
	res, err := ingest.SourceIngest(context.Background(), st, provider, cfg, nil, nil)
	if err != nil {
		t.Fatalf("SourceIngest: %v", err)
	}
	if res.Accepted != 1 {
		t.Errorf("Accepted = %d, want 1", res.Accepted)
	}
	if provider.calledWithPrior != "0123456789abcdef" {
		t.Errorf("provider received PriorRef %q, want %q",
			provider.calledWithPrior, "0123456789abcdef")
	}
	updated, err := st.GetLayerConfig(context.Background(), "t", "team-shared")
	if err != nil {
		t.Fatalf("GetLayerConfig: %v", err)
	}
	if updated.LastIngestedRef != "fedcba9876543210" {
		t.Errorf("LastIngestedRef = %q, want %q",
			updated.LastIngestedRef, "fedcba9876543210")
	}
	// spec: §7.3.1 — a successful cycle stamps last_ingested_at.
	if updated.LastIngestedAt == nil {
		t.Errorf("LastIngestedAt not stamped after a successful ingest")
	}
}

// Spec: §7.3.1 (Repository credentials) — the ingest clones with the stored
// value. A layer read back from the store carries the reportable form in Repo,
// and the provider still receives the registered URL, userinfo included. The
// post-ingest stamp writes the config back without changing that URL. A remote
// outside the split class reaches the provider as its Repo.
func TestSourceIngest_ProviderReceivesCloneRepo(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, registered, repo string
	}{
		{"URL with userinfo", "https://alice-user:s3cr3tpw@git.acme.com/acme/x.git", "https://git.acme.com/acme/x.git"},
		{"scp-like remote", "git@github.com:acme/x.git", "git@github.com:acme/x.git"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := store.NewMemory()
			if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
				t.Fatalf("CreateTenant: %v", err)
			}
			if err := st.PutLayerConfig(ctx, store.LayerConfig{
				TenantID: "t", ID: "private", SourceType: "fake", Repo: tc.registered, Ref: "main",
			}); err != nil {
				t.Fatalf("PutLayerConfig: %v", err)
			}
			cfg, err := st.GetLayerConfig(ctx, "t", "private")
			if err != nil {
				t.Fatalf("GetLayerConfig: %v", err)
			}
			if cfg.Repo != tc.repo {
				t.Fatalf("stored Repo = %q, want %q", cfg.Repo, tc.repo)
			}

			provider := &fakeProvider{
				files: fstest.MapFS{"g/ARTIFACT.md": &fstest.MapFile{
					Data: []byte(agentManifestBody("glossary")),
				}},
				reference: "fedcba9876543210",
			}
			if _, err := ingest.SourceIngest(ctx, st, provider, cfg, nil, nil); err != nil {
				t.Fatalf("SourceIngest: %v", err)
			}
			if provider.calledWithRepo != tc.registered {
				t.Errorf("provider received Repo %q, want the registered %q", provider.calledWithRepo, tc.registered)
			}
			stamped, err := st.GetLayerConfig(ctx, "t", "private")
			if err != nil {
				t.Fatalf("GetLayerConfig after the ingest: %v", err)
			}
			if stamped.LastIngestedRef != "fedcba9876543210" {
				t.Errorf("LastIngestedRef = %q, want fedcba9876543210", stamped.LastIngestedRef)
			}
			if stamped.CloneRepo() != tc.registered || stamped.Repo != tc.repo {
				t.Errorf("after the stamp: CloneRepo = %q, Repo = %q; want %q and %q",
					stamped.CloneRepo(), stamped.Repo, tc.registered, tc.repo)
			}
		})
	}
}

// rawStampedRow is the repo columns and the stamped ref of one layer_configs
// row, read with no store read rule in between.
type rawStampedRow struct {
	Repo            string
	Userinfo        sql.NullString
	LastIngestedRef string
}

// Spec: §7.3.1 (Repository credentials) — over the SQLite store, a row that
// holds the registered URL whole in repo, the form an earlier release wrote,
// still clones with that URL.
// Spec: §7.3.1 (Removed artifacts) — the post-ingest record writes only the
// ingest reference and time, so the repo columns stay as stored; the §13.4
// start-time rewrite is what moves such a row to the two-column form.
func TestSourceIngest_RecordLeavesTheRepoColumnsOnSQLite(t *testing.T) {
	t.Parallel()
	const (
		registered = "https://alice-user:s3cr3tpw@git.acme.com/acme/x.git"
	)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "podium.db")
	st, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	if err := st.PutLayerConfig(ctx, store.LayerConfig{
		TenantID: "t", ID: "private", SourceType: "fake", Repo: registered, Ref: "main",
	}); err != nil {
		t.Fatalf("PutLayerConfig: %v", err)
	}
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	res, err := db.Exec(`UPDATE layer_configs SET repo = ?, repo_userinfo = NULL WHERE tenant_id = ? AND id = ?`,
		registered, "t", "private")
	if err != nil {
		t.Fatalf("rewrite the row to the earlier form: %v", err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("rewrite the row to the earlier form: %d rows, err %v; want 1 row", n, err)
	}
	cfg, err := st.GetLayerConfig(ctx, "t", "private")
	if err != nil {
		t.Fatalf("GetLayerConfig: %v", err)
	}

	provider := &fakeProvider{
		files: fstest.MapFS{"g/ARTIFACT.md": &fstest.MapFile{
			Data: []byte(agentManifestBody("glossary")),
		}},
		reference: "fedcba9876543210",
	}
	if _, err := ingest.SourceIngest(ctx, st, provider, cfg, nil, nil); err != nil {
		t.Fatalf("SourceIngest: %v", err)
	}
	var row rawStampedRow
	if err := db.QueryRow(`SELECT repo, repo_userinfo, last_ingested_ref FROM layer_configs WHERE tenant_id = ? AND id = ?`,
		"t", "private").Scan(&row.Repo, &row.Userinfo, &row.LastIngestedRef); err != nil {
		t.Fatalf("select the stamped row: %v", err)
	}

	type stamp struct {
		ClonedWith string
		Row        rawStampedRow
	}
	want := stamp{ClonedWith: registered, Row: rawStampedRow{
		Repo:            registered,
		LastIngestedRef: "fedcba9876543210",
	}}
	if got := (stamp{provider.calledWithRepo, row}); got != want {
		t.Errorf("ingest of an earlier-form row = %+v, want %+v", got, want)
	}
}

// Spec: §4.7.9 / §13.10 — a Signer supplied on
// SourceIngestOptions threads through to the ingest Request so the
// registry-managed-key signing the registry configures by default lands on
// the persisted manifest.
func TestSourceIngest_SignerThreadsThrough(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	_ = st.CreateTenant(context.Background(), store.Tenant{ID: "t"})
	cfg := store.LayerConfig{TenantID: "t", ID: "L", SourceType: "fake"}
	_ = st.PutLayerConfig(context.Background(), cfg)
	provider := &fakeProvider{
		files: fstest.MapFS{"g/ARTIFACT.md": &fstest.MapFile{
			Data: []byte(agentManifestBody("glossary")),
		}},
		reference: "ref-1",
	}
	signer := func(_ context.Context, contentHash, _ string) (string, error) {
		return "test-sig:" + contentHash, nil
	}
	res, err := ingest.SourceIngestWithOptions(context.Background(), st, provider, cfg,
		ingest.SourceIngestOptions{Signer: signer})
	if err != nil {
		t.Fatalf("SourceIngestWithOptions: %v", err)
	}
	if res.Accepted != 1 {
		t.Fatalf("Accepted = %d, want 1", res.Accepted)
	}
	stored, err := st.GetManifest(context.Background(), "t", "L", "g", "1.0.0")
	if err != nil {
		t.Fatalf("GetManifest: %v", err)
	}
	if !strings.HasPrefix(stored.Signature, "test-sig:") {
		t.Errorf("Signature = %q, want the signer's envelope (test-sig: prefix)", stored.Signature)
	}
}

// Spec: §4.7.2 — an active freeze window passed through
// SourceIngestOptions rejects ingest with ErrFrozen; a valid break-glass
// grant on the same window bypasses it.
func TestSourceIngest_FreezeWindowAndBreakGlass(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	_ = st.CreateTenant(context.Background(), store.Tenant{ID: "t"})
	cfg := store.LayerConfig{TenantID: "t", ID: "L", SourceType: "fake"}
	_ = st.PutLayerConfig(context.Background(), cfg)
	provider := &fakeProvider{
		files: fstest.MapFS{"g/ARTIFACT.md": &fstest.MapFile{
			Data: []byte(agentManifestBody("glossary")),
		}},
		reference: "ref-1",
	}
	now := time.Now().UTC()
	window := ingest.FreezeWindow{
		Name:   "maint",
		Start:  now.Add(-time.Hour),
		End:    now.Add(time.Hour),
		Blocks: []string{"ingest"},
	}

	// Active window with no grant → frozen.
	_, err := ingest.SourceIngestWithOptions(context.Background(), st, provider, cfg,
		ingest.SourceIngestOptions{FreezeWindows: []ingest.FreezeWindow{window}})
	if !errors.Is(err, ingest.ErrFrozen) {
		t.Fatalf("err = %v, want ErrFrozen", err)
	}

	// Same window carrying a valid dual-signoff grant → bypass.
	bg := window
	bg.BreakGlass = true
	bg.Justification = "incident"
	bg.Approvers = []string{"alice@acme.com", "bob@acme.com"}
	bg.GrantedAt = now
	res, err := ingest.SourceIngestWithOptions(context.Background(), st, provider, cfg,
		ingest.SourceIngestOptions{FreezeWindows: []ingest.FreezeWindow{bg}})
	if err != nil {
		t.Fatalf("break-glass ingest: %v", err)
	}
	if res.Accepted != 1 {
		t.Errorf("Accepted = %d, want 1", res.Accepted)
	}
}

// Spec: §7.3.1 — tolerant policy accepts a rewritten history,
// emitting a layer.history_rewritten audit event. The ingest result
// reports normal acceptance.
func TestSourceIngest_TolerantEmitsRewriteEvent(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	_ = st.CreateTenant(context.Background(), store.Tenant{ID: "t"})
	cfg := store.LayerConfig{
		TenantID:        "t",
		ID:              "L",
		SourceType:      "fake",
		LastIngestedRef: "old-sha",
		ForcePushPolicy: "tolerant",
	}
	_ = st.PutLayerConfig(context.Background(), cfg)
	provider := &fakeProvider{
		files: fstest.MapFS{
			"x/ARTIFACT.md": &fstest.MapFile{Data: []byte(agentManifestBody("x"))},
		},
		reference:        "new-sha",
		historyRewritten: true,
	}
	emitted := false
	emit := func(_ context.Context, tenant, layer, prior, newRef string) {
		emitted = true
		if tenant != "t" || layer != "L" {
			t.Errorf("emit got tenant=%q layer=%q, want t/L", tenant, layer)
		}
		if prior != "old-sha" || newRef != "new-sha" {
			t.Errorf("emit got prior=%q new=%q", prior, newRef)
		}
	}
	if _, err := ingest.SourceIngest(context.Background(), st, provider, cfg, nil, emit); err != nil {
		t.Fatalf("SourceIngest: %v", err)
	}
	if !emitted {
		t.Error("history_rewritten event should have fired")
	}
}

// Spec: §6.10 — strict force-push policy rejects with
// ingest.history_rewritten and skips the ingest.
// Matrix: §6.10 (ingest.history_rewritten)
func TestSourceIngest_StrictRejectsRewrite(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	_ = st.CreateTenant(context.Background(), store.Tenant{ID: "t"})
	cfg := store.LayerConfig{
		TenantID:        "t",
		ID:              "L",
		SourceType:      "fake",
		LastIngestedRef: "old-sha",
		ForcePushPolicy: "strict",
	}
	_ = st.PutLayerConfig(context.Background(), cfg)
	provider := &fakeProvider{
		files:            fstest.MapFS{},
		reference:        "new-sha",
		historyRewritten: true,
	}
	_, err := ingest.SourceIngest(context.Background(), st, provider, cfg, nil, nil)
	if !errors.Is(err, ingest.ErrHistoryRewritten) {
		t.Fatalf("got %v, want ErrHistoryRewritten", err)
	}
	// Strict-rejection must not advance LastIngestedRef.
	updated, _ := st.GetLayerConfig(context.Background(), "t", "L")
	if updated.LastIngestedRef != "old-sha" {
		t.Errorf("LastIngestedRef advanced to %q under strict rejection",
			updated.LastIngestedRef)
	}
	if !strings.Contains(err.Error(), "old-sha") {
		t.Errorf("error %q should reference the prior ref", err.Error())
	}
}

// Spec: §7.3.1 (Removed artifacts) — a cycle that read the whole snapshot and
// then failed lint returns its result with the error, so the response can
// report the artifacts it removed.
func TestSourceIngest_LintFailureCarriesRemovals(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	ctx := context.Background()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	cfg := store.LayerConfig{TenantID: "t", ID: "team", SourceType: "fake"}
	if err := st.PutLayerConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	provider := &fakeProvider{files: fstest.MapFS{
		"ops/gone/ARTIFACT.md": &fstest.MapFile{Data: []byte(agentManifestBody("runbook for the ingest worker"))},
		"ops/kept/ARTIFACT.md": &fstest.MapFile{Data: []byte(agentManifestBody("checklist for the on-call handover"))},
	}, reference: "r1"}
	if _, err := ingest.SourceIngest(ctx, st, provider, cfg, nil, nil); err != nil {
		t.Fatalf("first cycle: %v", err)
	}
	// ops/gone leaves the source, and ops/kept loses its declared version,
	// which lint refuses, so nothing in the cycle succeeds.
	provider.files = fstest.MapFS{
		"ops/kept/ARTIFACT.md": &fstest.MapFile{Data: []byte("---\ntype: agent\ndescription: checklist for the on-call handover\nsensitivity: low\n---\n\nbody\n")},
	}
	provider.reference = "r2"
	res, err := ingest.SourceIngest(ctx, st, provider, cfg, nil, nil)
	if !errors.Is(err, ingest.ErrLintFailed) {
		t.Fatalf("second cycle err = %v, want ErrLintFailed", err)
	}
	if res == nil || len(res.Removed) != 1 || res.Removed[0] != "ops/gone" {
		t.Fatalf("second cycle result = %+v, want Removed [ops/gone]", res)
	}
}
