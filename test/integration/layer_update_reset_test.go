package integration

// Integration tests for the §4.7.11 mark reset that a layer update carries
// with the trust policy: the layer endpoint over a store, a signed layer, and
// ingest cycles of a git-like source that answers lineage queries, run beside
// the update.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/clock"
	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/layer/source"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/spi"
	"github.com/lennylabs/podium/pkg/store"
)

const (
	resetRepo     = "https://github.com/acme/layer"
	resetIdentity = resetRepo + "/.github/workflows/attest.yml@refs/heads/main"
)

// Commits of the signed branch the tests name. restored is the commit a
// restore records, earlier the one a cycle recorded before it, and tip a
// commit that descends from both. stray descends from neither.
var (
	earlierCommit  = strings.Repeat("1", 40)
	restoredCommit = strings.Repeat("2", 40)
	tipCommit      = strings.Repeat("3", 40)
	strayCommit    = strings.Repeat("4", 40)
)

// lineageSource is a source over a local directory that answers lineage
// queries as a git source does, from the descendants it is told, and records
// the base of each query.
type lineageSource struct {
	dir string
	// mu guards bases and ref, which the cycles read and append to from
	// their goroutines.
	mu    sync.Mutex
	bases []string
	// ref is the snapshot reference, a run of f when empty.
	ref string
}

func (s *lineageSource) ID() string                   { return "lineage" }
func (s *lineageSource) Trigger() source.TriggerModel { return source.TriggerManual }
func (s *lineageSource) AnswersLineage() bool         { return true }

func (s *lineageSource) Snapshot(context.Context, source.LayerConfig) (*source.Snapshot, error) {
	s.mu.Lock()
	ref := s.ref
	s.mu.Unlock()
	if ref == "" {
		ref = strings.Repeat("f", 40)
	}
	return &source.Snapshot{Reference: ref, Files: source.ConfinedFS(s.dir)}, nil
}

// setRef sets the snapshot reference of the next cycles.
func (s *lineageSource) setRef(ref string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ref = ref
}

// Lineage answers in_lineage for a commit that equals the base, for the tip,
// and for any commit when there is no base, and not_descendant otherwise.
func (s *lineageSource) Lineage(_ context.Context, _ source.LayerConfig, _, base string, commits []string) ([]source.LineageAnswer, error) {
	s.mu.Lock()
	s.bases = append(s.bases, base)
	s.mu.Unlock()
	out := make([]source.LineageAnswer, len(commits))
	for i, c := range commits {
		out[i] = source.NotDescendant
		if base == "" || c == base || c == tipCommit {
			out[i] = source.InLineage
		}
	}
	return out, nil
}

// lastBase returns the base of the last lineage query.
func (s *lineageSource) lastBase() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.bases) == 0 {
		return "<none>"
	}
	return s.bases[len(s.bases)-1]
}

// pausingStore runs hooks around the next attestation record write and the
// next link write, so a test can land an update before or after a running
// cycle's record write or link write.
type pausingStore struct {
	*store.Memory
	// mu guards the hooks, which a test sets while a cycle may run.
	mu                      sync.Mutex
	before, after           func()
	linksBefore, linksAfter func()
}

// pauseNext installs hooks for the next record write.
func (s *pausingStore) pauseNext(before, after func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.before, s.after = before, after
}

// pauseLinks installs hooks for the next link write.
func (s *pausingStore) pauseLinks(before, after func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.linksBefore, s.linksAfter = before, after
}

func (s *pausingStore) WriteLayerAttestation(ctx context.Context, tenantID, layerID, claim string, w store.AttestationWrite) error {
	s.mu.Lock()
	before, after := s.before, s.after
	s.before, s.after = nil, nil
	s.mu.Unlock()
	if before != nil {
		before()
	}
	err := s.Memory.WriteLayerAttestation(ctx, tenantID, layerID, claim, w)
	if after != nil {
		after()
	}
	return err
}

