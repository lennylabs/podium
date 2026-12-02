package ingest_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/lennylabs/podium/pkg/objectstore"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/version"
)

// putRecorder is a fake ingest.ResourcePut that records every uploaded
// blob so tests can assert what reached the §7.2 object store.
type putRecorder struct {
	mu      sync.Mutex
	objects map[string][]byte
}

func newPutRecorder() *putRecorder { return &putRecorder{objects: map[string][]byte{}} }

func (p *putRecorder) put(_ context.Context, key string, body []byte, _ string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.objects[key] = append([]byte(nil), body...)
	return nil
}

func hashKey(body []byte) string {
	h := sha256.Sum256(body)
	return hex.EncodeToString(h[:])
}

// Spec: §7.2 / §4.4 — with an object store wired, ingest persists a
// resource ref per bundled file, uploads every blob keyed by content
// hash, keeps small resources inline on the record, and drops the inline
// bytes of large resources (delivered from object storage).
func TestIngest_PersistsResourcesWithObjectStore(t *testing.T) {
	t.Parallel()
	small := []byte("print('inline')\n")
	large := []byte(strings.Repeat("A", objectstore.InlineCutoff+1024))
	files := fstest.MapFS{
		"finance/run/ARTIFACT.md":    &fstest.MapFile{Data: []byte(skillArtifact())},
		"finance/run/SKILL.md":       &fstest.MapFile{Data: []byte(skillBody("run"))},
		"finance/run/scripts/run.py": &fstest.MapFile{Data: small},
		"finance/run/data/big.bin":   &fstest.MapFile{Data: large},
	}
	rec := newPutRecorder()
	st := newStore(t)
	if _, err := ingest.Ingest(context.Background(), st, ingest.Request{
		TenantID: "t", LayerID: "L", Files: files, ResourcePut: rec.put,
	}); err != nil {
		t.Fatalf("ingest: %v", err)
	}

	mr, err := st.GetManifest(context.Background(), "t", "L", "finance/run", "1.0.0")
	if err != nil {
		t.Fatalf("GetManifest: %v", err)
	}
	if len(mr.Resources) != 2 {
		t.Fatalf("Resources len = %d, want 2: %+v", len(mr.Resources), mr.Resources)
	}
	byPath := map[string]int{}
	for i, r := range mr.Resources {
		byPath[r.Path] = i
	}
	smallRef := mr.Resources[byPath["scripts/run.py"]]
	if string(smallRef.Inline) != string(small) {
		t.Errorf("small resource should stay inline, got %q", smallRef.Inline)
	}
	if smallRef.ContentHash != "sha256:"+hashKey(small) {
		t.Errorf("small ContentHash = %q", smallRef.ContentHash)
	}
	largeRef := mr.Resources[byPath["data/big.bin"]]
	if largeRef.Inline != nil {
		t.Errorf("large resource inline bytes should be dropped, got %d bytes", len(largeRef.Inline))
	}
	if largeRef.Size != int64(len(large)) {
		t.Errorf("large Size = %d, want %d", largeRef.Size, len(large))
	}

	// Both blobs uploaded to the object store keyed by content hash.
	if got := rec.objects[hashKey(small)]; string(got) != string(small) {
		t.Errorf("small blob not uploaded under its hash")
	}
	if got := rec.objects[hashKey(large)]; string(got) != string(large) {
		t.Errorf("large blob not uploaded under its hash")
	}
}

// Spec: §4.1, §7.2 — the inline cutoff is inclusive. A resource of
// exactly objectstore.InlineCutoff bytes keeps its bytes inline on the
// record, and a resource one byte larger drops them. Both blobs reach
// the object store keyed by content hash.
func TestIngest_InlineCutoffBoundary(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		size       int
		wantInline bool
	}{
		{"at cutoff stays inline", objectstore.InlineCutoff, true},
		{"above cutoff drops inline", objectstore.InlineCutoff + 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := []byte(strings.Repeat("D", tc.size))
			files := fstest.MapFS{
				"finance/run/ARTIFACT.md":   &fstest.MapFile{Data: []byte(skillArtifact())},
				"finance/run/SKILL.md":      &fstest.MapFile{Data: []byte(skillBody("run"))},
				"finance/run/data/edge.bin": &fstest.MapFile{Data: body},
			}
			rec := newPutRecorder()
			st := newStore(t)
			if _, err := ingest.Ingest(context.Background(), st, ingest.Request{
				TenantID: "t", LayerID: "L", Files: files, ResourcePut: rec.put,
			}); err != nil {
				t.Fatalf("ingest: %v", err)
			}
			mr, err := st.GetManifest(context.Background(), "t", "L", "finance/run", "1.0.0")
			if err != nil {
				t.Fatalf("GetManifest: %v", err)
			}
			wantInline := []byte(nil)
			if tc.wantInline {
				wantInline = body
			}
			if len(mr.Resources) != 1 || !bytes.Equal(mr.Resources[0].Inline, wantInline) ||
				(tc.wantInline != (mr.Resources[0].Inline != nil)) ||
				mr.Resources[0].Size != int64(len(body)) || !bytes.Equal(rec.objects[hashKey(body)], body) {
				t.Errorf("size %d: resources = %+v, uploaded = %v; want inline=%v, Size=%d, blob uploaded",
					tc.size, mr.Resources, rec.objects[hashKey(body)] != nil, tc.wantInline, len(body))
			}
		})
	}
}

