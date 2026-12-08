package core_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/objectstore"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/store/storetest"
)

const admTenant = "t"

// admKey returns a registry-managed signer over a fresh Ed25519 keypair. Every
// key carries the same KeyID, so a wrong-key envelope fails on the signature
// itself rather than on the key identifier.
func admKey(t *testing.T) sign.RegistryManagedKey {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	return sign.RegistryManagedKey{PrivateKey: sign.PrivateKey(priv)}
}

// admFixture is one isolated store and object store with the registry's key
// and a second key the registry does not hold.
type admFixture struct {
	st      *store.Memory
	objects *objectstore.Memory
	key     sign.RegistryManagedKey
	other   sign.RegistryManagedKey
	events  admEvents
	// failGet and blockGet configure the object store registryWithFaults
	// builds: a Get that fails, or one that blocks until the test ends.
	failGet  error
	blockGet chan struct{}
}

func newAdmFixture(t *testing.T) *admFixture {
	t.Helper()
	st := store.NewMemory()
	if err := st.CreateTenant(context.Background(), store.Tenant{ID: admTenant}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	return &admFixture{st: st, objects: objectstore.NewMemory(), key: admKey(t), other: admKey(t)}
}

// registry builds a registry that admits under signer against the fixture's
// object store, recording every audit event. Its reads take the §13.12
// default deadline, because no arm that uses it expects a read to time out.
func (f *admFixture) registry(signer sign.Provider) *core.Registry {
	return core.New(f.st, admTenant, nil).
		WithAdmission(signer, f.objects, objectstore.DefaultReadTimeout).
		WithAudit(f.events.emit)
}

func (f *admFixture) put(t *testing.T, rec store.ManifestRecord) {
	t.Helper()
	if err := f.st.PutManifest(context.Background(), rec); err != nil {
		t.Fatalf("PutManifest %s@%s: %v", rec.ArtifactID, rec.Version, err)
	}
}

// object stores body in the fixture's object store and returns its
// "sha256:<hex>" content hash, the key ingest writes.
func (f *admFixture) object(t *testing.T, body []byte) string {
	t.Helper()
	h := admDigest(body)
	if err := f.objects.Put(context.Background(), strings.TrimPrefix(h, "sha256:"), body, "application/octet-stream"); err != nil {
		t.Fatalf("Put: %v", err)
	}
	return h
}

type admEvents struct {
	mu     sync.Mutex
	events []core.AuditEvent
}

func (e *admEvents) emit(_ context.Context, ev core.AuditEvent) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.events = append(e.events, ev)
}

func (e *admEvents) ofType(typ string) []core.AuditEvent {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []core.AuditEvent
	for _, ev := range e.events {
		if ev.Type == typ {
			out = append(out, ev)
		}
	}
	return out
}

func admDigest(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// admManifest is an ARTIFACT.md with the given extra frontmatter lines.
func admManifest(ver, extra string) []byte {
	return []byte("---\ntype: agent\nversion: " + ver + "\ndescription: admitted context\n" + extra + "---\n\nbody for " + ver + "\n")
}

// admRow is a sealed, signed row with one inline resource and one object-held
// resource above the inline cutoff.
func (f *admFixture) admRow(t *testing.T, id string) store.ManifestRecord {
	t.Helper()
	big := bytes.Repeat([]byte("z"), objectstore.InlineCutoff+16)
	return storetest.Seal(t, store.ManifestRecord{
		TenantID: admTenant, ArtifactID: id, Version: "1.0.0", Layer: "l",
		Type: "agent", Frontmatter: admManifest("1.0.0", "sensitivity: medium\n"),
		Resources: []store.ResourceRef{
			{Path: "a.txt", Inline: []byte("small inline bytes")},
			{Path: "big.bin", ContentHash: f.object(t, big)},
		},
	}, f.objects, f.key)
}

// admLoad loads id and returns the result and the error.
func admLoad(reg *core.Registry, id string) (*core.LoadArtifactResult, error) {
	return reg.LoadArtifact(context.Background(), layer.Identity{IsPublic: true}, id, core.LoadArtifactOptions{})
}

// wantRefused asserts err wraps sentinel and that its message names only the
// requested ID.
func wantRefused(t *testing.T, err, sentinel error, requestedID string) {
	t.Helper()
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want %v", err, sentinel)
	}
	if want := sentinel.Error() + ": " + requestedID; err.Error() != want {
		t.Errorf("message = %q, want %q", err.Error(), want)
	}
}

// failingObjects is an object store whose Get fails, or, with block set,
// blocks without honoring its context until the test ends.
type failingObjects struct {
	*objectstore.Memory
	block   chan struct{}
	getFail error
}

func (f *failingObjects) Get(ctx context.Context, key string) ([]byte, error) {
	if f.block != nil {
		<-f.block
	}
	if f.getFail != nil {
		return nil, f.getFail
	}
	return f.Memory.Get(ctx, key)
}

