package main

import (
	"context"
	"net/http"
	"path/filepath"

	"github.com/lennylabs/podium/pkg/attest"
)

// bundleStore keeps attestation bundles by §6.5 scope and attestation
// digest. The registry decides per caller whether it serves a bundle
// (§7.3.5), so a bundle is kept under the scope of the credential that
// fetched it and is never read under another scope.
type bundleStore interface {
	get(scope, digest string) ([]byte, bool)
	put(scope, digest string, b []byte) error
}

// dirBundleStore keeps each scope's bundles in a directory of its own,
// ${PODIUM_CACHE_DIR}/attestations/<scope>/<hex>. A scope is the hexadecimal
// digest scopeForCredential returns, so it is a valid file name everywhere.
type dirBundleStore struct {
	dir      string
	maxBytes int64
}

func (d dirBundleStore) cache(scope string) attest.DirCache {
	return attest.DirCache{Dir: filepath.Join(d.dir, scope), MaxBytes: d.maxBytes}
}

func (d dirBundleStore) get(scope, digest string) ([]byte, bool) {
	return d.cache(scope).Get(digest)
}

func (d dirBundleStore) put(scope, digest string, b []byte) error {
	return d.cache(scope).Put(digest, b)
}

// memoryBundleStore keeps bundles in memory under a key that joins the scope
// and the digest, for a server whose content cache is disabled. The token of
// one process can rotate to another identity, so the memory cache is scoped
// as the directory is.
type memoryBundleStore struct {
	m *attest.MemoryCache
}

func (m memoryBundleStore) get(scope, digest string) ([]byte, bool) {
	return m.m.Get(scope + "/" + digest)
}

func (m memoryBundleStore) put(scope, digest string, b []byte) error {
	return m.m.Put(scope+"/"+digest, b)
}

// scopedBundles is the bundle source of the server's attestation checker. It
// reads a bundle under the scope of the credential the next registry call
// would send, and records a fetched bundle under the scope of the credential
// the fetch sent, so a credential that rotates during the fetch does not move
// one identity's bundle into another's scope. When the lookup credential
// cannot be read, the lookup misses rather than read another scope.
//
// Spec: §6.5 (Attestation cache), §4.7.11 (Attestation check, step 8)
type scopedBundles struct {
	store       bundleStore
	source      attest.HTTPBundleSource
	offlineOnly bool
	// lookupScope returns the scope of the credential the next call would
	// send, and false when that credential cannot be read.
	lookupScope func() (string, bool)
	// scopeOf returns the scope of a credential a request sent.
	scopeOf func(credential string) string
}

// Bundle returns the bundle with the digest under the caller's scope,
// fetching it under the caller's credential when it is not cached there.
func (b scopedBundles) Bundle(ctx context.Context, digest string) ([]byte, error) {
	view := &scopedBundleView{store: b.store}
	view.lookup, view.lookupOK = b.lookupScope()
	src := b.source
	prepare := src.Prepare
	src.Prepare = func(req *http.Request) {
		if prepare != nil {
			prepare(req)
		}
		view.write, view.writeOK = b.scopeOf(sentCredential(req)), true
	}
	return attest.CachedBundles{Cache: view, Source: src, OfflineOnly: b.offlineOnly}.Bundle(ctx, digest)
}

// scopedBundleView is the attest.BundleCache of one Bundle call: Get reads
// under the lookup scope and Put writes under the scope of the credential the
// fetch sent. It is used by one goroutine, the call that built it.
type scopedBundleView struct {
	store    bundleStore
	lookup   string
	lookupOK bool
	write    string
	writeOK  bool
}

func (v *scopedBundleView) Get(digest string) ([]byte, bool) {
	if !v.lookupOK {
		return nil, false
	}
	return v.store.get(v.lookup, digest)
}

func (v *scopedBundleView) Put(digest string, b []byte) error {
	// CachedBundles puts only after a fetch, whose Prepare set the write
	// scope; a put without one records nothing rather than guess a scope.
	if !v.writeOK {
		return nil
	}
	return v.store.put(v.write, digest, b)
}