// Spec: §7.2 — without an object store (PODIUM_OBJECT_STORE=none), every
// resource keeps its bytes inline on the record regardless of size, so
// load_artifact can still serve them.
func TestIngest_PersistsResourcesInlineWithoutObjectStore(t *testing.T) {
	t.Parallel()
	large := []byte(strings.Repeat("B", objectstore.InlineCutoff+512))
	files := fstest.MapFS{
		"finance/run/ARTIFACT.md":  &fstest.MapFile{Data: []byte(skillArtifact())},
		"finance/run/SKILL.md":     &fstest.MapFile{Data: []byte(skillBody("run"))},
		"finance/run/data/big.bin": &fstest.MapFile{Data: large},
	}
	st := newStore(t)
	if _, err := ingest.Ingest(context.Background(), st, ingest.Request{
		TenantID: "t", LayerID: "L", Files: files, // ResourcePut nil
	}); err != nil {
		t.Fatalf("ingest: %v", err)
	}
	mr, err := st.GetManifest(context.Background(), "t", "L", "finance/run", "1.0.0")
	if err != nil {
		t.Fatalf("GetManifest: %v", err)
	}
	if len(mr.Resources) != 1 {
		t.Fatalf("Resources len = %d, want 1", len(mr.Resources))
	}
	if string(mr.Resources[0].Inline) != string(large) {
		t.Errorf("without an object store a large resource must stay inline")
	}
}

// Spec: §4.4 — an artifact with no bundled files has no resource refs.
func TestIngest_NoResourcesYieldsNoRefs(t *testing.T) {
	t.Parallel()
	files := fstest.MapFS{
		"finance/glossary/ARTIFACT.md": &fstest.MapFile{Data: []byte(agentArtifact("g"))},
	}
	st := newStore(t)
	if _, err := ingest.Ingest(context.Background(), st, ingest.Request{
		TenantID: "t", LayerID: "L", Files: files, ResourcePut: newPutRecorder().put,
	}); err != nil {
		t.Fatalf("ingest: %v", err)
	}
	mr, err := st.GetManifest(context.Background(), "t", "L", "finance/glossary", "1.0.0")
	if err != nil {
		t.Fatalf("GetManifest: %v", err)
	}
	if len(mr.Resources) != 0 {
		t.Errorf("Resources = %+v, want none", mr.Resources)
	}
}

// Spec: §4.7.6, §4.4 — a resource whose bytes exceed the inline cutoff is
// hashed over its full body, and the stored row keeps no inline copy of it.
// The digest is therefore reproducible from the row's Frontmatter, its
// SkillRaw, and the body fetched from object storage, which is what the
// §13.4 rehash pass rests on.
func TestIngest_ContentHashCoversTheFullBodyOfAnObjectStoreResource(t *testing.T) {
	t.Parallel()
	const path = "data/big.bin"
	large := []byte(strings.Repeat("C", objectstore.InlineCutoff+1024))
	files := fstest.MapFS{
		"finance/run/ARTIFACT.md": &fstest.MapFile{Data: []byte(skillArtifact())},
		"finance/run/SKILL.md":    &fstest.MapFile{Data: []byte(skillBody("run"))},
		"finance/run/" + path:     &fstest.MapFile{Data: large},
	}
	rec := newPutRecorder()
	st := newStore(t)
	if _, err := ingest.Ingest(context.Background(), st, ingest.Request{
		TenantID: "t", LayerID: "L", Files: files, ResourcePut: rec.put,
	}); err != nil {
		t.Fatalf("ingest: %v", err)
	}
	mr, err := st.GetManifest(context.Background(), "t", "L", "finance/run", "1.0.0")
	if err != nil {
		t.Fatalf("GetManifest: %v", err)
	}
	if len(mr.Resources) != 1 || mr.Resources[0].Path != path {
		t.Fatalf("Resources = %+v, want one entry for %s", mr.Resources, path)
	}
	full := "sha256:" + version.CanonicalContentHash(mr.Frontmatter, mr.SkillRaw,
		map[string][]byte{path: large})
	empty := "sha256:" + version.CanonicalContentHash(mr.Frontmatter, mr.SkillRaw,
		map[string][]byte{path: nil})
	if mr.Resources[0].Inline != nil || mr.ContentHash != full || full == empty {
		t.Errorf("Inline = %d bytes, ContentHash = %q, want nil inline and the digest over the full body %q (empty-body digest %q)",
			len(mr.Resources[0].Inline), mr.ContentHash, full, empty)
	}
}