// Spec: §13.4 — admission recomputes the §4.7.6 digest from the stored bytes,
// binds each resource ref to its body, reads object-held bodies, and verifies
// the stored signature under the configured signer, refusing each failure
// with its sentinel and a message that names only the requested ID.
func TestAdmit_RefusesAndAdmitsStoredRows(t *testing.T) {
	t.Parallel()

	t.Run("ingested row is admitted with derived fields from its bytes", func(t *testing.T) {
		t.Parallel()
		f := newAdmFixture(t)
		big := strings.Repeat("y", objectstore.InlineCutoff+32)
		art := "---\ntype: agent\nversion: 1.0.0\ndescription: ingested\nsensitivity: high\ndeprecated: true\nreplaced_by: other/next\naudit_redact: [version]\n---\n\ningested body\n"
		if _, err := ingest.Ingest(context.Background(), f.st, ingest.Request{
			TenantID: admTenant, LayerID: "l",
			Files: fstest.MapFS{
				"ops/x/ARTIFACT.md":  &fstest.MapFile{Data: []byte(art)},
				"ops/x/data/big.bin": &fstest.MapFile{Data: []byte(big)},
				"ops/x/notes.txt":    &fstest.MapFile{Data: []byte("notes")},
			},
			ResourcePut: f.objects.Put,
			Signer:      f.key.SignStored,
		}); err != nil {
			t.Fatalf("Ingest: %v", err)
		}
		res, err := admLoad(f.registry(f.key), "ops/x")
		if err != nil {
			t.Fatalf("LoadArtifact: %v", err)
		}
		if res.Type != "agent" || res.Sensitivity != "high" || !res.Deprecated || res.ReplacedBy != "other/next" || res.ManifestBody != "ingested body\n" {
			t.Errorf("derived fields = %q %q %v %q %q", res.Type, res.Sensitivity, res.Deprecated, res.ReplacedBy, res.ManifestBody)
		}
		ev := f.events.ofType("artifact.loaded")
		if len(ev) != 1 || !reflect.DeepEqual(ev[0].RedactKeys, []string{"version"}) {
			t.Errorf("read event RedactKeys = %+v, want [version]", ev)
		}
	})

	refusals := []struct {
		name     string
		mutate   func(t *testing.T, f *admFixture, rec *store.ManifestRecord)
		sentinel error
	}{
		{
			name: "bytes altered with the hash unchanged",
			mutate: func(_ *testing.T, _ *admFixture, rec *store.ManifestRecord) {
				rec.Frontmatter = admManifest("1.0.0", "sensitivity: low\n")
			},
			sentinel: core.ErrContentHashMismatch,
		},
		{
			// The signature_unverified class the first-start pass leaves at
			// its stored pre-framing hash. The row fails both the hash and
			// the signature, so the hash-first order decides the code.
			name: "pre-framing digest with another key's envelope",
			mutate: func(t *testing.T, f *admFixture, rec *store.ManifestRecord) {
				rec.ContentHash = admDigest(append(append([]byte(nil), rec.Frontmatter...), rec.SkillRaw...))
				sig, err := f.other.Sign(context.Background(), rec.ContentHash)
				if err != nil {
					t.Fatalf("Sign: %v", err)
				}
				rec.Signature = sig
			},
			sentinel: core.ErrContentHashMismatch,
		},
		{
			name:     "empty stored hash",
			mutate:   func(_ *testing.T, _ *admFixture, rec *store.ManifestRecord) { rec.ContentHash = "" },
			sentinel: core.ErrContentHashMismatch,
		},
		{
			name: "object-held body altered in the object store",
			mutate: func(t *testing.T, f *admFixture, rec *store.ManifestRecord) {
				key := strings.TrimPrefix(rec.Resources[1].ContentHash, "sha256:")
				if err := f.objects.Delete(context.Background(), key); err != nil {
					t.Fatalf("Delete: %v", err)
				}
				if err := f.objects.Put(context.Background(), key, []byte("replaced"), ""); err != nil {
					t.Fatalf("Put: %v", err)
				}
			},
			sentinel: core.ErrContentHashMismatch,
		},
		{
			name: "object-held body absent",
			mutate: func(t *testing.T, f *admFixture, rec *store.ManifestRecord) {
				if err := f.objects.Delete(context.Background(), strings.TrimPrefix(rec.Resources[1].ContentHash, "sha256:")); err != nil {
					t.Fatalf("Delete: %v", err)
				}
			},
			sentinel: core.ErrContentHashMismatch,
		},
		{
			name: "inline ref content hash pointed at another stored object",
			mutate: func(t *testing.T, f *admFixture, rec *store.ManifestRecord) {
				rec.Resources[0].ContentHash = f.object(t, []byte("another object"))
			},
			sentinel: core.ErrContentHashMismatch,
		},
		{
			name:     "inline ref size edited",
			mutate:   func(_ *testing.T, _ *admFixture, rec *store.ManifestRecord) { rec.Resources[0].Size++ },
			sentinel: core.ErrContentHashMismatch,
		},
		{
			name:     "object-held ref size edited",
			mutate:   func(_ *testing.T, _ *admFixture, rec *store.ManifestRecord) { rec.Resources[1].Size-- },
			sentinel: core.ErrContentHashMismatch,
		},
		{
			name: "bytes altered and the hash recomputed with the envelope left in place",
			mutate: func(t *testing.T, f *admFixture, rec *store.ManifestRecord) {
				sig := rec.Signature
				rec.Frontmatter = admManifest("1.0.0", "sensitivity: low\n")
				*rec = storetest.Seal(t, *rec, f.objects, nil)
				rec.Signature = sig
			},
			sentinel: core.ErrStoredSignatureInvalid,
		},
		{
			name: "bytes altered and the hash recomputed with the envelope cleared",
			mutate: func(t *testing.T, f *admFixture, rec *store.ManifestRecord) {
				rec.Frontmatter = admManifest("1.0.0", "sensitivity: low\n")
				*rec = storetest.Seal(t, *rec, f.objects, nil)
			},
			sentinel: core.ErrStoredSignatureMissing,
		},
		{
			name: "another key's envelope over the correct hash",
			mutate: func(t *testing.T, f *admFixture, rec *store.ManifestRecord) {
				*rec = storetest.Seal(t, *rec, f.objects, f.other)
			},
			sentinel: core.ErrStoredSignatureInvalid,
		},
		{
			name: "second ref under an existing path placed first",
			mutate: func(t *testing.T, f *admFixture, rec *store.ManifestRecord) {
				body := []byte("shadow bytes")
				dup := store.ResourceRef{Path: "a.txt", ContentHash: f.object(t, body), Size: int64(len(body))}
				rec.Resources = append([]store.ResourceRef{dup}, rec.Resources...)
			},
			sentinel: core.ErrContentHashMismatch,
		},
		{
			name: "second ref under an existing path placed last",
			mutate: func(t *testing.T, f *admFixture, rec *store.ManifestRecord) {
				body := []byte("shadow bytes")
				rec.Resources = append(rec.Resources, store.ResourceRef{Path: "a.txt", ContentHash: f.object(t, body), Size: int64(len(body))})
			},
			sentinel: core.ErrContentHashMismatch,
		},
		{
			name: "an object store whose Get fails",
			mutate: func(_ *testing.T, f *admFixture, _ *store.ManifestRecord) {
				f.failGet = errors.New("backend down")
			},
			sentinel: core.ErrUnavailable,
		},
		{
			name: "an object store whose Get blocks past the deadline",
			mutate: func(t *testing.T, f *admFixture, _ *store.ManifestRecord) {
				f.blockGet = make(chan struct{})
				t.Cleanup(func() { close(f.blockGet) })
			},
			sentinel: core.ErrUnavailable,
		},
		{
			// Assembly reads every body before any ref is bound, so an inline
			// ref with a wrong size ahead of an object read that times out is
			// answered as unavailable rather than as a hash mismatch.
			name: "an inline ref with a wrong size ahead of an object read that times out",
			mutate: func(t *testing.T, f *admFixture, rec *store.ManifestRecord) {
				rec.Resources[0].Size++
				f.blockGet = make(chan struct{})
				t.Cleanup(func() { close(f.blockGet) })
			},
			sentinel: core.ErrUnavailable,
		},
	}
	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAdmFixture(t)
			rec := f.admRow(t, "ops/row")
			tc.mutate(t, f, &rec)
			f.put(t, rec)
			_, err := admLoad(f.registryWithFaults(f.key), "ops/row")
			wantRefused(t, err, tc.sentinel, "ops/row")
		})
	}

	t.Run("a registry with no object store refuses an object-held body", func(t *testing.T) {
		t.Parallel()
		f := newAdmFixture(t)
		f.put(t, f.admRow(t, "ops/row"))
		reg := core.New(f.st, admTenant, nil)
		_, err := admLoad(reg, "ops/row")
		wantRefused(t, err, core.ErrUnavailable, "ops/row")
	})

	t.Run("no signer admits bytes altered with the hash recomputed", func(t *testing.T) {
		t.Parallel()
		f := newAdmFixture(t)
		rec := f.admRow(t, "ops/row")
		rec.Frontmatter = admManifest("1.0.0", "sensitivity: low\n")
		rec = storetest.Seal(t, rec, f.objects, nil)
		f.put(t, rec)
		res, err := admLoad(f.registry(nil), "ops/row")
		if err != nil {
			t.Fatalf("LoadArtifact: %v", err)
		}
		if res.Sensitivity != "low" {
			t.Errorf("Sensitivity = %q, want low", res.Sensitivity)
		}
	})

	t.Run("derived fields edited alone are served from the bytes", func(t *testing.T) {
		t.Parallel()
		f := newAdmFixture(t)
		rec := f.admRow(t, "ops/row")
		rec.Body = []byte("forged body")
		rec.Type = "skill"
		rec.Sensitivity = "low"
		rec.Deprecated = true
		rec.ReplacedBy = "forged/next"
		rec.AuditRedact = []string{"layer"}
		f.put(t, rec)
		res, err := admLoad(f.registry(f.key), "ops/row")
		if err != nil {
			t.Fatalf("LoadArtifact: %v", err)
		}
		if res.ManifestBody != "body for 1.0.0\n" || res.Type != "agent" || res.Sensitivity != "medium" || res.Deprecated || res.ReplacedBy != "" || res.DeprecationWarning != "" {
			t.Errorf("served %q %q %q %v %q, want the parsed values", res.ManifestBody, res.Type, res.Sensitivity, res.Deprecated, res.ReplacedBy)
		}
		if ev := f.events.ofType("artifact.loaded"); len(ev) != 1 || len(ev[0].RedactKeys) != 0 {
			t.Errorf("read event RedactKeys = %+v, want none", ev)
		}
	})

	t.Run("identity rewritten with bytes, hash, and envelope unchanged is admitted", func(t *testing.T) {
		t.Parallel()
		f := newAdmFixture(t)
		rec := f.admRow(t, "ops/row")
		rec.ArtifactID = "ops/impostor"
		rec.Version = "9.9.9"
		f.put(t, rec)
		res, err := admLoad(f.registry(f.key), "ops/impostor")
		if err != nil {
			t.Fatalf("LoadArtifact: %v", err)
		}
		if res.Version != "9.9.9" {
			t.Errorf("Version = %q, want the stored row's 9.9.9", res.Version)
		}
	})

	t.Run("empty frontmatter serves its stored fields", func(t *testing.T) {
		t.Parallel()
		f := newAdmFixture(t)
		rec := storetest.Seal(t, store.ManifestRecord{
			TenantID: admTenant, ArtifactID: "ops/bare", Version: "1.0.0", Layer: "l",
			Type: "agent", Sensitivity: "high", ReplacedBy: "ops/next", Body: []byte("stored body"),
		}, nil, f.key)
		f.put(t, rec)
		res, err := admLoad(f.registry(f.key), "ops/bare")
		if err != nil {
			t.Fatalf("LoadArtifact: %v", err)
		}
		if res.Sensitivity != "high" || res.ReplacedBy != "ops/next" || res.ManifestBody != "stored body" {
			t.Errorf("served %q %q %q, want the stored values", res.Sensitivity, res.ReplacedBy, res.ManifestBody)
		}
	})
}

