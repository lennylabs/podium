package ingest_test

import (
	"context"
	"errors"
	"testing"
	"testing/fstest"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §7.3.1 (A version another layer holds), §4.6 (Collisions, Rejection)
// — bob's ingest of a version that hidden fin holds is refused with the same
// collision whether fin serves the version or removed it, before the quota
// check and with no signing, even with a signer that would fail.
func TestHolder_RefusedBeforeQuotaAndSigning(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ removed, signerFails, quota bool }{
		{false, false, false}, {true, false, false}, {true, true, false},
		{false, false, true}, {true, false, true}, {true, true, true},
	} {
		removed, signerFails := c.removed, c.signerFails
		{
			st := tkStore(t)
			tkIngest(t, st, "fin", map[string]string{"ops/x": tkArtifact("1.0.0", "fin", ""), "ops/keep": tkArtifact("1.0.0", "keep", "")}, nil)
			if removed {
				tkIngest(t, st, "fin", map[string]string{"ops/keep": tkArtifact("1.0.0", "keep", "")}, nil)
			}
			calls := 0
			res := tkIngest(t, st, "bob-notes", map[string]string{"ops/x": tkArtifact("1.0.0", "bob", "")}, func(req *ingest.Request) {
				if c.quota {
					req.ArtifactCountQuota, req.CurrentArtifactCount = 2, 2
				}
				req.Signer = func(context.Context, string) (string, error) {
					calls++
					if signerFails {
						return "", errors.New("signer unavailable")
					}
					return "sig", nil
				}
			})
			want := layer.Collision{ArtifactID: "ops/x"}.Reason()
			if len(res.Rejected) != 1 || res.Rejected[0].Code != "ingest.collision" || res.Rejected[0].Reason != want || calls != 0 {
				t.Errorf("%+v: rejected=%+v signer calls=%d, want only the collision and no signing", c, res.Rejected, calls)
			}
		}
	}
}

// Spec: §7.3.1 (Ingest cases) — a version-less skill whose bytes equal a
// skill another layer removed is no duplicate: it is stored under a fresh
// registry-assigned version, as other bytes are, so the answer confirms
// nothing about the hidden layer's content.
func TestHolder_AutoVersionIgnoresOtherLayersBytes(t *testing.T) {
	t.Parallel()
	skill := func(body string) fstest.MapFS {
		return fstest.MapFS{"ops/plan/SKILL.md": &fstest.MapFile{Data: []byte("---\nname: plan\ndescription: The quarterly plan for the team.\n---\n\n" + body + "\n")}}
	}
	for _, body := range []string{"secret plan A", "secret plan B"} {
		st := tkStore(t)
		ctx := context.Background()
		run := func(layerID string, files fstest.MapFS) *ingest.Result {
			res, err := ingest.Ingest(ctx, st, ingest.Request{TenantID: "tenant-1", LayerID: layerID, Files: files})
			if err != nil {
				t.Fatalf("Ingest %s: %v", layerID, err)
			}
			return res
		}
		run("fin", skill("secret plan A"))
		run("fin", fstest.MapFS{"ops/other/ARTIFACT.md": &fstest.MapFile{Data: []byte(tkArtifact("1.0.0", "other", ""))}})
		res := run("bob-notes", skill(body))
		if res.Accepted != 1 || len(res.Rejected) != 0 {
			t.Errorf("bob ingests %q: accepted=%d rejected=%+v, want it stored", body, res.Accepted, res.Rejected)
		}
	}
}

// lateLayerStore registers carol's user-defined layer and stores her row of
// ops/x@1.0.0 right after the admin cycle read the tenant's layer classes, as
// a registration and a cycle of a new personal layer can land while the
// admin cycle runs.
type lateLayerStore struct {
	store.Store
	done bool
}

func (s *lateLayerStore) ListDeletedLayerConfigs(ctx context.Context, tenantID string) ([]store.LayerConfig, error) {
	out, err := s.Store.ListDeletedLayerConfigs(ctx, tenantID)
	if err != nil || s.done {
		return out, err
	}
	s.done = true
	if err := s.PutLayerConfig(ctx, store.LayerConfig{TenantID: tenantID, ID: "carol-notes", SourceType: "git",
		UserDefined: true, Owner: "carol", Users: []string{"carol"}}); err != nil {
		return nil, err
	}
	return out, s.PutManifest(ctx, store.ManifestRecord{TenantID: tenantID, ArtifactID: "ops/x", Version: "1.0.0",
		Layer: "carol-notes", ContentHash: "sha256:carol", Type: "agent"})
}

// Spec: §7.3.1 (A version another layer holds), §4.6 (Collisions) — an
// admin-defined layer's cycle never answers a user-defined layer's row with
// ingest.collision, even for a layer registered after the cycle read the
// layer classes, and in a tenant that had no user-defined layer when the
// cycle began. The takeover deletes the row and stores the admin version.
func TestHolder_AdminCycleTakesALateUserRow(t *testing.T) {
	t.Parallel()
	for _, withBob := range []bool{true, false} {
		base := newStore(t)
		cfgs := []store.LayerConfig{{TenantID: "tenant-1", ID: "org", SourceType: "local", Organization: true}}
		if withBob {
			cfgs = append(cfgs, store.LayerConfig{TenantID: "tenant-1", ID: "bob-notes", SourceType: "git", UserDefined: true, Owner: "bob", Users: []string{"bob"}})
		}
		for _, cfg := range cfgs {
			if err := base.PutLayerConfig(context.Background(), cfg); err != nil {
				t.Fatalf("PutLayerConfig: %v", err)
			}
		}
		st := &lateLayerStore{Store: base}
		res := tkIngest(t, st, "org", map[string]string{"ops/x": tkArtifact("1.0.0", "org", "")}, nil)
		if res.Accepted != 1 || len(res.Rejected) != 0 || len(res.Conflicts) != 0 {
			t.Errorf("withBob=%v: org cycle = %+v, want ops/x accepted", withBob, res)
		}
		if got := tkRows(t, base, "ops/x"); got != "1.0.0 org" {
			t.Errorf("withBob=%v: rows of ops/x = %q, want only org's", withBob, got)
		}
	}
}
