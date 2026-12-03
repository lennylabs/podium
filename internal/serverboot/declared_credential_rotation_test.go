package serverboot

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
)

// startWithGit runs one start that declares the git layer team-finance with
// the git source src, on ref main.
func startWithGit(t *testing.T, st store.Store, src yamlGitSource) {
	t.Helper()
	src.Ref = "main"
	cfg := &Config{declaredLayers: []yamlLayerEntry{{
		ID:         "team-finance",
		Source:     yamlLayerSource{Git: &src},
		Visibility: yamlLayerVisibility{Groups: []string{"acme-finance"}},
	}}}
	if _, err := bootstrapDeclaredLayers(st, "default", cfg, nil, nil, false, collocatedVectorIngest{}); err != nil {
		t.Fatalf("bootstrapDeclaredLayers: %v", err)
	}
}

// Spec: §7.3.1 (Declared layers, Declared repository credentials) — a start
// compares the declared repo with the credential removed, so a start that
// rotates only the credential keeps last_ingested_ref: a new token, a new
// username and token, new URL userinfo, and a move from URL userinfo to the
// credential keys. A start whose remote itself changes empties it.
func TestBootstrapDeclaredLayers_CredentialRotationKeepsIngestedRef(t *testing.T) {
	const remote = "https://git.acme.com/acme/finance.git"
	cases := []struct {
		name     string
		from, to yamlGitSource
	}{
		{"token", yamlGitSource{Repo: remote, Token: declaredTokenNode("t0k3n-1")}, yamlGitSource{Repo: remote, Token: declaredTokenNode("t0k3n-2")}},
		{"username and token", yamlGitSource{Repo: remote, Username: "deploy-1", Token: declaredTokenNode("t0k3n-1")}, yamlGitSource{Repo: remote, Username: "deploy-2", Token: declaredTokenNode("t0k3n-2")}},
		{"url userinfo", yamlGitSource{Repo: "https://deploy:t0k3n-1@git.acme.com/acme/finance.git"}, yamlGitSource{Repo: "https://deploy:t0k3n-2@git.acme.com/acme/finance.git"}},
		{"url to keys", yamlGitSource{Repo: "https://deploy:t0k3n-1@git.acme.com/acme/finance.git"}, yamlGitSource{Repo: remote, Username: "deploy", Token: declaredTokenNode("t0k3n-2")}},
		{"remote", yamlGitSource{Repo: remote, Token: declaredTokenNode("t0k3n-1")}, yamlGitSource{Repo: "https://git.acme.com/acme/payroll.git", Token: declaredTokenNode("t0k3n-1")}},
	}
	at := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	commit := strings.Repeat("c", 40)
	var got []string
	for _, tc := range cases {
		st := newMemoryStoreWithTenant(t)
		startWithGit(t, st, tc.from)
		completeCycle(t, st, "team-finance", commit, at)
		startWithGit(t, st, tc.to)
		lc, err := st.GetLayerConfig(context.Background(), "default", "team-finance")
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%s: ingested_ref=%v ingested_at=%v", tc.name, lc.LastIngestedRef == commit,
			lc.LastIngestedAt != nil && lc.LastIngestedAt.Equal(at)))
	}
	want := strings.Join([]string{
		"token: ingested_ref=true ingested_at=true",
		"username and token: ingested_ref=true ingested_at=true",
		"url userinfo: ingested_ref=true ingested_at=true",
		"url to keys: ingested_ref=true ingested_at=true",
		"remote: ingested_ref=false ingested_at=true",
	}, "\n")
	if strings.Join(got, "\n") != want {
		t.Errorf("declared layer across credential rotations:\n%s\nwant:\n%s", strings.Join(got, "\n"), want)
	}
}

// Spec: §7.3.1 (Removed artifacts) — the reingest runner resolves the source
// provider from the layer as its claim finds it. A caller whose read of the
// layer predates a start that made it a local layer, and that still names a
// source type the registry has no provider for, ingests the stored local
// source.
func TestReingestRunner_ProviderFromTheClaimedLayer(t *testing.T) {
	st := newMemoryStoreWithTenant(t)
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "ops", "runbook"), 0o755); err != nil {
		t.Fatal(err)
	}
	body := "---\ntype: agent\nversion: 1.0.0\ndescription: Runbook\nsensitivity: low\n---\n\nbody\n"
	if err := os.WriteFile(filepath.Join(dir, "ops", "runbook", "ARTIFACT.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.PutLayerConfig(context.Background(), store.LayerConfig{TenantID: "default", ID: "ops", SourceType: "local", LocalPath: dir}); err != nil {
		t.Fatal(err)
	}
	runner := buildReingestRunner(st, &server.Server{}, &Config{}, nil, nil, nil, nil, nil, server.NewAuditVolumeMeter(), false, collocatedVectorIngest{})
	res, err := runner(context.Background(), store.LayerConfig{TenantID: "default", ID: "ops", SourceType: "retired"}, nil)
	if err != nil || res == nil || res.Accepted != 1 {
		t.Fatalf("reingest = %+v, %v; want the stored local source ingested", res, err)
	}
}