func (s *pausingStore) WriteAttestations(ctx context.Context, tenantID, layerID, claim string, w store.AttestationWrites) (store.AttestationWriteResult, error) {
	s.mu.Lock()
	before, after := s.linksBefore, s.linksAfter
	if claim != "" {
		s.linksBefore, s.linksAfter = nil, nil
	} else {
		before, after = nil, nil
	}
	s.mu.Unlock()
	if before != nil {
		before()
	}
	res, err := s.Memory.WriteAttestations(ctx, tenantID, layerID, claim, w)
	if after != nil {
		after()
	}
	return res, err
}

// resetFixture is the git layer team under require, signed by a GitHub
// Actions workflow of its repository, behind a layer endpoint that records
// the cycles a policy change requests.
type resetFixture struct {
	t     *testing.T
	h     *sh.Harness
	st    *pausingStore
	src   *lineageSource
	att   *ingest.AttestationConfig
	clock *clock.Frozen
	base  string
	// mu guards requested, which the endpoint appends to.
	mu        sync.Mutex
	requested []string
}

func newResetFixture(t *testing.T) *resetFixture {
	t.Helper()
	ctx := context.Background()
	h := sh.New(t)
	root, err := sign.ParseAttestationRoot(h.TrustedRootJSON(sh.GitHubStyleRoot()...))
	if err != nil {
		t.Fatal(err)
	}
	f := &resetFixture{t: t, h: h, st: &pausingStore{Memory: store.NewMemory()}, src: &lineageSource{dir: t.TempDir()},
		att:   &ingest.AttestationConfig{Instances: map[string]sign.AttestationInstance{"github": {Name: "github", Root: root}}},
		clock: clock.NewFrozen(time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC))}
	for p, body := range map[string]string{
		"finance/pay/ARTIFACT.md":   "---\ntype: agent\nversion: 1.0.0\ndescription: Pay an invoice\nsensitivity: low\n---\n\nPay.\n",
		"finance/close/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: Close the books\nsensitivity: low\n---\n\nClose.\n",
	} {
		if err := os.MkdirAll(filepath.Join(f.src.dir, filepath.Dir(p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.src.dir, p), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.st.CreateTenant(ctx, store.Tenant{ID: "default", Name: "default"}); err != nil {
		t.Fatal(err)
	}
	if err := f.st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "default", ID: "team", SourceType: "git", Repo: resetRepo, Ref: "main",
		TrustMode: "require", TrustRequirements: resetRequirement()}); err != nil {
		t.Fatal(err)
	}
	ep := server.NewLayerEndpoint(f.st, "default", server.NewModeTracker()).
		WithTrustInstances(layer.TrustInstances(func(n string) bool { return n == "github" })).
		WithTrustPolicyChange(func(_ context.Context, cfg store.LayerConfig, _ string) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.requested = append(f.requested, cfg.ID)
		})
	ts := httptest.NewServer(ep.Handler())
	t.Cleanup(ts.Close)
	f.base = ts.URL
	return f
}

// resetRequirement is the requirement of the layer's own signing workflow.
func resetRequirement() []store.TrustRequirement {
	return []store.TrustRequirement{{PredicateType: asPredicateType, Signers: []store.TrustSigner{{
		Issuer: sh.GitHubActionsIssuer, Identity: resetIdentity, Instance: "github",
		SourceRepository: resetRepo, SourceRepositoryRef: "refs/heads/main"}}}}
}

