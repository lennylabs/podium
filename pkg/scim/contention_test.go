package scim_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/scim"
	"github.com/lennylabs/podium/pkg/store"
)

// replicaStores opens the metadata stores a two-replica test runs on: two
// handles on one database, as two registry processes hold. Postgres runs
// when PODIUM_POSTGRES_DSN names a database the test may reset.
func replicaStores(t *testing.T) map[string][2]store.SCIMDirectoryStore {
	t.Helper()
	out := map[string][2]store.SCIMDirectoryStore{}
	mem := store.NewMemory()
	out["memory"] = [2]store.SCIMDirectoryStore{mem, mem}
	path := filepath.Join(t.TempDir(), "podium.db")
	var lite [2]store.SCIMDirectoryStore
	for i := range lite {
		db, err := store.OpenSQLite(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		lite[i] = db
	}
	out["sqlite"] = lite
	if dsn := os.Getenv("PODIUM_POSTGRES_DSN"); dsn != "" {
		var pg [2]store.SCIMDirectoryStore
		for i := range pg {
			db, err := store.OpenPostgres(dsn)
			if err != nil {
				t.Fatalf("OpenPostgres: %v", err)
			}
			t.Cleanup(func() { _ = db.Close() })
			pg[i] = db
		}
		out["postgres"] = pg
	}
	return out
}

// Spec: §6.3.1 — concurrent patches of one group do not fail under normal
// contention: a replica serializes the writes it receives for one resource,
// and on Postgres the write locks the row before it reads it. The case is the
// reviewer's: 32 concurrent member adds to one group, through one replica and
// through two. Before the fix the optimistic loop answered 503 to about half
// of them on Postgres.
func TestDirectory_ConcurrentPatchesOfOneGroupSucceed(t *testing.T) {
	for name, dbs := range replicaStores(t) {
		for _, replicas := range []int{1, 2} {
			t.Run(fmt.Sprintf("%s/%d-replicas", name, replicas), func(t *testing.T) {
				tenant := fmt.Sprintf("contention-%s-%d", name, replicas)
				servers := make([]*httptest.Server, replicas)
				for i := range servers {
					servers[i] = httptest.NewServer(&scim.Handler{Store: scim.NewDirectory(dbs[i]), Tokens: map[string]string{"tok": tenant}})
					t.Cleanup(servers[i].Close)
				}
				dir := scim.NewDirectory(dbs[0])
				g, err := dir.CreateGroup(context.Background(), tenant, scim.Group{DisplayName: fmt.Sprintf("eng-%d", time.Now().UnixNano())})
				if err != nil {
					t.Fatal(err)
				}
				const writers = 32
				codes := make(chan int, writers)
				var wg sync.WaitGroup
				for w := range writers {
					wg.Go(func() {
						url := servers[w%replicas].URL + "/scim/v2/Groups/" + g.ID
						code, _ := rawDo(t, http.MethodPatch, url, []byte(patchOp(fmt.Sprintf(`{"op":"add","path":"members","value":[{"value":"u-%d"}]}`, w))))
						codes <- code
					})
				}
				wg.Wait()
				close(codes)
				failed := 0
				for c := range codes {
					if c != http.StatusOK {
						failed++
					}
				}
				got, err := dir.GetGroup(context.Background(), tenant, g.ID)
				if err != nil {
					t.Fatal(err)
				}
				if failed != 0 || len(got.MemberIDs) != writers {
					t.Fatalf("%d of %d concurrent PATCHes failed; group holds %d members", failed, writers, len(got.MemberIDs))
				}
			})
		}
	}
}

// Spec: §6.3.1 — a 503 after the attempts are spent carries Retry-After.
func TestHandler_BusyAnswerCarriesRetryAfter(t *testing.T) {
	t.Parallel()
	mem := store.NewMemory()
	_, ids := patchFixture(t, scim.NewDirectory(mem))
	sw := &staleWrites{SCIMDirectoryStore: mem}
	sw.n.Store(100)
	ts := httptest.NewServer(&scim.Handler{Store: scim.NewDirectory(sw), Tokens: map[string]string{"tok": testTenant}})
	t.Cleanup(ts.Close)
	req, _ := http.NewRequest(http.MethodPatch, ts.URL+"/scim/v2/Groups/"+ids["finance"], strings.NewReader(patchOp(`{"op":"remove","path":"members"}`)))
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("always-stale PATCH = %d, Retry-After %q; want 503 with Retry-After", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
}

// interleavingStore deactivates a user on its first read of that user,
// after taking the read, as a write on another replica lands between a
// PUT's read and its write.
type interleavingStore struct {
	store.SCIMDirectoryStore
	once sync.Once
}

func (s *interleavingStore) GetSCIMUser(ctx context.Context, tenant, id string) (store.SCIMUser, error) {
	u, err := s.SCIMDirectoryStore.GetSCIMUser(ctx, tenant, id)
	s.once.Do(func() {
		cur, _ := s.SCIMDirectoryStore.GetSCIMUser(ctx, tenant, id)
		cur.Active = false
		_, _ = s.UpdateSCIMUser(ctx, cur)
	})
	return u, err
}

// Spec: §6.3.1 — a PUT that omits active keeps the value stored when it
// writes, even when another replica deactivates the user between the PUT's
// read and its write: the write applies only to the version it read, so the
// PUT reads the deactivated user again and keeps active false.
func TestDirectory_PutKeepsActiveAcrossAConcurrentDeactivation(t *testing.T) {
	t.Parallel()
	mem := store.NewMemory()
	dir := scim.NewDirectory(mem)
	_, ids := patchFixture(t, dir)
	ts := httptest.NewServer(&scim.Handler{Store: scim.NewDirectory(&interleavingStore{SCIMDirectoryStore: mem}), Tokens: map[string]string{"tok": testTenant}})
	t.Cleanup(ts.Close)
	code, body := scimDo(t, http.MethodPut, ts.URL+"/scim/v2/Users/"+ids["alice"], map[string]any{"userName": "alice@acme.com", "externalId": "x-2"})
	if code != http.StatusOK || body["active"] != false || body["externalId"] != "x-2" {
		t.Fatalf("PUT across a concurrent deactivation = %d %v, want 200 with active false and the new externalId", code, body)
	}
}

// Spec: §6.3.1 — PUT runs through PatchUser, which reads the user and writes
// it at the version it read in one step, so a PUT that omits active never
// restores a value a concurrent deactivation replaced. One deactivating PATCH
// races 16 PUTs that omit active, across two replicas: nothing sets active
// true, so the user ends inactive on every backend.
func TestDirectory_ConcurrentPutsKeepADeactivation(t *testing.T) {
	for name, dbs := range replicaStores(t) {
		t.Run(name, func(t *testing.T) {
			tenant := fmt.Sprintf("put-race-%s-%d", name, time.Now().UnixNano())
			servers := [2]*httptest.Server{}
			for i := range servers {
				servers[i] = httptest.NewServer(&scim.Handler{Store: scim.NewDirectory(dbs[i]), Tokens: map[string]string{"tok": tenant}})
				t.Cleanup(servers[i].Close)
			}
			dir := scim.NewDirectory(dbs[0])
			u, err := dir.CreateUser(context.Background(), tenant, scim.User{UserName: "alice@acme.com", Active: true})
			if err != nil {
				t.Fatal(err)
			}
			const puts = 16
			codes := make(chan int, puts+1)
			var wg sync.WaitGroup
			for w := range puts {
				wg.Go(func() {
					body := fmt.Sprintf(`{"userName":"alice@acme.com","externalId":"x-%d"}`, w)
					code, _ := rawDo(t, http.MethodPut, servers[w%2].URL+"/scim/v2/Users/"+u.ID, []byte(body))
					codes <- code
				})
			}
			wg.Go(func() {
				code, _ := rawDo(t, http.MethodPatch, servers[1].URL+"/scim/v2/Users/"+u.ID, []byte(patchOp(`{"op":"replace","path":"active","value":false}`)))
				codes <- code
			})
			wg.Wait()
			close(codes)
			for c := range codes {
				if c != http.StatusOK {
					t.Fatalf("a concurrent write returned %d", c)
				}
			}
			got, err := dir.GetUser(context.Background(), tenant, u.ID)
			if err != nil || got.Active {
				t.Fatalf("after the race the user is %+v, %v; want inactive", got, err)
			}
		})
	}
}
