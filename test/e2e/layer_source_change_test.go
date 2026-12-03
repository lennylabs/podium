package e2e

// End-to-end tests for the source change of a git layer: an update that
// changes its ref, and a start that writes another declared ref, empty the
// layer's last ingested reference, so a strict layer moved to an unrelated
// history ingests it on its next cycle, refuses a later force push again, and
// keeps its attestation mark.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/registry/filesystem"
)

// orphanBranch points HEAD at branch with no commit and empties the
// worktree, so the next commit starts a history that shares no commit with
// any other branch. A branch that exists is replaced, which is a force push
// of that branch to an unrelated history.
func orphanBranch(t testing.TB, g *gitJourneyRepo, branch string) {
	t.Helper()
	name := plumbing.NewBranchReferenceName(branch)
	if err := g.repo.Storer.RemoveReference(name); err != nil {
		t.Fatalf("remove %s: %v", branch, err)
	}
	if err := g.repo.Storer.SetReference(plumbing.NewSymbolicReference(plumbing.HEAD, name)); err != nil {
		t.Fatalf("point HEAD at %s: %v", branch, err)
	}
	entries, err := os.ReadDir(g.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != ".git" {
			if err := os.RemoveAll(filepath.Join(g.dir, e.Name())); err != nil {
				t.Fatal(err)
			}
		}
	}
	idx, err := g.repo.Storer.Index()
	if err != nil {
		t.Fatal(err)
	}
	idx.Entries = nil
	if err := g.repo.Storer.SetIndex(idx); err != nil {
		t.Fatal(err)
	}
}

// commitAll stages every file of the worktree and commits it.
func commitAll(t testing.TB, g *gitJourneyRepo, message string) {
	t.Helper()
	if err := g.wt.AddWithOptions(&git.AddOptions{All: true}); err != nil {
		t.Fatalf("git add: %v", err)
	}
	if _, err := g.wt.Commit(message, &git.CommitOptions{
		Author: &object.Signature{Name: "alice", Email: "alice@acme.com", When: time.Now()},
	}); err != nil {
		t.Fatalf("git commit %q: %v", message, err)
	}
}

// branchHead returns the commit branch names.
func branchHead(t testing.TB, g *gitJourneyRepo, branch string) string {
	t.Helper()
	ref, err := g.repo.Reference(plumbing.NewBranchReferenceName(branch), true)
	if err != nil {
		t.Fatalf("resolve %s: %v", branch, err)
	}
	return ref.Hash().String()
}

// reingestCode runs one reingest of layer id and returns its status and the
// error code of a refusal.
func reingestCode(t *testing.T, srv *serverProc, id string) (int, string) {
	t.Helper()
	st, body := apiDo(t, "POST", srv.BaseURL+"/v1/layers/reingest?id="+id, nil)
	return st, writeCodeOf(body)
}

// writeCodeOf returns the code of an error envelope, or the empty string.
func writeCodeOf(body []byte) string {
	_, rest, ok := strings.Cut(string(body), `"code":`)
	if !ok {
		return ""
	}
	rest = strings.TrimLeft(rest, ` "`)
	code, _, _ := strings.Cut(rest, `"`)
	return code
}

