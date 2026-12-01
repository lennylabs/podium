package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lib/pq"
)

// TestPostgres_TakeoverAndRegistrationLockOrder runs §4.6 takeovers under an
// admin-defined layer's claim beside registrations, unregisters, and restores
// of the user-defined layer whose rows they take, and the unserved-row pass,
// on one tenant. Each takes the per-tenant lock first, then the claimed layer
// row, then the per-artifact lock, then the version rows, so Postgres reports
// no deadlock however the transactions interleave.
//
// Spec: §8.4, §4.6 (Collisions)
func TestPostgres_TakeoverAndRegistrationLockOrder(t *testing.T) {
	ctx := context.Background()
	p, _ := pgForUnserved(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.CreateTenant(ctx, Tenant{ID: "t", Name: "t"}))
	must(p.PutLayerConfig(ctx, LayerConfig{TenantID: "t", ID: "org", SourceType: "local", LocalPath: "/org", Organization: true}))
	bob := LayerConfig{TenantID: "t", ID: "bob", SourceType: "git", UserDefined: true, Owner: "bob", Users: []string{"bob"}}
	must(p.PutLayerConfig(ctx, bob))
	_, _, err := p.ClaimLayerIngest(ctx, "t", "org", "c1")
	must(err)
	const ids, rounds = 6, 15
	for i := range ids {
		for v := range 3 {
			must(p.PutManifest(ctx, ManifestRecord{TenantID: "t", ArtifactID: fmt.Sprintf("a/%d", i), Version: fmt.Sprintf("0.%d.0", v),
				Layer: "bob", ContentHash: fmt.Sprintf("sha256:bob%d%d", i, v), Type: "skill"}))
		}
	}
	var deadlocks []string
	var mu sync.Mutex
	note := func(what string, err error) {
		var pqErr *pq.Error
		if errors.As(err, &pqErr) && pqErr.Code == "40P01" {
			mu.Lock()
			deadlocks = append(deadlocks, what+": "+err.Error())
			mu.Unlock()
		}
	}
	var wg sync.WaitGroup
	for i := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for r := range rounds {
				put := ManifestRecord{TenantID: "t", ArtifactID: fmt.Sprintf("a/%d", i), Version: fmt.Sprintf("1.%d.0", r),
					Layer: "org", ContentHash: fmt.Sprintf("sha256:org%d%d", i, r), Type: "skill"}
				_, err := p.TakeArtifact(ctx, "t", put.ArtifactID, &put, nil, LayerClaim{Layer: "org", Claim: "c1"})
				note("takeover", err)
			}
		}()
	}
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range rounds {
			note("unregister", p.DeleteLayerConfig(ctx, "t", "bob"))
			note("restore", p.RestoreLayerConfig(ctx, "t", "bob"))
			note("register", p.PutLayerConfig(ctx, bob))
		}
	}()
	go func() {
		defer wg.Done()
		for range rounds {
			_, err := p.TombstoneUnservedRows(ctx, UnservedManifestRows, time.Now())
			note("pass", err)
		}
	}()
	wg.Wait()
	if len(deadlocks) > 0 {
		t.Errorf("deadlocks between the takeover and the layer lifecycle:\n%s", strings.Join(deadlocks, "\n"))
	}
}