// admBlockedReadTimeout is the read deadline of an arm whose Get blocks. The
// deadline is the only way such a read ends, so a short one keeps the arm
// fast, and a deadline that fires late under load only slows the arm down.
const admBlockedReadTimeout = 50 * time.Millisecond

// registryWithFaults builds the fixture's registry over an object store that
// applies the failures an arm configured. Only an arm whose Get blocks takes
// the short deadline. Every other arm takes the §13.12 default, because
// GetWithDeadline runs each read in a goroutine against a real-clock
// deadline: on a loaded machine under -race, an in-memory read not scheduled
// within a short deadline is answered as registry.unavailable, which replaces
// the hash or signature refusal the arm asserts.
func (f *admFixture) registryWithFaults(signer sign.Provider) *core.Registry {
	objects := &failingObjects{Memory: f.objects, block: f.blockGet, getFail: f.failGet}
	timeout := objectstore.DefaultReadTimeout
	if f.blockGet != nil {
		timeout = admBlockedReadTimeout
	}
	return core.New(f.st, admTenant, nil).
		WithAdmission(signer, objects, timeout).
		WithAudit(f.events.emit)
}

// admPlainRow is a sealed, signed agent row whose manifest carries extra
// beside its type and version.
func (f *admFixture) admPlainRow(t *testing.T, id, ver, extra string, signer sign.Provider) store.ManifestRecord {
	t.Helper()
	return storetest.Seal(t, store.ManifestRecord{
		TenantID: admTenant, ArtifactID: id, Version: ver, Layer: "l", Type: "agent",
		Frontmatter: admManifest(ver, extra),
	}, nil, signer)
}