// Spec: §7.3.1 (Patch semantics on the update body, Snapshot) — through the
// binary, a git layer under the strict force-push policy whose ref an update
// moves to a branch with an unrelated history ingests that branch on its next
// cycle, because the update emptied last_ingested_ref and the cycle makes no
// force-push comparison. The cycle records the new branch's commit, and a
// later force push of that branch is refused again with
// ingest.history_rewritten.
// Matrix: §6.10 (ingest.history_rewritten)
func TestLayerSourceChange_StrictLayerRecoversAfterARefUpdate(t *testing.T) {
	t.Parallel()
	repo := newGitJourneyRepo(t)
	repo.commitAgentArtifact(t, "ops/runbook", "1.0.0", "Runbook for the ingest worker", "master")
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_SIGN=none"}, "serve", "--standalone")
	st, body := apiDo(t, "POST", srv.BaseURL+"/v1/layers", map[string]any{
		"id": "team", "source_type": "git", "repo": repo.url(), "ref": "master", "force_push_policy": "strict",
	})
	apiWantStatus(t, st, 201, "register the strict git layer", body)
	st, code := reingestCode(t, srv, "team")
	apiWantStatus(t, st, 200, "first reingest "+code, nil)

	orphanBranch(t, repo, "rewrite")
	repo.commitAgentArtifact(t, "ops/runbook", "2.0.0", "Runbook for the rewritten ingest worker", "rewrite")
	head := branchHead(t, repo, "rewrite")
	st, body = apiDo(t, "PUT", srv.BaseURL+"/v1/layers/update?id=team", map[string]any{"ref": "rewrite"})
	apiWantStatus(t, st, 200, "update the ref", body)
	moved := shownLayer(t, srv.BaseURL, "team")

	st, code = reingestCode(t, srv, "team")
	recovered := shownLayer(t, srv.BaseURL, "team")
	loadSt, loaded := loadArtifact(t, srv, "ops/runbook", "")

	orphanBranch(t, repo, "rewrite")
	repo.commitAgentArtifact(t, "ops/runbook", "3.0.0", "Runbook after a force push", "force push")
	refusedSt, refusedCode := reingestCode(t, srv, "team")

	got := fmt.Sprintf("after update ref=%v ingested_ref=%q ingested_at=%v\nreingest=%d %s recorded=%v load=%d %s\nforce push=%d %s",
		moved["ref"], moved["last_ingested_ref"], moved["last_ingested_at"] != nil,
		st, code, recovered["last_ingested_ref"] == head, loadSt, loaded.Version,
		refusedSt, refusedCode)
	want := "after update ref=rewrite ingested_ref=\"\" ingested_at=true\n" +
		"reingest=200  recorded=true load=200 2.0.0\n" +
		"force push=409 ingest.history_rewritten"
	if got != want {
		t.Errorf("strict layer across a ref update:\n%s\nwant:\n%s\nserver log:\n%s", got, want, srv.log())
	}
}

