package server_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
)

// interleavedStore runs another writer's write after a read of the layer
// endpoint, between the endpoint's read and its write. hooks[i] runs after
// the i-th read of the kind on names; a nil entry runs nothing, and reads
// past the last entry run the last one again when repeat is set. Each hook
// writes through the store the wrapper holds, so it is no read of its own.
type interleavedStore struct {
	store.Store
	on     string
	hooks  []func()
	repeat bool
	// mu guards reads, which the handler's goroutine and the test read.
	mu    sync.Mutex
	reads int
}

func (s *interleavedStore) fire(kind string) {
	if kind != s.on {
		return
	}
	s.mu.Lock()
	i := s.reads
	s.reads++
	s.mu.Unlock()
	switch {
	case i < len(s.hooks):
		if s.hooks[i] != nil {
			s.hooks[i]()
		}
	case s.repeat && len(s.hooks) > 0:
		s.hooks[len(s.hooks)-1]()
	}
}

func (s *interleavedStore) readCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads
}

func (s *interleavedStore) GetLayerConfig(ctx context.Context, tenantID, id string) (store.LayerConfig, error) {
	cfg, err := s.Store.GetLayerConfig(ctx, tenantID, id)
	s.fire("get")
	return cfg, err
}

func (s *interleavedStore) ListLayerConfigs(ctx context.Context, tenantID string) ([]store.LayerConfig, error) {
	out, err := s.Store.ListLayerConfigs(ctx, tenantID)
	s.fire("list")
	return out, err
}

func (s *interleavedStore) ListDeletedLayerConfigs(ctx context.Context, tenantID string) ([]store.LayerConfig, error) {
	out, err := s.Store.ListDeletedLayerConfigs(ctx, tenantID)
	s.fire("deleted")
	return out, err
}

// concurrentFixture is a memory store holding the git layer team on ref
// main under trust mode none, and the local layer other, behind a layer
// endpoint whose callers the X-Who header names: admin is a tenant admin,
// alice and bob are authenticated users.
func concurrentFixture(t *testing.T) (*store.Memory, func(*interleavedStore) *httptest.Server) {
	t.Helper()
	ctx := context.Background()
	mem := store.NewMemory()
	if err := mem.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	for _, cfg := range []store.LayerConfig{
		{TenantID: "t", ID: "team", SourceType: "git", Repo: "https://git.acme.com/acme/team.git", Ref: "main", Order: 10, Public: true, TrustMode: "none"},
		{TenantID: "t", ID: "other", SourceType: "local", LocalPath: "/other", Order: 20, Public: true},
	} {
		if err := mem.PutLayerConfig(ctx, cfg); err != nil {
			t.Fatal(err)
		}
	}
	who := map[string]layer.Identity{
		"admin": {Sub: "admin", IsAuthenticated: true},
		"alice": {Sub: "alice", IsAuthenticated: true},
		"bob":   {Sub: "bob", IsAuthenticated: true},
	}
	serve := func(st *interleavedStore) *httptest.Server {
		ep := server.NewLayerEndpoint(st, "t", server.NewModeTracker()).
			WithIdentityResolver(func(r *http.Request) (layer.Identity, error) { return who[r.Header.Get("X-Who")], nil }).
			WithAdminAuth(func(r *http.Request) error {
				if r.Header.Get("X-Who") == "admin" {
					return nil
				}
				return errors.New("not an admin")
			})
		ts := layerMux(ep)
		t.Cleanup(ts.Close)
		return ts
	}
	return mem, serve
}

// startRewrite is a registry start on another replica that rewrites team
// from its declaration: ref release under trust mode require.
func startRewrite(t *testing.T, mem *store.Memory) func() {
	return func() {
		ctx := context.Background()
		cur, err := mem.GetLayerConfig(ctx, "t", "team")
		if err != nil {
			t.Error(err)
			return
		}
		cur.Ref, cur.TrustMode, cur.WebhookSecret, cur.Declared = "release", "require", "", true
		if err := mem.PutDeclaredLayerConfig(ctx, cur); err != nil {
			t.Error(err)
		}
	}
}