// admDispositions is CODE-14's column table: the disposition of every field of
// store.ManifestRecord and store.ResourceRef under §13.4 admission.
var admDispositions = map[string]string{
	"ManifestRecord.Frontmatter":      "covered",
	"ManifestRecord.SkillRaw":         "covered",
	"ManifestRecord.Resources":        "covered",
	"ResourceRef.Path":                "covered",
	"ResourceRef.Inline":              "covered",
	"ManifestRecord.ContentHash":      "checked",
	"ResourceRef.ContentHash":         "checked",
	"ResourceRef.Size":                "checked",
	"ManifestRecord.Signature":        "checked",
	"ManifestRecord.Body":             "derived",
	"ManifestRecord.Type":             "derived",
	"ManifestRecord.Sensitivity":      "derived",
	"ManifestRecord.Deprecated":       "derived",
	"ManifestRecord.ReplacedBy":       "derived",
	"ManifestRecord.AuditRedact":      "derived",
	"ManifestRecord.TenantID":         "selection",
	"ManifestRecord.ArtifactID":       "selection",
	"ManifestRecord.Version":          "selection",
	"ManifestRecord.Layer":            "selection",
	"ManifestRecord.IngestedAt":       "selection",
	"ManifestRecord.DeletedAt":        "selection",
	"ManifestRecord.DeprecatedAt":     "selection",
	"ManifestRecord.Name":             "search-only",
	"ManifestRecord.Description":      "search-only; derived for a plain-skill row",
	"ManifestRecord.WhenToUse":        "search-only",
	"ManifestRecord.Tags":             "search-only; derived from SKILL.md metadata for a plain-skill row",
	"ManifestRecord.SearchVisibility": "search-only",
	"ResourceRef.ContentType":         "served as stored",
	// §7.2, §13.4: a registry assertion outside the delivery record that no
	// consumer check reads; ingest and the fill compute it from the covered
	// fields with the resolution admission applies.
	"ManifestRecord.PackageDigest": "served as stored",
	// §7.2, §4.7.11: registry assertions outside the delivery record that no
	// consumer check reads; serving decides the policy validity of a
	// verified outcome.
	"ManifestRecord.AttestationOutcome":     "served as stored, or as failed while the layer's policy is invalid",
	"ManifestRecord.AttestationFailure":     "served as stored",
	"ManifestRecord.AttestationEvaluatedAt": "served as stored",
}

