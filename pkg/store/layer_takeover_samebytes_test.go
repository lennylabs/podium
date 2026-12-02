package store_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// takeoverRaceStores returns a memory store, a SQLite store, and, when
// PODIUM_POSTGRES_DSN is set, a Postgres store, each with a fresh tenant that
// holds an admin-defined layer org and a user-defined layer u.
func takeoverRaceStores(t *testing.T) map[string]struct {
	st     store.Store
	tenant string
} {
	t.Helper()
	ctx := context.Background()
	out := map[string]struct {
		st     store.Store
		tenant string
	}{}
	sq, err := store.OpenSQLite(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = sq.Close() })
	stores := map[string]store.Store{"memory": store.NewMemory(), "sqlite": sq}
	if dsn := os.Getenv("PODIUM_POSTGRES_DSN"); dsn != "" {
		pg, err := store.OpenPostgres(dsn)
		if err != nil {
			t.Fatalf("OpenPostgres: %v", err)
		}
		t.Cleanup(func() { _ = pg.Close() })
		stores["postgres"] = pg
	}
	for name, st := range stores {
		tenant := fmt.Sprintf("tr%d", time.Now().UnixNano())
		if err := st.CreateTenant(ctx, store.Tenant{ID: tenant}); err != nil {
			t.Fatalf("CreateTenant: %v", err)
		}
		for _, cfg := range []store.LayerConfig{
			{TenantID: tenant, ID: "org", SourceType: "local", Organization: true, Order: 1},
			{TenantID: tenant, ID: "u", SourceType: "git", UserDefined: true, Owner: "bob", Users: []string{"bob"}, Order: 2},
		} {
			if err := st.PutLayerConfig(ctx, cfg); err != nil {
				t.Fatalf("PutLayerConfig: %v", err)
			}
		}
		out[name] = struct {
			st     store.Store
			tenant string
		}{st, tenant}
	}
	return out
}

// Spec: §4.6 (Collisions), §7.3.1 (Ingest cases) — a put whose key a live row
// of another layer holds is refused, whatever the two content hashes are, so
// the same bytes stored by another layer are not this layer's version. The
// same layer's own row with the same bytes stays an idempotent put.
func TestPutManifest_LiveRowOfAnotherLayerRefusesSameBytes(t *testing.T) {
	ctx := context.Background()
	for name, s := range takeoverRaceStores(t) {
		t.Run(name, func(t *testing.T) {
			user := store.ManifestRecord{TenantID: s.tenant, ArtifactID: "x", Version: "1.0.0", ContentHash: "sha256:same", Type: "agent", Layer: "u"}
			if err := s.st.PutManifest(ctx, user); err != nil {
				t.Fatalf("PutManifest(u): %v", err)
			}
			org := user
			org.Layer = "org"
			if err := s.st.PutManifest(ctx, org); !errors.Is(err, store.ErrImmutableViolation) {
				t.Errorf("put of another layer's same bytes: err = %v, want ErrImmutableViolation", err)
			}
			if err := s.st.PutManifest(ctx, user); err != nil {
				t.Errorf("the same layer's same bytes again: err = %v, want nil", err)
			}
		})
	}
}

// Spec: §4.6 (Collisions) — a user-defined layer's put of the admin version's
// exact bytes that commits while the takeover runs is taken as well, so the
// admin layer holds the version afterwards.
func TestTakeArtifact_RacingSameBytesUserPut(t *testing.T) {
	ctx := context.Background()
	for name, s := range takeoverRaceStores(t) {
		t.Run(name, func(t *testing.T) {
			userKept, errs := 0, 0
			var sample error
			for i := range 400 {
				id := fmt.Sprintf("ops/x%d", i)
				user := store.ManifestRecord{TenantID: s.tenant, ArtifactID: id, Version: "1.0.0", ContentHash: "sha256:same", Type: "agent", Layer: "u"}
				org := user
				org.Layer = "org"
				var wg sync.WaitGroup
				var terr error
				wg.Add(2)
				go func() { defer wg.Done(); _ = s.st.PutManifest(ctx, user) }()
				go func() { defer wg.Done(); _, terr = s.st.TakeArtifact(ctx, s.tenant, id, &org, nil, store.LayerClaim{}) }()
				wg.Wait()
				if terr != nil {
					errs++
					sample = terr
				}
				if m, err := s.st.GetManifest(ctx, s.tenant, "u", id, "1.0.0"); err == nil && m.Layer == "u" {
					userKept++
				}
			}
			if userKept != 0 || errs != 0 {
				t.Errorf("400 races: user row kept the version %d times, takeover errors %d (last %v); want 0 and 0", userKept, errs, sample)
			}
		})
	}
}