// otherWrite is another writer's update of id, a guarded write that changes
// its local path or ref to value.
func otherWrite(t *testing.T, mem *store.Memory, id, value string) func() {
	return func() {
		ctx := context.Background()
		cur, err := mem.GetLayerConfig(ctx, "t", id)
		if err != nil {
			t.Error(err)
			return
		}
		if cur.SourceType == "git" {
			cur.Ref = value
		} else {
			cur.LocalPath = value
		}
		if err := mem.PutLayerConfigKeepingVisibility(ctx, cur); err != nil {
			t.Error(err)
		}
	}
}

// layerLine renders the members of a stored layer these tests compare.
func layerLine(t *testing.T, mem *store.Memory, id string) string {
	t.Helper()
	cfg, err := mem.GetLayerConfig(context.Background(), "t", id)
	if err != nil {
		return id + ": " + err.Error()
	}
	return fmt.Sprintf("%s: ref=%s path=%s trust_mode=%s ord=%d owner=%s user_defined=%v secret=%v",
		id, cfg.Ref, cfg.LocalPath, cfg.TrustMode, cfg.Order, cfg.Owner, cfg.UserDefined, cfg.WebhookSecret != "")
}

// writeCode returns the code of an error envelope, or the empty string.
func writeCode(body []byte) string {
	var env struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &env)
	return env.Code
}

// Spec: §7.3.1 (Concurrent writes of a layer, Declared layers) — an update
// that read the layer before a registry start rewrote it does not put back
// the source and trust policy the start replaced: its write stores nothing,
// and it reads the layer again and applies its body, a webhook-secret
// rotation, to the fresh values.
func TestLayerUpdate_ReappliesAfterAStart(t *testing.T) {
	t.Parallel()
	mem, serve := concurrentFixture(t)
	st := &interleavedStore{Store: mem, on: "get", hooks: []func(){startRewrite(t, mem)}}
	ts := serve(st)
	code, body := doAs(t, http.MethodPut, ts.URL+"/v1/layers/update?id=team", "admin", map[string]any{"rotate_webhook_secret": true})
	got := fmt.Sprintf("status=%d %s", code, layerLine(t, mem, "team"))
	if want := "status=200 team: ref=release path= trust_mode=require ord=10 owner= user_defined=false secret=true"; got != want {
		t.Errorf("update across a start:\n%s\nwant:\n%s\nbody: %s", got, want, body)
	}
}

// Spec: §7.3.1 (Concurrent writes of a layer, Declared layers) — a reorder
// that read the layers before a registry start rewrote one of them writes the
// order alone, after reading every layer again, so the start's source and
// trust policy stay.
func TestLayerReorder_ReappliesAfterAStart(t *testing.T) {
	t.Parallel()
	mem, serve := concurrentFixture(t)
	st := &interleavedStore{Store: mem, on: "list", hooks: []func(){startRewrite(t, mem)}}
	ts := serve(st)
	code, body := doAs(t, http.MethodPost, ts.URL+"/v1/layers/reorder", "admin", map[string]any{"order": []string{"other", "team"}})
	got := fmt.Sprintf("status=%d %s | %s", code, layerLine(t, mem, "team"), layerLine(t, mem, "other"))
	want := "status=200 team: ref=release path= trust_mode=require ord=20 owner= user_defined=false secret=false | " +
		"other: ref= path=/other trust_mode= ord=10 owner= user_defined=false secret=false"
	if got != want {
		t.Errorf("reorder across a start:\n%s\nwant:\n%s\nbody: %s", got, want, body)
	}
}