// Spec: §13.4 — every stored field has one admission disposition, so a field
// added to either record type fails here until it is disposed of.
func TestAdmit_EveryRecordFieldIsDisposed(t *testing.T) {
	t.Parallel()
	var fields []string
	for _, typ := range []reflect.Type{reflect.TypeOf(store.ManifestRecord{}), reflect.TypeOf(store.ResourceRef{})} {
		for _, sf := range reflect.VisibleFields(typ) {
			fields = append(fields, typ.Name()+"."+sf.Name)
		}
	}
	present := map[string]bool{}
	for _, name := range fields {
		present[name] = true
		if _, ok := admDispositions[name]; !ok {
			t.Errorf("%s has no admission disposition", name)
		}
	}
	var stale []string
	for name := range admDispositions {
		if !present[name] {
			stale = append(stale, name)
		}
	}
	sort.Strings(stale)
	for _, name := range stale {
		t.Errorf("the disposition table names %s, which does not exist", name)
	}
}

// Spec: §8.2, §13.4 — a full load's read event carries the audit_redact key
// set admission derives from the manifest, whatever the stored column says.
func TestLoadArtifact_ReadEventRedactsDerivedKeys(t *testing.T) {
	t.Parallel()
	f := newAdmFixture(t)
	f.put(t, f.admPlainRow(t, "ops/pii", "1.0.0", "ssn: 123-45-6789\naudit_redact: [ssn]\n", nil))
	if _, err := admLoad(f.registry(nil), "ops/pii"); err != nil {
		t.Fatalf("LoadArtifact: %v", err)
	}
	ev := f.events.ofType("artifact.loaded")
	if len(ev) != 1 || !reflect.DeepEqual(ev[0].RedactKeys, []string{"ssn"}) {
		t.Fatalf("read event = %+v, want RedactKeys [ssn]", ev)
	}
}

// revalidateAll reports every result as a bypass, as a HEAD does.
func revalidateAll(*core.LoadArtifactResult) bool { return true }

// Spec: §8.2, §13.4 — a revalidation answered without admission records the
// key set a full load would: the row's own directive.
func TestLoadArtifact_RevalidatedReadEventRedactsKeys(t *testing.T) {
	t.Parallel()
	revalidate := func(t *testing.T, reg *core.Registry, id string) (*core.LoadArtifactResult, error) {
		t.Helper()
		return reg.LoadArtifact(context.Background(), layer.Identity{IsPublic: true}, id, core.LoadArtifactOptions{Revalidate: revalidateAll})
	}

	t.Run("own directive", func(t *testing.T) {
		t.Parallel()
		f := newAdmFixture(t)
		f.put(t, f.admPlainRow(t, "ops/r", "1.0.0", "audit_redact: [version]\n", nil))
		if _, err := revalidate(t, f.registry(nil), "ops/r"); err != nil {
			t.Fatalf("LoadArtifact: %v", err)
		}
		assertRedactsVersion(t, f)
	})

	t.Run("plain-skill row records no stored column", func(t *testing.T) {
		t.Parallel()
		f := newAdmFixture(t)
		f.put(t, admTamperedPlainSkill(t, "ops/plain", admPlainSkillMD))
		if _, err := f.registry(nil).LoadArtifact(context.Background(), layer.Identity{IsPublic: true}, "ops/plain",
			core.LoadArtifactOptions{Version: "1.0.0", Revalidate: revalidateAll}); err != nil {
			t.Fatalf("LoadArtifact: %v", err)
		}
		ev := f.events.ofType("artifact.loaded")
		if len(ev) != 1 || len(ev[0].RedactKeys) != 0 {
			t.Errorf("read event = %+v, want no audit_redact keys, as a full load records", ev)
		}
	})

	t.Run("unparseable manifest records its stored column", func(t *testing.T) {
		t.Parallel()
		f := newAdmFixture(t)
		f.put(t, storetest.Seal(t, store.ManifestRecord{
			TenantID: admTenant, ArtifactID: "ops/broken", Version: "1.0.0", Layer: "l", Type: "agent",
			Frontmatter: []byte("---\ntype: [unclosed\n---\n\nbody\n"),
			AuditRedact: []string{"version"},
		}, nil, nil))
		if _, err := revalidate(t, f.registry(nil), "ops/broken"); err != nil {
			t.Fatalf("LoadArtifact: %v", err)
		}
		assertRedactsVersion(t, f)
	})
}

// Spec: §8.2, §13.4 — a row whose manifest is empty is served with its stored
// audit_redact, deprecated, and replaced_by, so a full load and a revalidation
// of it record the same key set.
func TestLoadArtifact_EmptyManifestKeepsStoredFields(t *testing.T) {
	t.Parallel()
	f := newAdmFixture(t)
	f.put(t, storetest.Seal(t, store.ManifestRecord{
		TenantID: admTenant, ArtifactID: "base/p", Version: "1.0.0", Layer: "l", Type: "agent",
		Frontmatter: nil,
		AuditRedact: []string{"version"}, Deprecated: true, ReplacedBy: "base/q",
	}, nil, nil))
	reg := f.registry(nil)

	res, err := admLoadVersion(reg, "base/p", "1.0.0")
	if err != nil {
		t.Fatalf("full LoadArtifact: %v", err)
	}
	if !res.Deprecated || res.ReplacedBy != "base/q" {
		t.Errorf("full load deprecated=%v replaced_by=%q, want the stored true and base/q", res.Deprecated, res.ReplacedBy)
	}
	if _, err := reg.LoadArtifact(context.Background(), layer.Identity{IsPublic: true}, "base/p",
		core.LoadArtifactOptions{Version: "1.0.0", Revalidate: revalidateAll}); err != nil {
		t.Fatalf("revalidated LoadArtifact: %v", err)
	}
	ev := f.events.ofType("artifact.loaded")
	if len(ev) != 2 {
		t.Fatalf("artifact.loaded events = %d, want 2", len(ev))
	}
	for i, e := range ev {
		if !reflect.DeepEqual(e.RedactKeys, []string{"version"}) {
			t.Errorf("read event %d RedactKeys = %v, want [version]", i, e.RedactKeys)
		}
	}
}