// Spec: §4.7.11 (Link ownership), §4.6 (Collisions) — a user-defined layer's
// link write that runs while the takeover replaces its version leaves no link
// on the admin-defined layer's version.
func TestTakeArtifact_RacingUserLinkWrite(t *testing.T) {
	ctx := context.Background()
	for name, s := range takeoverRaceStores(t) {
		t.Run(name, func(t *testing.T) {
			leaks, errs := 0, 0
			var sample error
			for i := range 300 {
				id := fmt.Sprintf("ops/l%d", i)
				if err := s.st.PutManifest(ctx, store.ManifestRecord{TenantID: s.tenant, ArtifactID: id, Version: "1.0.0",
					ContentHash: "sha256:user", Type: "agent", Layer: "u"}); err != nil {
					t.Fatalf("PutManifest: %v", err)
				}
				digest := fmt.Sprintf("sha256:%064x", i+1)
				now := time.Now().UTC()
				w := store.AttestationWrites{
					Bundles: []store.StoredAttestation{{TenantID: s.tenant, Digest: digest, Bundle: []byte("{}"), LayerID: "u", StoredAt: now}},
					Versions: []store.VersionAttestations{{ArtifactID: id, Version: "1.0.0", Links: []store.AttestationLink{{
						ArtifactID: id, Version: "1.0.0", PredicateType: "p", Instance: "i", SignerIssuer: "iss",
						SignerIdentity: "bob", Digest: digest, Verdict: "unverified", LinkedAt: now}}}},
				}
				org := store.ManifestRecord{TenantID: s.tenant, ArtifactID: id, Version: "1.0.0", ContentHash: "sha256:org", Type: "agent", Layer: "org"}
				var wg sync.WaitGroup
				var werr, terr error
				wg.Add(2)
				go func() { defer wg.Done(); _, werr = s.st.WriteAttestations(ctx, s.tenant, "u", "", w) }()
				go func() { defer wg.Done(); _, terr = s.st.TakeArtifact(ctx, s.tenant, id, &org, nil, store.LayerClaim{}) }()
				wg.Wait()
				if werr != nil || terr != nil {
					errs++
					sample = fmt.Errorf("write=%v take=%v", werr, terr)
					continue
				}
				m, err := s.st.GetManifest(ctx, s.tenant, "org", id, "1.0.0")
				links, lerr := s.st.ListAttestationLinks(ctx, s.tenant, store.LinkFilter{ArtifactID: id})
				if err == nil && m.Layer == "org" && lerr == nil && len(links) > 0 {
					leaks++
				}
			}
			if leaks != 0 || errs != 0 {
				t.Errorf("300 races: the admin version carries the user layer's link %d times, errors %d (last %v); want 0 and 0", leaks, errs, sample)
			}
		})
	}
}

// Spec: §4.6 (Collisions), §4.7.11 (Link ownership) — a user-defined layer's
// link write that covers two versions of an ID, in either order, runs against
// the takeover of that ID without a deadlock: the two serialize on the ID.
func TestTakeArtifact_MultiVersionLinkWriteNoDeadlock(t *testing.T) {
	ctx := context.Background()
	for name, s := range takeoverRaceStores(t) {
		t.Run(name, func(t *testing.T) {
			failures := 0
			var sample error
			for i := range 300 {
				order := []string{"1.0.0", "0.9.0"}
				if i%2 == 1 {
					order = []string{"0.9.0", "1.0.0"}
				}
				id := fmt.Sprintf("ops/d%d", i)
				for _, v := range []string{"0.9.0", "1.0.0"} {
					if err := s.st.PutManifest(ctx, store.ManifestRecord{TenantID: s.tenant, ArtifactID: id, Version: v,
						ContentHash: "sha256:u" + v, Type: "agent", Layer: "u"}); err != nil {
						t.Fatalf("PutManifest: %v", err)
					}
				}
				now := time.Now().UTC()
				var vs []store.VersionAttestations
				for _, v := range order {
					vs = append(vs, store.VersionAttestations{ArtifactID: id, Version: v, ReplaceLinks: true, Links: []store.AttestationLink{},
						Outcome: &store.VersionOutcome{Outcome: store.OutcomeVerified, EvaluatedAt: &now}})
				}
				org := store.ManifestRecord{TenantID: s.tenant, ArtifactID: id, Version: "2.0.0", ContentHash: "sha256:org", Type: "agent", Layer: "org"}
				var wg sync.WaitGroup
				var werr, terr error
				wg.Add(2)
				go func() {
					defer wg.Done()
					_, werr = s.st.WriteAttestations(ctx, s.tenant, "u", "", store.AttestationWrites{Versions: vs})
				}()
				go func() { defer wg.Done(); _, terr = s.st.TakeArtifact(ctx, s.tenant, id, &org, nil, store.LayerClaim{}) }()
				wg.Wait()
				for _, e := range []error{werr, terr} {
					if e != nil {
						failures++
						sample = e
					}
				}
			}
			if failures != 0 {
				t.Errorf("300 races: %d failed writes (last %v), want none", failures, sample)
			}
		})
	}
}