// Spec: §7.3.1 (Concurrent writes of a layer) — a reorder writes all its
// orders in one store write. When another writer changes a layer it names on
// every attempt, it stores no order, the first named layer's included,
// reads the layers five times in all, and answers 503 registry.unavailable.
func TestLayerReorder_ContendedStoresNoOrder(t *testing.T) {
	t.Parallel()
	mem, serve := concurrentFixture(t)
	n := 0
	bump := func() { n++; otherWrite(t, mem, "team", fmt.Sprintf("r%d", n))() }
	st := &interleavedStore{Store: mem, on: "list", hooks: []func(){bump}, repeat: true}
	ts := serve(st)
	code, body := doAs(t, http.MethodPost, ts.URL+"/v1/layers/reorder", "admin", map[string]any{"order": []string{"other", "team"}})
	got := fmt.Sprintf("status=%d code=%s reads=%d %s | %s", code, writeCode(body), st.readCount(), layerLine(t, mem, "team"), layerLine(t, mem, "other"))
	want := "status=503 code=registry.unavailable reads=5 team: ref=r5 path= trust_mode=none ord=10 owner= user_defined=false secret=false | " +
		"other: ref= path=/other trust_mode= ord=20 owner= user_defined=false secret=false"
	if got != want {
		t.Errorf("contended reorder:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §7.3.1 (Concurrent writes of a layer, The layer object) — an update
// that carries a visibility member counts the attempts of the visibility
// condition and of the guarded writes together: when a cycle's visibility
// write and another writer's update land in turn before each of its writes,
// it stores nothing after five attempts in all, reads the layer once more to
// evaluate its refusals, and answers 503 registry.unavailable.
func TestLayerUpdate_SharedAttemptBound(t *testing.T) {
	t.Parallel()
	mem, serve := concurrentFixture(t)
	ctx := context.Background()
	n := 0
	cycle := func() {
		n++
		cur, err := mem.GetLayerConfig(ctx, "t", "other")
		if err != nil {
			t.Error(err)
			return
		}
		next := cur.VisibilityState()
		next.Visibility.Groups = []string{fmt.Sprintf("g%d", n)}
		if err := mem.SetLayerVisibilityIf(ctx, "t", "other", cur.VisibilityState(), next); err != nil {
			t.Error(err)
		}
	}
	update := func() { n++; otherWrite(t, mem, "other", fmt.Sprintf("/p%d", n))() }
	st := &interleavedStore{Store: mem, on: "get", hooks: []func(){cycle, update, cycle, update, cycle, update, cycle}}
	ts := serve(st)
	code, body := doAs(t, http.MethodPut, ts.URL+"/v1/layers/update?id=other", "admin", map[string]any{"organization": true})
	cfg, err := mem.GetLayerConfig(ctx, "t", "other")
	if err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprintf("status=%d code=%s reads=%d organization=%v groups=%v path=%s", code, writeCode(body), st.readCount(), cfg.Organization, cfg.Groups, cfg.LocalPath)
	if want := "status=503 code=registry.unavailable reads=6 organization=false groups=[g5] path=/p6"; got != want {
		t.Errorf("contended update:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §7.3.1 (Concurrent writes of a layer) — a register whose write meets
// a layer another writer changed after its read is evaluated again against
// the stored layer, the layer write authorization rule included: alice's
// registration of her own layer, which an administrator gave to bob in
// between, is refused with auth.forbidden, and bob's layer stays.
func TestLayerRegister_ReevaluatedAfterAWrite(t *testing.T) {
	t.Parallel()
	mem, serve := concurrentFixture(t)
	ctx := context.Background()
	if err := mem.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "mine", SourceType: "git", Repo: "https://git.acme.com/alice/mine.git",
		Order: 30, UserDefined: true, Owner: "alice", Users: []string{"alice"}}); err != nil {
		t.Fatal(err)
	}
	give := func() {
		cur, err := mem.GetLayerConfig(ctx, "t", "mine")
		if err != nil {
			t.Error(err)
			return
		}
		cur.Owner = "bob"
		if err := mem.PutLayerConfigKeepingVisibility(ctx, cur); err != nil {
			t.Error(err)
		}
	}
	st := &interleavedStore{Store: mem, on: "get", hooks: []func(){give}}
	ts := serve(st)
	code, body := doAs(t, http.MethodPost, ts.URL+"/v1/layers", "alice", map[string]any{
		"id": "mine", "source_type": "git", "repo": "https://git.acme.com/alice/mine.git", "ref": "dev",
	})
	got := fmt.Sprintf("status=%d code=%s %s", code, writeCode(body), layerLine(t, mem, "mine"))
	if want := "status=403 code=auth.forbidden mine: ref= path= trust_mode= ord=30 owner=bob user_defined=true secret=false"; got != want {
		t.Errorf("register across a write:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §7.3.1 (Concurrent writes of a layer) — a register that read no
// stored layer under its ID applies only while the store holds none. When an
// administrator registers the ID in between, alice's registration is
// evaluated as a register of the administrator's layer and refused with
// auth.forbidden, and the admin-defined layer is not replaced.
func TestLayerRegister_AbsentIDRace(t *testing.T) {
	t.Parallel()
	mem, serve := concurrentFixture(t)
	ctx := context.Background()
	admin := func() {
		if err := mem.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "shared", SourceType: "local", LocalPath: "/admin", Order: 40, Organization: true}); err != nil {
			t.Error(err)
		}
	}
	st := &interleavedStore{Store: mem, on: "deleted", hooks: []func(){admin}}
	ts := serve(st)
	code, body := doAs(t, http.MethodPost, ts.URL+"/v1/layers", "alice", map[string]any{
		"id": "shared", "source_type": "git", "repo": "https://git.acme.com/alice/shared.git",
	})
	got := fmt.Sprintf("status=%d code=%s %s", code, writeCode(body), layerLine(t, mem, "shared"))
	if want := "status=403 code=auth.forbidden shared: ref= path=/admin trust_mode= ord=40 owner= user_defined=false secret=false"; got != want {
		t.Errorf("register of an ID registered in between:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §7.3.1 (Concurrent writes of a layer) — a register whose write meets
// a changed layer on every attempt stores nothing after five attempts and
// answers 503 registry.unavailable.
func TestLayerRegister_ContendedAnswers503(t *testing.T) {
	t.Parallel()
	mem, serve := concurrentFixture(t)
	n := 0
	bump := func() { n++; otherWrite(t, mem, "other", fmt.Sprintf("/p%d", n))() }
	st := &interleavedStore{Store: mem, on: "get", hooks: []func(){bump}, repeat: true}
	ts := serve(st)
	code, body := doAs(t, http.MethodPost, ts.URL+"/v1/layers", "admin", map[string]any{
		"id": "other", "source_type": "local", "local_path": "/registered",
	})
	got := fmt.Sprintf("status=%d code=%s reads=%d message=%v %s", code, writeCode(body), st.readCount(),
		strings.Contains(string(body), "retry"), layerLine(t, mem, "other"))
	if want := "status=503 code=registry.unavailable reads=5 message=true other: ref= path=/p5 trust_mode= ord=20 owner= user_defined=false secret=false"; got != want {
		t.Errorf("contended register:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §7.3.1 (Patch semantics on the update body) — an update whose body
// cannot be read, and one that names a force-push policy other than tolerant
// or strict, are refused with 400 registry.invalid_argument before any
// attempt writes, and the layer stays as stored.
func TestLayerUpdate_RefusedBeforeAnyAttempt(t *testing.T) {
	t.Parallel()
	mem, serve := concurrentFixture(t)
	ts := serve(&interleavedStore{Store: mem})
	code, body := doAs(t, http.MethodPut, ts.URL+"/v1/layers/update?id=team", "admin", map[string]any{"force_push_policy": "loose"})
	got := []string{fmt.Sprintf("policy status=%d code=%s", code, writeCode(body))}

	conn, err := net.Dial("tcp", strings.TrimPrefix(ts.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := fmt.Fprintf(conn, "PUT /v1/layers/update?id=team HTTP/1.1\r\nHost: x\r\nX-Who: admin\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{\"ref\":"); err != nil {
		t.Fatal(err)
	}
	_ = conn.(*net.TCPConn).CloseWrite()
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	got = append(got, fmt.Sprintf("truncated status=%d %s", resp.StatusCode, layerLine(t, mem, "team")))
	want := "policy status=400 code=registry.invalid_argument\n" +
		"truncated status=400 team: ref=main path= trust_mode=none ord=10 owner= user_defined=false secret=false"
	if s := strings.Join(got, "\n"); s != want {
		t.Errorf("refused updates:\n%s\nwant:\n%s", s, want)
	}
}

// Spec: §7.3.1 (Patch semantics on the update body, Concurrent writes of a
// layer) — an update that carries expected_trust_requirements is refused
// with trust_requirements_changed when another writer stores requirements
// between its read and its write, also when that write lands on its fifth
// attempt after four other conflicting writes: it reads the layer once more,
// and the refusal answers in place of 503. Nothing is stored.
func TestLayerUpdate_ExpectedRequirementsOnTheLastAttempt(t *testing.T) {
	t.Parallel()
	mem, serve := concurrentFixture(t)
	ctx := context.Background()
	n := 0
	bump := func() { n++; otherWrite(t, mem, "team", fmt.Sprintf("r%d", n))() }
	require := func() {
		cur, err := mem.GetLayerConfig(ctx, "t", "team")
		if err != nil {
			t.Error(err)
			return
		}
		cur.TrustRequirements = []store.TrustRequirement{{Signers: []store.TrustSigner{{Issuer: "i", Identity: "alice@acme.com", AnySource: true, AnyRef: true}}}}
		if err := mem.PutLayerConfigKeepingVisibility(ctx, cur); err != nil {
			t.Error(err)
		}
	}
	st := &interleavedStore{Store: mem, on: "get", hooks: []func(){bump, bump, bump, bump, require}}
	ts := serve(st)
	code, body := doAs(t, http.MethodPut, ts.URL+"/v1/layers/update?id=team", "admin", map[string]any{
		"force_push_policy": "strict", "expected_trust_requirements": nil,
	})
	var env struct {
		Code    string `json:"code"`
		Details struct {
			Constraint string `json:"constraint"`
		} `json:"details"`
	}
	_ = json.Unmarshal(body, &env)
	cfg, err := mem.GetLayerConfig(ctx, "t", "team")
	if err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprintf("status=%d code=%s constraint=%s reads=%d ref=%s force_push=%q", code, env.Code, env.Details.Constraint, st.readCount(), cfg.Ref, cfg.ForcePushPolicy)
	if want := `status=400 code=registry.invalid_argument constraint=trust_requirements_changed reads=6 ref=r4 force_push=""`; got != want {
		t.Errorf("update across four conflicts and a requirement change:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §7.3.1 (Concurrent writes of a layer), §4.7.11 (Mark reset) — an
// update that carries the mark reset is a guarded write: when another
// writer's update lands between its read and its write, neither the policy
// nor the reset is stored, and the update reads the layer again and applies
// itself, the reset included, to the fresh values. The other writer's ref
// stays, the update's member is stored, the mark is cleared, and the reset is
// recorded once.
func TestLayerUpdate_MarkResetReappliesAfterAnotherWrite(t *testing.T) {
	t.Parallel()
	mem, serve := concurrentFixture(t)
	seedRecord(t, mem, "team", "aaa")
	st := &interleavedStore{Store: mem, on: "get", hooks: []func(){otherWrite(t, mem, "team", "release")}}
	ts := serve(st)
	code, body := doAs(t, http.MethodPut, ts.URL+"/v1/layers/update?id=team", "admin",
		map[string]any{"reset_attestation_mark": true, "force_push_policy": "strict"})
	cfg, err := mem.GetLayerConfig(context.Background(), "t", "team")
	if err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprintf("status=%d ref=%s force_push_policy=%s mark=%v commit=%s", code, cfg.Ref, cfg.ForcePushPolicy, cfg.Mark, cfg.Commit)
	if want := "status=200 ref=release force_push_policy=strict mark=<nil> commit="; got != want {
		t.Errorf("reset across another write:\n%s\nwant:\n%s\nbody: %s", got, want, body)
	}
}