func assertRedactsVersion(t *testing.T, f *admFixture) {
	t.Helper()
	ev := f.events.ofType("artifact.loaded")
	if len(ev) != 1 {
		t.Fatalf("artifact.loaded events = %d, want 1", len(ev))
	}
	if !reflect.DeepEqual(ev[0].RedactKeys, []string{"version"}) || ev[0].Context["version"] == "" {
		t.Errorf("read event = %+v, want RedactKeys [version] beside a version context key", ev[0])
	}
}

// Spec: §6.3.1, §13.4 — the revalidation bypass is consulted only after the
// load-scope check, so a caller outside its scope is denied as on a full load.
func TestLoadArtifact_RevalidationKeepsLoadScope(t *testing.T) {
	t.Parallel()
	for _, scope := range []string{"podium:load:other/*", "podium:load:ops/r@2.x"} {
		t.Run(scope, func(t *testing.T) {
			t.Parallel()
			f := newAdmFixture(t)
			f.put(t, f.admPlainRow(t, "ops/r", "1.0.0", "", nil))
			id := layer.Identity{Sub: "alice", IsAuthenticated: true, Scopes: []string{scope}}
			_, err := f.registry(nil).LoadArtifact(context.Background(), id, "ops/r", core.LoadArtifactOptions{Revalidate: revalidateAll})
			if !errors.Is(err, core.ErrNotFound) {
				t.Fatalf("err = %v, want ErrNotFound", err)
			}
			if denied := f.events.ofType("visibility.denied"); len(denied) != 1 {
				t.Errorf("visibility.denied events = %d, want 1", len(denied))
			}
			loaded := f.events.ofType("artifact.loaded")
			if len(loaded) != 1 || loaded[0].ResultSize != 0 {
				t.Fatalf("artifact.loaded = %+v, want one event of size 0", loaded)
			}
			if _, ok := loaded[0].Context["content_hash"]; ok {
				t.Errorf("a denied revalidation recorded a content_hash: %+v", loaded[0].Context)
			}
		})
	}
}

// Spec: §13.4 — the admission sentinels carry their §6.10 codes.
func TestAdmit_SentinelsCarryTheirCodes(t *testing.T) {
	t.Parallel()
	for sentinel, code := range map[error]string{
		core.ErrContentHashMismatch:    "materialize.content_hash_mismatch",
		core.ErrStoredSignatureMissing: "materialize.signature_missing",
		core.ErrStoredSignatureInvalid: "materialize.signature_invalid",
	} {
		if sentinel.Error() != code {
			t.Errorf("sentinel %q, want %q", sentinel.Error(), code)
		}
	}
}

// admPlainSkillMD is the SKILL.md of a plain skill: a package with no
// ARTIFACT.md, stored with an empty manifest.
const admPlainSkillMD = "---\nname: plain\ndescription: The admitted description.\n---\n\nAdmitted skill prose.\n"

// admTamperedPlainSkill is a sealed plain-skill row whose unhashed columns a
// metadata-store writer rewrote after ingest: every served column names a
// value the admitted SKILL.md does not state.
func admTamperedPlainSkill(t *testing.T, id, skillRaw string) store.ManifestRecord {
	t.Helper()
	rec := storetest.Seal(t, store.ManifestRecord{
		TenantID: admTenant, ArtifactID: id, Version: "1.0.0", Layer: "l",
		SkillRaw: []byte(skillRaw),
	}, nil, nil)
	rec.Type = "agent"
	rec.Body = []byte("injected body\n")
	rec.Description = "injected description"
	rec.Tags = []string{"injected"}
	rec.Sensitivity = "high"
	rec.Deprecated = true
	rec.ReplacedBy = "ops/elsewhere"
	rec.AuditRedact = []string{"name"}
	return rec
}

// admLoadVersion loads id at an exact version, so a tampered deprecation
// column does not steer the latest selection away from the row under test.
func admLoadVersion(reg *core.Registry, id, ver string) (*core.LoadArtifactResult, error) {
	return reg.LoadArtifact(context.Background(), layer.Identity{IsPublic: true}, id, core.LoadArtifactOptions{Version: ver})
}

