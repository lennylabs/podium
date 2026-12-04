package core_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/store/storetest"
)

// laterListFails fails every ListManifests call while on is set. The bundle
// read lists the tenant's rows once, for the caller's visible versions and
// the served versions the subject check compares.
type laterListFails struct {
	store.Store
	calls int
	on    bool
}

func (s *laterListFails) ListManifests(ctx context.Context, tenant string) ([]store.ManifestRecord, error) {
	s.calls++
	if s.on {
		return nil, errors.New("connection refused")
	}
	return s.Store.ListManifests(ctx, tenant)
}

// Spec: §7.3.5 (Serving bundles) — the bundle read withholds a bundle whose
// statement names a served version of a hidden layer by ID and package digest,
// serves one whose subjects name only visible versions or none at all, serves
// one whose subject under a hidden ID carries an empty sha256 digest although
// the hidden row holds no package digest, because an empty digest names no
// version, fails
// closed on a stored bundle that does not parse, and reports a failed listing
// of the served versions as ErrUnavailable.
func TestLoadAttestation_SubjectsNamingHiddenVersions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mem := store.NewMemory()
	if err := mem.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	dx, dy := strings.Repeat("1", 64), strings.Repeat("2", 64)
	for _, m := range []store.ManifestRecord{
		{TenantID: "t", ArtifactID: "pub/x", Version: "1.0.0", Type: "agent", Layer: "pub", PackageDigest: "sha256:" + dx},
		{TenantID: "t", ArtifactID: "hid/y", Version: "1.0.0", Type: "agent", Layer: "hid", PackageDigest: "sha256:" + dy},
		{TenantID: "t", ArtifactID: "hid/w", Version: "1.0.0", Type: "agent", Layer: "hid"},
	} {
		if err := mem.PutManifest(ctx, storetest.Seal(t, m, nil, nil)); err != nil {
			t.Fatal(err)
		}
	}
	h := sh.New(t)
	bundle := func(subjects ...sh.Subject) []byte {
		return h.DSSEBundle(sh.Statement(t, "https://slsa.dev/provenance/v1", subjects...))
	}
	naming := bundle(sh.Subject{Name: "pub/x@1.0.0", SHA256: dx}, sh.Subject{Name: "hid/y@1.0.0", SHA256: dy})
	visibleOnly := bundle(sh.Subject{Name: "pub/x@1.0.0", SHA256: dx}, sh.Subject{Name: "gone/z", SHA256: dy})
	layerOnly := bundle(sh.Subject{Name: ".podium/layer", SHA256: dx})
	emptyDigest := bundle(sh.Subject{Name: "pub/x@1.0.0", SHA256: dx}, sh.Subject{Name: "hid/w@1.0.0", SHA256: ""})
	garbage := []byte("not a bundle")
	at := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	var w store.AttestationWrites
	var links []store.AttestationLink
	for i, raw := range [][]byte{naming, visibleOnly, layerOnly, emptyDigest, garbage} {
		d := attest.AttestationDigest(raw)
		w.Bundles = append(w.Bundles, store.StoredAttestation{Digest: d, Bundle: raw, StoredAt: at})
		links = append(links, store.AttestationLink{PredicateType: "p", Instance: "github", SignerIssuer: "iss",
			SignerIdentity: string(rune('a' + i)), Digest: d, Verdict: store.VerdictUnverified, LinkedAt: at})
	}
	w.Versions = []store.VersionAttestations{{Layer: "pub", ArtifactID: "pub/x", Version: "1.0.0", Links: links}}
	if _, err := mem.WriteAttestations(ctx, "t", "", "", w); err != nil {
		t.Fatal(err)
	}
	st := &laterListFails{Store: mem}
	reg := core.New(st, "t", []layer.Layer{
		{ID: "pub", Precedence: 1, Visibility: layer.Visibility{Public: true}},
		{ID: "hid", Precedence: 2, Visibility: layer.Visibility{Groups: []string{"m-and-a"}}},
	})
	bob := layer.Identity{Sub: "bob", IsAuthenticated: true}
	alice := layer.Identity{Sub: "alice", IsAuthenticated: true, Groups: []string{"m-and-a"}}
	load := func(id layer.Identity, raw []byte) error {
		_, err := reg.LoadAttestation(ctx, id, attest.AttestationDigest(raw))
		return err
	}
	for name, c := range map[string]struct {
		id   layer.Identity
		raw  []byte
		want error
	}{
		"bob, naming a hidden version":   {bob, naming, core.ErrNotFound},
		"alice, naming a hidden version": {alice, naming, nil},
		"bob, visible and stale":         {bob, visibleOnly, nil},
		"bob, layer subject only":        {bob, layerOnly, nil},
		"bob, empty digest, undigested":  {bob, emptyDigest, nil},
		"bob, unparseable":               {bob, garbage, core.ErrNotFound},
	} {
		st.calls = 0
		if err := load(c.id, c.raw); !errors.Is(err, c.want) && (c.want != nil || err != nil) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	st.on, st.calls = true, 0
	if err := load(bob, visibleOnly); !errors.Is(err, core.ErrUnavailable) {
		t.Errorf("a failed listing of the served versions: %v, want ErrUnavailable", err)
	}
}