// Spec: §7.3.1 (Declared layers, Snapshot) — through the binary, a start
// whose registry.yaml moves a declared strict git layer to a branch with an
// unrelated history empties last_ingested_ref and keeps last_ingested_at,
// and the next reingest ingests the branch. An unchanged declaration at a
// later start keeps the reference the cycle recorded.
func TestLayerSourceChange_StrictLayerRecoversAfterADeclaredRefChange(t *testing.T) {
	t.Parallel()
	repo := newGitJourneyRepo(t)
	repo.commitAgentArtifact(t, "ops/runbook", "1.0.0", "Runbook for the ingest worker", "master")
	orphanBranch(t, repo, "rewrite")
	repo.commitAgentArtifact(t, "ops/runbook", "2.0.0", "Runbook for the rewritten ingest worker", "rewrite")

	home := t.TempDir()
	cfgPath := declaredGitConfig(t, home, "team", repo.url(), "force_push_policy: strict")
	env := []string{"HOME=" + home, "PODIUM_CONFIG_FILE=" + cfgPath,
		"PODIUM_SQLITE_PATH=" + filepath.Join(home, "podium.db"), "PODIUM_SIGN=none"}
	srv := startServerArgs(t, env, "serve", "--standalone")
	st, code := reingestCode(t, srv, "team")
	apiWantStatus(t, st, 200, "first reingest "+code, nil)
	stopProc(srv.cmd)

	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte(strings.Replace(string(raw), "ref: master", "ref: rewrite", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	srv2 := startServerArgs(t, env, "serve", "--standalone")
	moved := shownLayer(t, srv2.BaseURL, "team")
	st, code = reingestCode(t, srv2, "team")
	recorded := shownLayer(t, srv2.BaseURL, "team")
	loadSt, loaded := loadArtifact(t, srv2, "ops/runbook", "")
	stopProc(srv2.cmd)
	srv3 := startServerArgs(t, env, "serve", "--standalone")
	kept := shownLayer(t, srv3.BaseURL, "team")

	head := branchHead(t, repo, "rewrite")
	got := fmt.Sprintf("after start ref=%v ingested_ref=%q ingested_at=%v\nreingest=%d %s recorded=%v load=%d %s\nunchanged start recorded=%v",
		moved["ref"], moved["last_ingested_ref"], moved["last_ingested_at"] != nil,
		st, code, recorded["last_ingested_ref"] == head, loadSt, loaded.Version, kept["last_ingested_ref"] == head)
	want := "after start ref=rewrite ingested_ref=\"\" ingested_at=true\n" +
		"reingest=200  recorded=true load=200 2.0.0\n" +
		"unchanged start recorded=true"
	if got != want {
		t.Errorf("declared strict layer across a ref change:\n%s\nwant:\n%s\nserver log:\n%s", got, want, srv2.log())
	}
}

// Spec: §7.3.1 (Patch semantics on the update body), §4.7.11 (Attestation
// record) — through the binary, an update that moves a git layer under warn
// to another ref empties last_ingested_ref and leaves the attestation mark
// that the last passing cycle recorded, and a cycle of the new, unsigned ref
// leaves it as well.
func TestLayerSourceChange_AttestationMarkSurvivesARefChange(t *testing.T) {
	t.Parallel()
	h := sh.New(t)
	home := t.TempDir()
	rootFile := writeE2EFile(t, home, "github.json", h.TrustedRootJSON(sh.GitHubStyleRoot()...))
	cfgPath := writeE2EFile(t, home, "registry.yaml", []byte("registry:\n  sigstore:\n    instances:\n      - name: github\n        trusted_root: "+rootFile+"\n"))
	srv := startServerArgs(t, []string{"HOME=" + home, "PODIUM_CONFIG_FILE=" + cfgPath, "PODIUM_INGEST_OFFLINE=true", "PODIUM_SIGN=none"}, "serve", "--standalone")

	repo := newGitJourneyRepo(t)
	repo.commitAgentArtifact(t, "finance/ap/pay-invoice", "1.0.0", "Pay vendor invoices", "unsigned")
	signE2ELayer(t, h, repo.dir, time.Minute)
	commitAll(t, repo, "sign the layer")
	st, body := apiDo(t, "POST", srv.BaseURL+"/v1/layers", map[string]any{
		"id": "finance", "source_type": "git", "repo": repo.url(), "ref": "master", "trust_mode": "warn",
		"trust_requirements": []map[string]any{{"signers": []map[string]any{{"issuer": sh.DefaultIssuer, "identity": sh.DefaultSAN, "instance": "github"}}}},
	})
	apiWantStatus(t, st, 201, "register the git layer under warn", body)
	st, code := reingestCode(t, srv, "finance")
	apiWantStatus(t, st, 200, "signed reingest "+code, nil)
	signed := shownLayer(t, srv.BaseURL, "finance")
	if signed["attestation_status"] != "ok" || signed["attestation_mark"] == nil {
		t.Fatalf("record after the signed reingest: %v %v\nserver log:\n%s", signed["attestation_status"], signed["attestation_mark"], srv.log())
	}

	orphanBranch(t, repo, "unsigned")
	repo.commitAgentArtifact(t, "finance/ap/pay-invoice", "2.0.0", "Pay vendor invoices from the new history", "unsigned")
	st, body = apiDo(t, "PUT", srv.BaseURL+"/v1/layers/update?id=finance", map[string]any{"ref": "unsigned"})
	apiWantStatus(t, st, 200, "update the ref", body)
	moved := shownLayer(t, srv.BaseURL, "finance")
	st, code = reingestCode(t, srv, "finance")
	after := shownLayer(t, srv.BaseURL, "finance")

	got := fmt.Sprintf("after update ingested_ref=%q mark=%v\nreingest=%d %s mark=%v",
		moved["last_ingested_ref"], moved["attestation_mark"] == signed["attestation_mark"],
		st, code, after["attestation_mark"] == signed["attestation_mark"])
	want := "after update ingested_ref=\"\" mark=true\nreingest=200  mark=true"
	if got != want {
		t.Errorf("attestation mark across a ref change:\n%s\nwant:\n%s\nlayer: %v\nserver log:\n%s", got, want, after, srv.log())
	}
}

// signGitLayer replaces the attestation directory of the worktree with one
// bundle over its packages whose certificate records commit as the signed
// commit, timestamped at offset from the harness clock, and commits it.
func signGitLayer(t *testing.T, h *sh.Harness, g *gitJourneyRepo, offset time.Duration, commit string) {
	t.Helper()
	attDir := filepath.Join(g.dir, ".podium", "attestations")
	if err := os.RemoveAll(attDir); err != nil {
		t.Fatal(err)
	}
	content, err := filesystem.LayerContent(filesystem.Layer{ID: "finance", Path: g.dir})
	if err != nil {
		t.Fatal(err)
	}
	subjects := []sh.Subject{{Name: ".podium/layer", SHA256: strings.TrimPrefix(attest.LayerDigest(content), "sha256:")}}
	for _, s := range content.Subjects {
		subjects = append(subjects, sh.Subject{Name: s.Name, SHA256: strings.TrimPrefix(s.Digest, "sha256:")})
	}
	bundle := h.DSSEBundle(sh.Statement(t, "https://slsa.dev/provenance/v1", subjects...),
		sh.WithTimestamp(sh.TSAPrimary, sh.WithGenTime(h.Clock().Add(offset))),
		sh.WithLeaf(sh.LeafSource(sh.Source{Digest: commit})))
	if err := os.MkdirAll(attDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(attDir, attest.BundleFileName(bundle)), bundle, 0o644); err != nil {
		t.Fatal(err)
	}
	commitAll(t, g, "sign "+commit)
}

// reingestRefusal runs one reingest of layer id and returns its status, and
// the code and details.constraint of a refusal.
func reingestRefusal(t *testing.T, srv *serverProc, id string) (int, string, string) {
	t.Helper()
	st, body := apiDo(t, "POST", srv.BaseURL+"/v1/layers/reingest?id="+id, nil)
	var env struct {
		Code    string         `json:"code"`
		Details map[string]any `json:"details"`
	}
	_ = json.Unmarshal(body, &env)
	constraint, _ := env.Details["constraint"].(string)
	return st, env.Code, constraint
}

// Spec: §7.3.1 (Patch semantics on the update body), §4.7.11 (Attestation
// record, Layer step, Mark reset) — through the binary, an update that moves a
// git layer under require to a branch with an unrelated history empties
// last_ingested_ref and keeps the attestation mark and the recorded commit.
// A cycle of the new branch carrying the earlier bundle is refused with
// ingest.attestation_stale (not_in_history), because the signed commit is not
// in the branch's history. Once the branch is signed on its own history, a
// cycle is refused with ingest.attestation_stale (not_descendant), because
// its signed commit does not descend from the recorded one, and the registry
// keeps serving the earlier version. A
// reingest that resets the mark accepts the new branch and records its
// signed commit.
func TestLayerSourceChange_RequireLayerNeedsAMarkResetAfterARefChange(t *testing.T) {
	t.Parallel()
	h := sh.New(t)
	home := t.TempDir()
	rootFile := writeE2EFile(t, home, "github.json", h.TrustedRootJSON(sh.GitHubStyleRoot()...))
	cfgPath := writeE2EFile(t, home, "registry.yaml", []byte("registry:\n  sigstore:\n    instances:\n      - name: github\n        trusted_root: "+rootFile+"\n"))
	srv := startServerArgs(t, []string{"HOME=" + home, "PODIUM_CONFIG_FILE=" + cfgPath, "PODIUM_INGEST_OFFLINE=true", "PODIUM_SIGN=none"}, "serve", "--standalone")

	repo := newGitJourneyRepo(t)
	repo.commitAgentArtifact(t, "finance/ap/pay-invoice", "1.0.0", "Pay vendor invoices", "content")
	signed := branchHead(t, repo, "master")
	signGitLayer(t, h, repo, time.Minute, signed)
	st, body := apiDo(t, "POST", srv.BaseURL+"/v1/layers", map[string]any{
		"id": "finance", "source_type": "git", "repo": repo.url(), "ref": "master", "trust_mode": "require",
		"trust_requirements": []map[string]any{{"signers": []map[string]any{{"issuer": sh.DefaultIssuer, "identity": sh.DefaultSAN, "instance": "github"}}}},
	})
	apiWantStatus(t, st, 201, "register the git layer under require", body)
	st, code, _ := reingestRefusal(t, srv, "finance")
	apiWantStatus(t, st, 200, "signed reingest "+code, nil)
	first := shownLayer(t, srv.BaseURL, "finance")

	// The new branch first carries the signed content and bundle of master,
	// whose signed commit is not in its history.
	bundles, err := filepath.Glob(filepath.Join(repo.dir, ".podium", "attestations", "*"))
	if err != nil || len(bundles) != 1 {
		t.Fatalf("bundles = %v, %v", bundles, err)
	}
	oldBundle, err := os.ReadFile(bundles[0])
	if err != nil {
		t.Fatal(err)
	}
	orphanBranch(t, repo, "rewrite")
	// The message differs from master's, so the root commit is a new commit
	// even when the clock has not moved past the second of master's.
	repo.commitAgentArtifact(t, "finance/ap/pay-invoice", "1.0.0", "Pay vendor invoices", "content on rewrite")
	if err := os.MkdirAll(filepath.Dir(bundles[0]), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bundles[0], oldBundle, 0o644); err != nil {
		t.Fatal(err)
	}
	commitAll(t, repo, "carry the earlier bundle")
	st, body = apiDo(t, "PUT", srv.BaseURL+"/v1/layers/update?id=finance", map[string]any{"ref": "rewrite"})
	apiWantStatus(t, st, 200, "update the ref", body)
	moved := shownLayer(t, srv.BaseURL, "finance")
	carriedSt, carriedCode, carriedConstraint := reingestRefusal(t, srv, "finance")

	// The branch is then signed on its own history.
	repo.commitAgentArtifact(t, "finance/ap/pay-invoice", "2.0.0", "Pay vendor invoices from the new history", "content")
	rewritten := branchHead(t, repo, "rewrite")
	signGitLayer(t, h, repo, 2*time.Minute, rewritten)
	refusedSt, refusedCode, refusedConstraint := reingestRefusal(t, srv, "finance")
	_, served := loadArtifact(t, srv, "finance/ap/pay-invoice", "")
	reset := runPodium(t, "", brEnv(srv.BaseURL), "layer", "reingest", "finance", "--reset-attestation-mark")
	after := shownLayer(t, srv.BaseURL, "finance")
	_, accepted := loadArtifact(t, srv, "finance/ap/pay-invoice", "")

	got := fmt.Sprintf("first status=%v commit=%v\n"+
		"after update ingested_ref=%q mark=%v commit=%v\n"+
		"carried bundle=%d %s %s\n"+
		"reingest=%d %s %s served=%s\n"+
		"reset exit=%d status=%v commit=%v served=%s",
		first["attestation_status"], first["attested_commit"] == signed,
		moved["last_ingested_ref"], moved["attestation_mark"] == first["attestation_mark"], moved["attested_commit"] == signed,
		carriedSt, carriedCode, carriedConstraint,
		refusedSt, refusedCode, refusedConstraint, served.Version,
		reset.Exit, after["attestation_status"], after["attested_commit"] == rewritten, accepted.Version)
	want := "first status=ok commit=true\n" +
		"after update ingested_ref=\"\" mark=true commit=true\n" +
		"carried bundle=422 ingest.attestation_stale not_in_history\n" +
		"reingest=422 ingest.attestation_stale not_descendant served=1.0.0\n" +
		"reset exit=0 status=ok commit=true served=2.0.0"
	if got != want {
		t.Errorf("require layer across a ref change:\n%s\nwant:\n%s\nreset stderr: %s\nserver log:\n%s", got, want, reset.Stderr, srv.log())
	}
}