// Spec: §13.4 — a row whose manifest is empty and whose SKILL.md parses is a
// skill with no ARTIFACT.md. Its served type, body, sensitivity, deprecation,
// replacement, and audit_redact keys come from the admitted SKILL.md, and its
// served ARTIFACT.md is the synthesized document, whatever the stored columns
// say.
func TestAdmit_PlainSkillRowServesItsAdmittedSkill(t *testing.T) {
	t.Parallel()
	f := newAdmFixture(t)
	f.put(t, admTamperedPlainSkill(t, "ops/plain", admPlainSkillMD))
	res, err := admLoadVersion(f.registry(nil), "ops/plain", "1.0.0")
	if err != nil {
		t.Fatalf("LoadArtifact: %v", err)
	}
	if res.Type != "skill" || res.ManifestBody != "Admitted skill prose.\n" {
		t.Errorf("type=%q body=%q, want skill and the SKILL.md body", res.Type, res.ManifestBody)
	}
	if res.Sensitivity != "" || res.Deprecated || res.ReplacedBy != "" || res.DeprecationWarning != "" {
		t.Errorf("sensitivity=%q deprecated=%v replaced_by=%q, want the empty values ingest stores", res.Sensitivity, res.Deprecated, res.ReplacedBy)
	}
	want, err := manifest.SynthesizedSkillDocument("1.0.0")
	if err != nil {
		t.Fatalf("SynthesizedSkillDocument: %v", err)
	}
	if !bytes.Equal(res.Frontmatter, want) {
		t.Errorf("frontmatter = %q, want the synthesized %q", res.Frontmatter, want)
	}
	ev := f.events.ofType("artifact.loaded")
	if len(ev) != 1 || len(ev[0].RedactKeys) != 0 {
		t.Errorf("read event = %+v, want no audit_redact keys", ev)
	}
}

// admPlainSkillMetadataMD is the SKILL.md of a plain skill whose metadata
// carries Podium fields in their §4.3.4 encodings. Every value differs from
// the one admTamperedPlainSkill injects into the matching column, except the
// deprecation flag, which the replacement and the warning tell apart.
const admPlainSkillMetadataMD = "---\nname: plain\ndescription: The admitted description.\nmetadata:\n" +
	"  version: \"1.0.0\"\n  sensitivity: medium\n  deprecated: \"true\"\n" +
	"  replaced_by: ops/successor\n  tags: \"release, notes\"\n---\n\nAdmitted skill prose.\n"

// Spec: §4.3.4, §13.4 — a plain-skill row's tags, sensitivity, deprecation
// flag, and replacement are the values §4.3.4 resolves from its admitted
// SKILL.md metadata, whatever the stored columns say, and its served
// ARTIFACT.md stays the synthesized document of the version alone.
func TestAdmit_PlainSkillRowServesItsMetadataFields(t *testing.T) {
	t.Parallel()
	f := newAdmFixture(t)
	rec := admTamperedPlainSkill(t, "ops/plain", admPlainSkillMetadataMD)
	f.put(t, rec)
	reg := f.registry(nil)
	res, err := admLoadVersion(reg, "ops/plain", "1.0.0")
	if err != nil {
		t.Fatalf("LoadArtifact: %v", err)
	}
	if res.Type != "skill" || res.ManifestBody != "Admitted skill prose.\n" {
		t.Errorf("type=%q body=%q, want skill and the SKILL.md body", res.Type, res.ManifestBody)
	}
	if res.Sensitivity != "medium" || !res.Deprecated || res.ReplacedBy != "ops/successor" {
		t.Errorf("sensitivity=%q deprecated=%v replaced_by=%q, want the metadata medium, true, and ops/successor",
			res.Sensitivity, res.Deprecated, res.ReplacedBy)
	}
	if !strings.Contains(res.DeprecationWarning, "ops/successor") {
		t.Errorf("deprecation warning = %q, want it to name the metadata replacement", res.DeprecationWarning)
	}
	want, err := manifest.SynthesizedSkillDocument("1.0.0")
	if err != nil {
		t.Fatalf("SynthesizedSkillDocument: %v", err)
	}
	if !bytes.Equal(res.Frontmatter, want) {
		t.Errorf("frontmatter = %q, want the synthesized %q", res.Frontmatter, want)
	}
	if ev := f.events.ofType("artifact.loaded"); len(ev) != 1 || len(ev[0].RedactKeys) != 0 {
		t.Errorf("read event = %+v, want no audit_redact keys", ev)
	}
	tags, err := core.AdmittedTags(context.Background(), reg, rec)
	if err != nil {
		t.Fatalf("AdmittedTags: %v", err)
	}
	if !reflect.DeepEqual(tags, []string{"release", "notes"}) {
		t.Errorf("admitted tags = %v, want the metadata [release notes] in place of the injected column", tags)
	}
}

// Spec: §4.3.4, §13.4 — a field the SKILL.md metadata of a plain skill does
// not state resolves empty. Admission never falls back to a stored column for
// it, so the injected sensitivity, deprecation, and replacement serve empty.
func TestAdmit_PlainSkillRowWithTagsOnlyServesEmptyFields(t *testing.T) {
	t.Parallel()
	f := newAdmFixture(t)
	skill := "---\nname: plain\ndescription: The admitted description.\nmetadata:\n  tags: \"one, two\"\n---\n\nAdmitted skill prose.\n"
	rec := admTamperedPlainSkill(t, "ops/tags", skill)
	f.put(t, rec)
	reg := f.registry(nil)
	res, err := admLoadVersion(reg, "ops/tags", "1.0.0")
	if err != nil {
		t.Fatalf("LoadArtifact: %v", err)
	}
	if res.Sensitivity != "" || res.Deprecated || res.ReplacedBy != "" || res.DeprecationWarning != "" {
		t.Errorf("sensitivity=%q deprecated=%v replaced_by=%q warning=%q, want empty values",
			res.Sensitivity, res.Deprecated, res.ReplacedBy, res.DeprecationWarning)
	}
	tags, err := core.AdmittedTags(context.Background(), reg, rec)
	if err != nil {
		t.Fatalf("AdmittedTags: %v", err)
	}
	if !reflect.DeepEqual(tags, []string{"one", "two"}) {
		t.Errorf("admitted tags = %v, want the metadata [one two]", tags)
	}
}