// signAt places one bundle over the layer as it stands, signed by the
// layer's workflow at commit and timestamped at offset from the harness
// clock.
func (f *resetFixture) signAt(commit string, offset time.Duration) {
	f.t.Helper()
	content, err := ingest.LayerContent(os.DirFS(f.src.dir))
	if err != nil {
		f.t.Fatal(err)
	}
	subjects := []sh.Subject{{Name: ".podium/layer", SHA256: strings.TrimPrefix(attest.LayerDigest(content), "sha256:")}}
	for _, s := range content.Subjects {
		subjects = append(subjects, sh.Subject{Name: s.Name, SHA256: strings.TrimPrefix(s.Digest, "sha256:")})
	}
	bundle := f.h.DSSEBundle(sh.Statement(f.t, asPredicateType, subjects...),
		sh.WithTimestamp(sh.TSAPrimary, sh.WithGenTime(f.h.Clock().Add(offset))),
		sh.WithLeaf(sh.GitHubActionsLeaf(resetIdentity, sh.Source{Repository: resetRepo, Ref: "refs/heads/main", Digest: commit})))
	dir := filepath.Join(f.src.dir, ".podium", "attestations")
	if err := os.RemoveAll(dir); err != nil {
		f.t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, attest.BundleFileName(bundle)), bundle, 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// cycle runs one ingest cycle of team that claims the layer the ordinary
// way, under the freeze windows given.
func (f *resetFixture) cycle(windows ...ingest.FreezeWindow) (*ingest.Result, error) {
	lc, err := f.st.GetLayerConfig(context.Background(), "default", "team")
	if err != nil {
		return nil, err
	}
	return ingest.SourceIngestWithOptions(context.Background(), f.st, f.src, lc, ingest.SourceIngestOptions{
		Attestation: f.att, Clock: f.clock, FreezeWindows: windows})
}

// record returns the stored attestation record of team.
func (f *resetFixture) record() store.AttestationRecord {
	f.t.Helper()
	lc, err := f.st.GetLayerConfig(context.Background(), "default", "team")
	if err != nil {
		f.t.Fatal(err)
	}
	return lc.AttestationRecord
}

// manifests returns the number of live versions the store holds.
func (f *resetFixture) manifests() int {
	f.t.Helper()
	rows, err := f.st.ListManifests(context.Background(), "default")
	if err != nil {
		f.t.Fatal(err)
	}
	return len(rows)
}

// layerObject returns the layer object of id from the layer read, as
// `podium layer show <id>` prints it.
func (f *resetFixture) layerObject(id string) map[string]json.RawMessage {
	f.t.Helper()
	resp, err := http.Get(f.base + "/v1/layers")
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var list struct {
		Layers []map[string]json.RawMessage `json:"layers"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		f.t.Fatal(err)
	}
	for _, l := range list.Layers {
		if string(l["id"]) == `"`+id+`"` {
			return l
		}
	}
	f.t.Fatalf("no layer %s in the layer read", id)
	return nil
}

// restore sends the update that `podium layer update --restore-trust-from`
// sends for the saved layer object, and returns the status and the body.
func (f *resetFixture) restore(id string, saved map[string]json.RawMessage) (int, string) {
	f.t.Helper()
	body := map[string]any{"reset_attestation_mark": true}
	for name, cleared := range map[string]any{"trust_mode": "", "trust_layer_root": "", "trust_requirements": []any{}, "trust_require_types": []any{}} {
		body[name] = cleared
		if v, ok := saved[name]; ok && string(v) != "null" {
			body[name] = v
		}
	}
	// A local layer's commit is not sent (§7.3.1 Layer CLI).
	if v, ok := saved["attested_commit"]; ok && string(saved["source_type"]) != `"local"` {
		var commit string
		if err := json.Unmarshal(v, &commit); err != nil {
			f.t.Fatal(err)
		}
		body["to_commit"] = commit
	}
	return f.put(id, body)
}

// put sends an update body for id.
func (f *resetFixture) put(id string, body map[string]any) (int, string) {
	f.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		f.t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPut, f.base+"/v1/layers/update?id="+id, bytes.NewReader(raw))
	if err != nil {
		f.t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out)
}

// policyMembers returns the trust policy members and the attested commit of
// a layer object, for a member-by-member comparison.
func policyMembers(obj map[string]json.RawMessage) string {
	var out []string
	for _, name := range []string{"trust_mode", "trust_requirements", "trust_require_types", "trust_layer_root", "attested_commit"} {
		out = append(out, name+"="+string(obj[name]))
	}
	return strings.Join(out, "\n")
}

// refusalOf returns the code and the constraint of an attestation refusal.
func refusalOf(err error) string {
	e, ok := spi.AsError(err)
	if !ok {
		return "no envelope: " + err.Error()
	}
	c, _ := e.Details["constraint"].(string)
	return e.Code + " " + c
}

// Spec: §4.7.11 (Mark reset, Re-evaluation), §7.3.1 (Layer CLI) — a layer
// object saved from the layer read restores, after the policy and the record
// were lost, every trust policy member and the attested commit in one
// update, which requests a cycle. That cycle claims the layer the ordinary
// way, queries the lineage against the restored commit, refuses a signed
// state that does not descend from it, and accepts one that does.
func TestLayerUpdateReset_RestoreFromASavedObject(t *testing.T) {
	t.Parallel()
	f := newResetFixture(t)
	ctx := context.Background()
	f.signAt(restoredCommit, time.Minute)
	if _, err := f.cycle(); err != nil || f.record().Commit != restoredCommit {
		t.Fatalf("first cycle: %v, record %+v", err, f.record())
	}
	saved := f.layerObject("team")
	// The rollback drops the policy and the record.
	lc, err := f.st.GetLayerConfig(ctx, "default", "team")
	if err != nil {
		t.Fatal(err)
	}
	lc.TrustMode, lc.TrustRequirements = "", nil
	if err := f.st.PutLayerConfig(ctx, lc); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := f.st.ClaimLayerIngestWithReset(ctx, "default", "team", "rollback", ""); err != nil {
		t.Fatal(err)
	}
	if status, out := f.restore("team", saved); status != http.StatusOK {
		t.Fatalf("restore: %d %s", status, out)
	}
	restored := f.layerObject("team")
	if policyMembers(restored) != policyMembers(saved) || restored["attestation_mark"] != nil {
		t.Fatalf("restored members\n%s\nsaved\n%s", policyMembers(restored), policyMembers(saved))
	}
	f.mu.Lock()
	requested := strings.Join(f.requested, ",")
	f.mu.Unlock()
	if requested != "team" {
		t.Fatalf("requested cycles %q", requested)
	}
	f.signAt(strayCommit, 2*time.Minute)
	if _, err := f.cycle(); !errors.Is(err, ingest.ErrAttestationRefused) || refusalOf(err) != ingest.CodeAttestationStale+" not_descendant" ||
		f.src.lastBase() != restoredCommit {
		t.Fatalf("stray commit: %v, base %s", err, f.src.lastBase())
	}
	f.signAt(tipCommit, 3*time.Minute)
	if _, err := f.cycle(); err != nil || f.record().Commit != tipCommit || f.record().Mark == nil {
		t.Fatalf("tip commit: %v, record %+v", err, f.record())
	}
}

// Spec: §4.7.11 (Mark reset), §7.3.1 (Layer CLI, Patch semantics on the
// update body) — a saved layer object with no requirement and one with
// trust_require_types and trust_layer_root each restore every trust policy
// member and the attested commit, compared member by member with the saved
// object, after the policy was changed: a member the object holds as null or
// empty is cleared, and the restore clears the mark.
func TestLayerUpdateReset_RestoreComparesEveryMember(t *testing.T) {
	t.Parallel()
	f := newResetFixture(t)
	ctx := context.Background()
	email := []store.TrustRequirement{{Signers: []store.TrustSigner{{Issuer: sh.DefaultIssuer, Identity: sh.DefaultSAN, Instance: "github"}}}}
	for _, lc := range []store.LayerConfig{
		{TenantID: "default", ID: "plain", SourceType: "git", Repo: resetRepo, Ref: "main"},
		{TenantID: "default", ID: "rooted", SourceType: "local", LocalPath: f.src.dir, TrustMode: "warn", TrustRequirements: email,
			TrustRequireTypes: []string{"agent", "skill"}, TrustLayerRoot: "finance"},
	} {
		if err := f.st.PutLayerConfig(ctx, lc); err != nil {
			t.Fatal(err)
		}
		// Each layer holds a mark, and the git layer a recorded commit.
		commit := map[string]string{"plain": restoredCommit}[lc.ID]
		claimed, _, err := f.st.ClaimLayerIngest(ctx, "default", lc.ID, "seed")
		if err != nil {
			t.Fatal(err)
		}
		if err := f.st.WriteLayerAttestation(ctx, "default", lc.ID, "seed", store.AttestationWrite{Status: "ok", CheckedAt: f.clock.Now(),
			Advance: true, Mark: f.h.Clock(), Commit: commit, ReadMark: claimed.Mark, ReadCommit: claimed.Commit, ReadPolicy: store.PolicyOf(claimed)}); err != nil {
			t.Fatal(err)
		}
	}
	saved := map[string]map[string]json.RawMessage{"plain": f.layerObject("plain"), "rooted": f.layerObject("rooted")}
	changed := map[string]map[string]any{
		"plain":  {"trust_mode": "warn", "trust_requirements": resetRequirement(), "trust_require_types": []string{"agent"}},
		"rooted": {"trust_mode": "none", "trust_requirements": []any{}, "trust_require_types": []any{}, "trust_layer_root": ""},
	}
	for id, body := range changed {
		if status, out := f.put(id, body); status != http.StatusOK {
			t.Fatalf("change %s: %d %s", id, status, out)
		}
		if policyMembers(f.layerObject(id)) == policyMembers(saved[id]) {
			t.Fatalf("the change of %s changed no member", id)
		}
		if status, out := f.restore(id, saved[id]); status != http.StatusOK {
			t.Fatalf("restore %s: %d %s", id, status, out)
		}
		restored := f.layerObject(id)
		if got := policyMembers(restored); got != policyMembers(saved[id]) || restored["attestation_mark"] != nil || saved[id]["attestation_mark"] == nil {
			t.Errorf("%s restored with mark %s\n%s\nsaved\n%s", id, restored["attestation_mark"], got, policyMembers(saved[id]))
		}
	}
}

// Spec: §4.7.11 (Mark reset), §7.3.1 (Removed artifacts) — an update that
// carries the reset while a cycle that claimed the layer earlier is running
// takes no claim: that cycle's record write, which advances the mark, then
// reports it superseded, the restored commit stays, and the cycle that the
// update requests claims the layer and queries the lineage against the
// restored commit. The cycle runs in its own goroutine (go test -race).
func TestLayerUpdateReset_EarlierCycleCannotWriteItsMark(t *testing.T) {
	t.Parallel()
	f := newResetFixture(t)
	f.signAt(earlierCommit, time.Minute)
	if _, err := f.cycle(); err != nil {
		t.Fatalf("first cycle: %v", err)
	}
	f.signAt(tipCommit, 2*time.Minute)
	paused, resume := make(chan struct{}), make(chan struct{})
	f.st.pauseNext(func() { close(paused); <-resume }, nil)
	type outcome struct {
		res *ingest.Result
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := f.cycle()
		done <- outcome{res, err}
	}()
	<-paused
	status, out := f.put("team", map[string]any{"trust_mode": "warn", "reset_attestation_mark": true, "to_commit": restoredCommit})
	close(resume)
	got := <-done
	if status != http.StatusOK || got.err != nil || got.res == nil || !got.res.Superseded {
		t.Fatalf("update %d %s; earlier cycle %+v %v", status, out, got.res, got.err)
	}
	if rec := f.record(); rec.Mark != nil || rec.Commit != restoredCommit {
		t.Fatalf("record after the superseded write: %+v", rec)
	}
	if _, err := f.cycle(); err != nil || f.src.lastBase() != restoredCommit || f.record().Commit != tipCommit {
		t.Fatalf("requested cycle: %v, base %s, record %+v", err, f.src.lastBase(), f.record())
	}
}

// Spec: §4.7.11 (Mark reset, Attestation storage), §4.7.2 — a freeze window
// blocks no update that carries the reset, and a cycle that is no
// break-glass reingest is refused until the window ends. A break-glass
// reingest under require that is running when the reset is stored meets one
// of two orders. When the reset comes first, its record write fails the
// comparison and it stores nothing, and a second break-glass run ingests from
// the restored commit. When its record write came first, it keeps the
// content it writes under the earlier policy and mark, and the reset stays in
// the record: with the reset alone it finishes, and with a policy change it
// stops as superseded at its link write, which applies only while the layer
// stores the policy the cycle read at its claim.
func TestLayerUpdateReset_BreakGlassDuringAFreeze(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name       string
		resetFirst bool
		body       map[string]any
		superseded bool
	}{
		{"reset-first", true, map[string]any{"trust_mode": "warn", "reset_attestation_mark": true, "to_commit": restoredCommit}, true},
		{"record-write-first", false, map[string]any{"reset_attestation_mark": true, "to_commit": restoredCommit}, false},
		{"record-write-first-with-policy", false, map[string]any{"trust_mode": "warn", "reset_attestation_mark": true, "to_commit": restoredCommit}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newResetFixture(t)
			ctx := context.Background()
			// The layer holds a mark and no content.
			claimed, _, err := f.st.ClaimLayerIngest(ctx, "default", "team", "seed")
			if err != nil {
				t.Fatal(err)
			}
			if err := f.st.WriteLayerAttestation(ctx, "default", "team", "seed", store.AttestationWrite{Status: "ok", CheckedAt: f.clock.Now(),
				Advance: true, Mark: f.h.Clock(), Commit: earlierCommit, ReadMark: claimed.Mark, ReadCommit: claimed.Commit, ReadPolicy: store.PolicyOf(claimed)}); err != nil {
				t.Fatal(err)
			}
			now := f.clock.Now()
			freeze := ingest.FreezeWindow{Name: "release", Start: now.Add(-time.Hour), End: now.Add(time.Hour), Blocks: []string{"ingest"}}
			glass := freeze
			glass.BreakGlass, glass.Approvers, glass.Justification, glass.GrantedAt = true, []string{"alice", "bob"}, "hotfix", now
			f.signAt(tipCommit, 2*time.Minute)
			paused, resume := make(chan struct{}), make(chan struct{})
			hold := func() { close(paused); <-resume }
			if c.resetFirst {
				f.st.pauseNext(hold, nil)
			} else {
				f.st.pauseNext(nil, hold)
			}
			type outcome struct {
				res *ingest.Result
				err error
			}
			done := make(chan outcome, 1)
			go func() {
				res, err := f.cycle(glass)
				done <- outcome{res, err}
			}()
			<-paused
			status, out := f.put("team", c.body)
			_, frozenErr := f.cycle(freeze)
			close(resume)
			got := <-done
			if status != http.StatusOK || !errors.Is(frozenErr, ingest.ErrFrozen) {
				t.Fatalf("update during the freeze: %d %s; cycle during the freeze: %v", status, out, frozenErr)
			}
			rec := f.record()
			wantVersions := 2
			if c.resetFirst {
				wantVersions = 0
			}
			if got.err != nil || got.res == nil || got.res.Superseded != c.superseded || f.manifests() != wantVersions ||
				rec.Mark != nil || rec.Commit != restoredCommit {
				t.Fatalf("break-glass cycle %+v %v, %d versions, record %+v", got.res, got.err, f.manifests(), rec)
			}
			if !c.resetFirst {
				if f.src.lastBase() != earlierCommit {
					t.Fatalf("the break-glass cycle queried the lineage against %s", f.src.lastBase())
				}
				return
			}
			if _, err := f.cycle(glass); err != nil || f.src.lastBase() != restoredCommit || f.manifests() != 2 || f.record().Commit != tipCommit {
				t.Fatalf("second break-glass run: %v, base %s, %d versions, record %+v", err, f.src.lastBase(), f.manifests(), f.record())
			}
		})
	}
}