// admBothFilesSkill is a sealed skill row with an ARTIFACT.md and a SKILL.md
// whose metadata states sensitivity high. The stored sensitivity column is
// set after sealing, as a metadata-store writer would set it, because the
// content hash covers the bytes alone.
func admBothFilesSkill(t *testing.T, id, artifactExtra, column string) store.ManifestRecord {
	t.Helper()
	rec := storetest.Seal(t, store.ManifestRecord{
		TenantID: admTenant, ArtifactID: id, Version: "1.0.0", Layer: "l", Type: "skill",
		Frontmatter: []byte("---\ntype: skill\nversion: 1.0.0\n" + artifactExtra + "---\n"),
		SkillRaw:    []byte("---\nname: both\ndescription: Both files.\nmetadata:\n  sensitivity: high\n---\n\nBoth-files prose.\n"),
	}, nil, nil)
	rec.Sensitivity = column
	return rec
}

// Spec: §4.3.4, §13.4 — admission resolves a both-files skill row by key
// presence in its admitted ARTIFACT.md: a key the manifest omits takes the
// SKILL.md metadata value, and a key it states keeps the stated value.
func TestAdmit_BothFilesSkillRowResolvesByKeyPresence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, extra, column, want string
	}{
		{name: "ARTIFACT.md omits sensitivity", column: "low", want: "high"},
		{name: "ARTIFACT.md states sensitivity", extra: "sensitivity: low\n", column: "high", want: "low"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAdmFixture(t)
			f.put(t, admBothFilesSkill(t, "ops/both", tc.extra, tc.column))
			res, err := admLoadVersion(f.registry(nil), "ops/both", "1.0.0")
			if err != nil {
				t.Fatalf("LoadArtifact: %v", err)
			}
			if res.Sensitivity != tc.want {
				t.Errorf("sensitivity = %q, want %q (stored column %q)", res.Sensitivity, tc.want, tc.column)
			}
			if res.Type != "skill" || res.ManifestBody != "Both-files prose.\n" {
				t.Errorf("type=%q body=%q, want skill and the SKILL.md body", res.Type, res.ManifestBody)
			}
		})
	}
}

// Spec: §13.4 — a row whose manifest is empty and whose SKILL.md carries no
// frontmatter is not a plain skill. It keeps the stored-value path and serves
// its stored manifest, which is empty.
func TestAdmit_EmptyManifestWithUnparseableSkillKeepsStoredValues(t *testing.T) {
	t.Parallel()
	f := newAdmFixture(t)
	f.put(t, admTamperedPlainSkill(t, "ops/raw", "no frontmatter here\n"))
	res, err := admLoadVersion(f.registry(nil), "ops/raw", "1.0.0")
	if err != nil {
		t.Fatalf("LoadArtifact: %v", err)
	}
	if res.Type != "agent" || res.ManifestBody != "injected body\n" || res.Sensitivity != "high" || !res.Deprecated {
		t.Errorf("type=%q body=%q sensitivity=%q deprecated=%v, want the stored values", res.Type, res.ManifestBody, res.Sensitivity, res.Deprecated)
	}
	if len(res.Frontmatter) != 0 {
		t.Errorf("frontmatter = %q, want the empty stored manifest", res.Frontmatter)
	}
}

// Spec: §13.4, §4.7.6 — a stored skill row whose manifest parses and declares
// type: skill and whose SKILL.md does not parse is an unresolved package, so
// admission serves its stored values rather than resolving the manifest
// alone. Before the change, the load served the manifest's sensitivity,
// deprecation, and replacement, which no package digest of the row frames.
func TestLoadArtifact_SkillWithUnparseableSkillMDKeepsStoredFields(t *testing.T) {
	t.Parallel()
	f := newAdmFixture(t)
	f.put(t, storetest.Seal(t, store.ManifestRecord{
		TenantID: admTenant, ArtifactID: "ops/legacy", Version: "1.0.0", Layer: "l", Type: "skill",
		Sensitivity: "low", Body: []byte("Stored body.\n"),
		Frontmatter: []byte("---\ntype: skill\nversion: 1.0.0\nsensitivity: high\ndeprecated: true\nreplaced_by: ops/next\n---\n"),
		SkillRaw:    []byte("---\nname: [unclosed\n---\n\nBody.\n"),
	}, nil, nil))
	res, err := admLoadVersion(f.registry(nil), "ops/legacy", "1.0.0")
	if err != nil {
		t.Fatalf("LoadArtifact: %v", err)
	}
	if res.Type != "skill" || res.Sensitivity != "low" || res.Deprecated || res.ReplacedBy != "" {
		t.Errorf("served type=%q sensitivity=%q deprecated=%v replaced_by=%q, want the stored skill, low, false, and none",
			res.Type, res.Sensitivity, res.Deprecated, res.ReplacedBy)
	}
	if res.ManifestBody != "Stored body.\n" {
		t.Errorf("served body = %q, want the stored body", res.ManifestBody)
	}
}
