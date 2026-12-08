package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/lennylabs/podium/internal/revmark"
	"github.com/lennylabs/podium/pkg/version"
)

// resolutionCache is the §6.5 (id, version) resolution index. It is backed by
// an embedded BoltDB file, satisfying the §6.5 "Index DB: BoltDB or SQLite"
// requirement; the content cache remains a content-addressed directory tree.
//
// The bucket maps a reference to the copy it resolved to (§4.6 Same-ID
// copies), each key under the scope of the registry and identity that
// resolved it (scope below). <ref> is the §4.2 layer reference of the copy,
// which is the reserved component @ for a version 2 answer:
//
//   - <scope>|id@latest              → {ResolvedVersion, Layer: <ref>, FetchedAt}   30-second TTL
//   - <scope>|id@<pin>               → {Layer: <ref>, ContentHash, FetchedAt}       30-second TTL
//   - <scope>|id@layer:<ref>@latest  → {ResolvedVersion, FetchedAt}                 30-second TTL
//   - <scope>|id@layer:<ref>@<pin>   → {ContentHash, FetchedAt}                     immutable for an exact pin
//
// A bare `latest` lookup chains id@latest → (layer, semver) →
// id@layer:<ref>@semver → content_hash. The serving layer of a bare reference
// can change, so both bare kinds expire. An entry an earlier release wrote
// holds no layer and is a miss.
//
// A second bucket, revmark.Bucket(), holds the §6.5 revision marks: per
// credential scope, registry, artifact ID, and layer (revmark.Key), the
// highest artifact_revision accepted for a `latest` load under that scope
// that the layer served, stored as decimal Unix microseconds. The marks are
// consumer-side state, so the §7.2.1 timestamp encoding does not govern them.
type resolutionCache struct {
	// mu serializes every bucket access and both maps below. A mark is read
	// and advanced in one critical section, so two concurrent loads cannot
	// interleave a read of the mark with the other's write.
	mu  sync.Mutex
	dir string
	db  *bolt.DB
	// mem holds the revision marks, keyed by revmark.Key.Encode, when db is
	// nil: the cache directory is unset, or the index DB could not be opened
	// (another podium-mcp holds its lock). The marks then last for this
	// process only.
	mem map[string]storedMark
	// sessions holds the session references: per mark key and effective
	// session_id, the revision of the first `latest` answer this process
	// accepted in that session. They are always in memory, because a session
	// does not outlive the process that recorded its registry pin.
	sessions map[sessionMarkKey]uint64
	// servingLayers holds, per registry, artifact ID, and mark scope, the
	// layer of the previous accepted version 3 answer to a `latest` request
	// that named no layer, which the layer-change log line compares with.
	servingLayers map[string]string
	// observe, when set, receives one call per Resolve reporting whether the
	// lookup hit (true) or missed (false). It feeds the §13.8
	// podium_cache_hits_total / podium_cache_misses_total counters. Calls
	// against a disabled cache (no backing db) are not reported. nil disables
	// the callback.
	observe func(hit bool)
	// scope returns the §6.5 lookup scope: a digest of the registry and the
	// identity of the credential the next call would send, and false when
	// that credential cannot be read, in which case every lookup misses.
	// Every resolution key carries a scope, so a cache directory several
	// identities or registries use never answers one of them from another's
	// resolution. It is read once per operation, outside mu. nil scopes
	// nothing, which only tests that build the cache directly rely on.
	scope func() (string, bool)
	// scopeOf returns the §6.5 scope of a write from the credential the
	// registry call sent, so a credential that rotates during the call does
	// not move the answer to another identity's scope. nil scopes nothing.
	scopeOf func(credential string) string
	// touchGap is the least time between two recorded uses of one mark,
	// markUseInterval unless a test sets another.
	touchGap time.Duration
	// deleteMark deletes one mark when the cap makes room. nil deletes it from
	// the bucket; a test sets it to inject a storage failure.
	deleteMark func(b *bolt.Bucket, key []byte) error
	// markScopeOf returns the §6.5 revision-mark scope of a call from the
	// credential it sent. nil scopes nothing.
	markScopeOf func(credential string) string
}

// markScope returns the revision-mark scope for the credential a registry
// call sent, "" when none is set.
//
// Spec: §6.5 (Revision marks)
func (r *resolutionCache) markScope(credential string) string {
	if r == nil || r.markScopeOf == nil {
		return ""
	}
	return r.markScopeOf(credential)
}

// currentScope returns the lookup scope, ("", true) when none is set.
func (r *resolutionCache) currentScope() (string, bool) {
	if r == nil || r.scope == nil {
		return "", true
	}
	return r.scope()
}

// writeScope returns the scope a write records under for the credential a
// registry call sent, "" when none is set.
//
// Spec: §6.5 (Resolution cache)
func (r *resolutionCache) writeScope(credential string) string {
	if r == nil || r.scopeOf == nil {
		return ""
	}
	return r.scopeOf(credential)
}

// resolutionBucket is the BoltDB bucket holding every resolution entry.
var resolutionBucket = []byte("resolutions")

// sessionMarkKey identifies one session reference. The encoded mark key and
// the session are separate fields, so two sessions, two registries, or two
// artifact IDs never share an entry.
type sessionMarkKey struct {
	mark    string
	session string
}

// resolutionEntry is the value stored under a resolution key. A latest entry
// records the resolved semver (§6.5); a version entry records the content hash.
// Layer is the layer reference of the copy a bare reference resolved to, nil
// on a layer-qualified key, whose key names the layer, and on an entry an
// earlier release wrote. FetchedAt stamps when the resolution was last
// confirmed, backing the TTL.
type resolutionEntry struct {
	ResolvedVersion string    `json:"resolved_version,omitempty"`
	Layer           *string   `json:"layer,omitempty"`
	ContentHash     string    `json:"content_hash,omitempty"`
	FetchedAt       time.Time `json:"fetched_at"`
	// Members are the members of the answer the entry was recorded from
	// that the delivery directory does not keep, nil on an entry that
	// records none, which no cache delivery reads.
	Members *entryMembers `json:"members,omitempty"`
}

// entryMembers are the members of one answer that the entry of the
// reference a load names keeps under the credential scope (§6.5 Resolution
// cache): the members that depend on the caller's view, which the content
// cache, carrying no scope, never keeps, and the delivery hash and the
// attestation members of the answer, which name the record the entry
// confirms. A member the answer omits is recorded as absent.
type entryMembers struct {
	// DeliveryHash and Attestations name the record a cache delivery may
	// read: the delivery directory must hold a record with this delivery
	// hash and these attestation members.
	DeliveryHash string          `json:"delivery_hash"`
	Attestations json.RawMessage `json:"attestations,omitempty"`
	// ETag is the entity tag of the answer, sent back as the validator.
	ETag string `json:"etag,omitempty"`
	// Overrides is the overrides member of the answer.
	Overrides []string `json:"overrides,omitempty"`
	// ServedLayer is the layer member of an answer that carries a version 2
	// record, which lies outside the record; empty for a version 3 record,
	// whose layer the delivery directory keeps with the record.
	ServedLayer string `json:"served_layer,omitempty"`
	// Deprecated, ReplacedBy, and DeprecationWarning are the deprecation
	// members of the answer.
	Deprecated         bool   `json:"deprecated,omitempty"`
	ReplacedBy         string `json:"replaced_by,omitempty"`
	DeprecationWarning string `json:"deprecation_warning,omitempty"`
}

// cachedRef is the result of a resolution lookup: the content hash and the
// layer reference of the copy the reference resolved to, and the members
// the entry recorded, nil when it recorded none.
type cachedRef struct {
	hash    string
	ref     string
	members *entryMembers
}

func newResolutionCache(cacheDir string) *resolutionCache {
	r := &resolutionCache{mem: map[string]storedMark{}, sessions: map[sessionMarkKey]uint64{}, servingLayers: map[string]string{}, touchGap: markUseInterval}
	if cacheDir == "" {
		return r
	}
	r.dir = filepath.Join(cacheDir, revmark.DirName)
	db, err := openIndexDB(revmark.IndexPath(cacheDir))
	if err != nil {
		// A failed open leaves the index disabled (db nil) so the bridge still
		// runs against the registry, with its revision marks in mem.
		log.Printf("warning: podium-mcp: resolution index under %s unavailable (%v); revision marks are held in memory for this process", cacheDir, err)
		return r
	}
	r.db = db
	return r
}

// openIndexDB opens the index DB at path and creates the resolution and
// revision-mark buckets in one transaction. A short open timeout keeps a lock
// held by another process from blocking startup indefinitely.
func openIndexDB(path string) (*bolt.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	db, err := bolt.Open(path, 0o644, &bolt.Options{Timeout: 2 * time.Second})
	if err != nil {
		return nil, err
	}
	if err := db.Update(func(tx *bolt.Tx) error {
		if _, e := tx.CreateBucketIfNotExists(resolutionBucket); e != nil {
			return e
		}
		_, e := tx.CreateBucketIfNotExists(revmark.Bucket())
		return e
	}); err != nil {
		// Bucket creation fails only on an I/O error against a file bbolt
		// has just opened read-write, which no unit test can provoke.
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// Close releases the BoltDB file lock. The bridge holds the cache for its
// whole lifetime; tests close one handle before reopening the same directory.
func (r *resolutionCache) Close() error {
	if r == nil || r.db == nil {
		return nil
	}
	err := r.db.Close()
	r.db = nil
	return err
}

// resolutionKey is the lookup key of (id, version) under scope. version=""
// stands for "latest" per the §6.5 resolution cache. The scope is a fixed-width
// hexadecimal digest or a fixed word, so the "|" after it cannot occur inside
// it and two scopes never share a key.
//
// Spec: §6.5 (Resolution cache)
func resolutionKey(scope, id, pin string) string {
	if pin == "" {
		pin = "latest"
	}
	// Spec: §4.7.6 — the registry resolves a content pin whatever the case of
	// its digits, so both spellings key one cached resolution.
	k := id + "@" + version.CanonicalPin(pin)
	if scope != "" {
		k = scope + "|" + k
	}
	return k
}

// copyKey is the lookup key of version, empty for latest, of the copy of
// layerRef: <scope>|<id>@layer:<layerRef>@<version>. A layer-qualified
// reference reads it directly, and a bare reference reaches it through the
// layer its own entry records. No layer reference holds @, so the key of
// one copy never reads as the key of another.
//
// Spec: §6.5 (Resolution cache)
func copyKey(scope, id, layerRef, version string) string {
	return resolutionKey(scope, id+"@"+version2Layer+layerRef, version)
}

// version2Layer is the qualifier text of a copy key.
const version2Layer = "layer:"

func (r *resolutionCache) putEntry(key string, e resolutionEntry) {
	if r == nil || r.db == nil {
		return
	}
	body, err := json.Marshal(e)
	if err != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	_ = r.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(resolutionBucket)
		if b == nil {
			return nil
		}
		return b.Put([]byte(key), body)
	})
}

func (r *resolutionCache) getEntry(key string) (resolutionEntry, bool) {
	if r == nil || r.db == nil {
		return resolutionEntry{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var e resolutionEntry
	found := false
	_ = r.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(resolutionBucket)
		if b == nil {
			return nil
		}
		v := b.Get([]byte(key))
		if v == nil {
			return nil
		}
		found = json.Unmarshal(v, &e) == nil
		return nil
	})
	return e, found
}

// Reference returns the value a fresh `latest` answer for k in session is
// compared with: the session reference when this process accepted an answer
// for k in session, and otherwise the stored mark. A stored mark that does not
// parse is deleted, logged by its key, and reported as absent. A nil cache
// holds no reference.
//
// Spec: §6.5
func (r *resolutionCache) Reference(k revmark.Key, session string) (uint64, bool) {
	if r == nil {
		return 0, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if ref, ok := r.sessions[sessionMarkKey{mark: string(k.Encode()), session: session}]; ok {
		return ref, true
	}
	return r.readMarkLocked(k.Encode())
}

// readMarkLocked returns the stored mark for the encoded key. The caller
// holds r.mu.
func (r *resolutionCache) readMarkLocked(key []byte) (uint64, bool) {
	if r.db == nil {
		mark, ok := r.mem[string(key)]
		return mark.revision, ok
	}
	var mark uint64
	found := false
	_ = r.db.Update(func(tx *bolt.Tx) error {
		mark, found = readMark(tx.Bucket(revmark.Bucket()), key)
		return nil
	})
	return mark, found
}

// readMark reads the mark under key from b. A value that does not parse as a
// decimal within the int64 range is deleted and reported as absent; the
// warning names the key only, because the value is untrusted bytes. The bound
// is 63 bits because a mark is a count of Unix microseconds that the freshness
// check converts back to a time. A nil bucket holds no mark.
func readMark(b *bolt.Bucket, key []byte) (uint64, bool) {
	if b == nil {
		return 0, false
	}
	v := b.Get(key)
	if v == nil {
		return 0, false
	}
	mark, err := parseMark(v)
	if err != nil {
		log.Printf("warning: podium-mcp: deleting unparseable revision mark %q", key)
		_ = b.Delete(key)
		return 0, false
	}
	return mark.revision, true
}

// storedMark is one revision mark: the revision it holds and when the MCP
// server last used it, both in Unix microseconds. A use is an accepted
// `latest` answer under the mark's scope, recorded at most once per
// markUseInterval, and the use time orders the cap's evictions (§6.5).
type storedMark struct {
	revision uint64
	written  uint64
}

// encode writes m as the stored value: the revision, a space, and the write
// time, each in decimal.
func (m storedMark) encode() []byte {
	return []byte(strconv.FormatUint(m.revision, 10) + " " + strconv.FormatUint(m.written, 10))
}

// parseMark reads a stored value. A value that holds the revision alone, as
// marks written before the write time was recorded hold it, has write time 0,
// so the cap evicts it before any mark that records one. Each number is a
// decimal within the int64 range.
func parseMark(v []byte) (storedMark, error) {
	rev, written, _ := strings.Cut(string(v), " ")
	if written == "" {
		written = "0"
	}
	r, err := strconv.ParseUint(rev, 10, 63)
	if err != nil {
		return storedMark{}, err
	}
	w, err := strconv.ParseUint(written, 10, 63)
	if err != nil {
		return storedMark{}, err
	}
	return storedMark{revision: r, written: w}, nil
}

// markUseInterval is the least time between two recorded uses of one mark,
// so a mark in use costs at most one write per interval beyond the writes
// that advance it, and the recorded last use lags the real one by less.
//
// Spec: §6.5 (Revision marks)
const markUseInterval = 60 * time.Second

// useDue reports whether a use at used, in Unix microseconds, is recorded
// over the last recorded use at written: when at least gap has passed. A use
// that reads before the recorded one, after a clock step back, is not.
func useDue(written, used uint64, gap time.Duration) bool {
	return used >= written && used-written >= uint64(gap/time.Microsecond)
}

// peekMark returns the stored mark under key in b without deleting a value
// that does not parse, which reads as absent. A nil bucket holds no mark.
func peekMark(b *bolt.Bucket, key []byte) (storedMark, bool) {
	if b == nil {
		return storedMark{}, false
	}
	m, err := parseMark(b.Get(key))
	return m, err == nil
}

// touchStored records used as the last use of the mark under key in b when a
// use is due, leaving its revision unchanged. A mark that does not exist is
// not created.
//
// Spec: §6.5 (Revision marks)
func touchStored(b *bolt.Bucket, key []byte, used uint64, gap time.Duration) error {
	m, ok := peekMark(b, key)
	if !ok || !useDue(m.written, used, gap) {
		return nil
	}
	return b.Put(key, storedMark{revision: m.revision, written: used}.encode())
}

// touchMemLocked is touchStored for the in-memory marks. The caller holds
// r.mu.
func (r *resolutionCache) touchMemLocked(key string, used uint64) {
	if m, ok := r.mem[key]; ok && useDue(m.written, used, r.touchGap) {
		m.written = used
		r.mem[key] = m
	}
}

// refreshKey restarts the TTL of the resolution entry under key, as a
// revalidated delivery of a pin whose entry expires does. A missing entry is
// left alone.
//
// Spec: §6.5 (Resolution cache)
func (r *resolutionCache) refreshKey(key string, now time.Time) {
	if r == nil || r.db == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	_ = r.db.Update(func(tx *bolt.Tx) error {
		return refreshEntry(tx.Bucket(resolutionBucket), []byte(key), now)
	})
}

// refreshEntry restarts the TTL of the resolution entry under key in b. A
// missing or unreadable entry is left alone.
func refreshEntry(b *bolt.Bucket, key []byte, now time.Time) error {
	if b == nil {
		return nil
	}
	var e resolutionEntry
	v := b.Get(key)
	if v == nil || json.Unmarshal(v, &e) != nil {
		return nil
	}
	e.FetchedAt = now
	body, err := json.Marshal(e)
	if err != nil {
		// Marshal fails only for a time outside the years 0 to 9999, which
		// a clock does not read.
		return err
	}
	return b.Put(key, body)
}

// refreshLatestAndTouch restarts the (id, "latest") entry's TTL window under
// scope after a revalidated delivery, and records the delivery as a use of
// the mark k names, in one index transaction (§6.5): a revalidated delivery
// leaves the revision unchanged and still counts as a use for the cap.
//
// Spec: §6.5 (Revision marks)
func (r *resolutionCache) refreshLatestAndTouch(scope, id string, k revmark.Key, now time.Time) {
	r.refreshAndTouch(resolutionKey(scope, id, ""), k, now)
}

// refreshAndTouch restarts the TTL of the resolution entry under key after a
// revalidated delivery and records the delivery as a use of the mark k
// names, in one index transaction.
//
// Spec: §6.5 (Resolution cache, Revision marks)
func (r *resolutionCache) refreshAndTouch(key string, k revmark.Key, now time.Time) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	used := uint64(max(now.UnixMicro(), 0))
	if r.db == nil {
		r.touchMemLocked(string(k.Encode()), used)
		return
	}
	_ = r.db.Update(func(tx *bolt.Tx) error {
		return errors.Join(
			refreshEntry(tx.Bucket(resolutionBucket), []byte(key), now),
			touchStored(tx.Bucket(revmark.Bucket()), k.Encode(), used, r.touchGap),
		)
	})
}

// NoteSession records revision as the session reference for (k, session) when
// session is non-empty and holds none. It never changes an existing reference
// and never reads or writes a mark, so a revalidated cache delivery and a
// resources-mirror answer pin the session without advancing the mark.
//
// Spec: §6.5
func (r *resolutionCache) NoteSession(k revmark.Key, session string, revision uint64) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.noteSessionLocked(k, session, revision)
}

// noteSessionLocked is NoteSession for a caller that holds r.mu.
func (r *resolutionCache) noteSessionLocked(k revmark.Key, session string, revision uint64) {
	if session == "" {
		return
	}
	sk := sessionMarkKey{mark: string(k.Encode()), session: session}
	if _, ok := r.sessions[sk]; ok {
		return
	}
	if r.sessions == nil {
		r.sessions = map[sessionMarkKey]uint64{}
	}
	r.sessions[sk] = revision
}

// PutLatestAdvancing records a resolved `latest` request whose served
// artifact_revision is revision. When revision is at or above the stored mark
// for k, one transaction advances the mark to revision and writes the
// (id, "latest") → semver and (id, semver) → content_hash entries (§6.5); when
// the registry returned no version the hash is stored on the latest key
// directly so offline reads still resolve. When revision is below the mark
// (the session reference admitted the answer, or a concurrent load advanced
// the mark), the transaction writes nothing, so the index never resolves
// `latest` to an older record than the mark. Either way the session reference
// is recorded when the session holds none. With no index DB the same rule
// applies to the in-memory marks.
//
// Spec: §6.5
func (r *resolutionCache) PutLatestAdvancing(k revmark.Key, session, id, version, contentHash string, revision uint64, now time.Time) {
	// The scope is read before mu: it reads the credential, which can mean
	// a keychain read, and it touches no state mu guards. An unreadable
	// credential records no resolution and still advances the mark.
	scope, ok := r.currentScope()
	r.putLatestAdvancing(scope, ok, false, k, session, id, version, contentHash, nil, revision, now)
}

// PutLatestAdvancingIn is PutLatestAdvancing under the scope of the
// credential the registry call sent (writeScope). It records no answer
// members, so no cache delivery reads the entry it writes.
func (r *resolutionCache) PutLatestAdvancingIn(scope string, k revmark.Key, session, id, version, contentHash string, revision uint64, now time.Time) {
	r.putLatestAdvancing(scope, true, false, k, session, id, version, contentHash, nil, revision, now)
}

// putLatestIn is PutLatestAdvancingIn that also records the members of the
// answer on the entry of the reference: the bare latest key, or the copy
// key of the layer k names when qualified is set.
//
// Spec: §6.5 (Resolution cache)
func (r *resolutionCache) putLatestIn(scope string, qualified bool, k revmark.Key, session, id, version, contentHash string, members *entryMembers, revision uint64, now time.Time) {
	r.putLatestAdvancing(scope, true, qualified, k, session, id, version, contentHash, members, revision, now)
}

// putLatestAdvancing advances the mark and, when record is set, records the
// `latest` resolution entry under scope.
func (r *resolutionCache) putLatestAdvancing(scope string, record, qualified bool, k revmark.Key, session, id, version, contentHash string, members *entryMembers, revision uint64, now time.Time) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.noteSessionLocked(k, session, revision)
	key := k.Encode()
	stored := storedMark{revision: revision, written: uint64(max(now.UnixMicro(), 0))}
	if r.db == nil {
		mark, ok := r.mem[string(key)]
		if ok && revision < mark.revision {
			// The session reference admitted a lower answer: the mark keeps
			// its revision and the delivery counts as a use (§6.5).
			r.touchMemLocked(string(key), stored.written)
			return
		}
		if r.mem == nil {
			r.mem = map[string]storedMark{}
		}
		if !ok {
			capMemMarks(r.mem, k.ArtifactPrefix())
		}
		r.mem[string(key)] = stored
		return
	}
	entries, err := latestEntries(scope, id, qualified, k.Layer, version, contentHash, members, now)
	if err != nil {
		return
	}
	if !record {
		entries = nil
	}
	_ = r.db.Update(func(tx *bolt.Tx) error {
		marks := tx.Bucket(revmark.Bucket())
		res := tx.Bucket(resolutionBucket)
		if marks == nil || res == nil {
			return nil
		}
		mark, ok := readMark(marks, key)
		if ok && revision < mark {
			// The session reference admitted a lower answer: the mark keeps
			// its revision, and the delivery counts as a use in this same
			// transaction (§6.5).
			return touchStored(marks, key, stored.written, r.touchGap)
		}
		if !ok {
			if err := capMarks(marks, k.ArtifactPrefix(), r.deleteMark); err != nil {
				return err
			}
		}
		if err := marks.Put(key, stored.encode()); err != nil {
			return err
		}
		for k, body := range entries {
			if err := res.Put([]byte(k), body); err != nil {
				return err
			}
		}
		return nil
	})
}

// markScopeOf returns the credential scope of an encoded mark key, empty for
// a key in an earlier form.
func markScopeOf(encoded string) string {
	k, _ := revmark.DecodeKey([]byte(encoded))
	return k.Scope
}

// ReferenceAnyLayer returns the value a fresh version 2 `latest` answer for
// k's registry, artifact ID, and scope is compared with. A version 2 answer
// attests no layer, so it is compared with the greatest session reference
// the session holds for the artifact under the scope across every layer,
// the reserved layer included, when the session holds one, and otherwise
// with the greatest mark of the scope across every layer. A stored mark that
// does not parse is deleted and counts as absent.
//
// Spec: §6.5 (Revision marks)
func (r *resolutionCache) ReferenceAnyLayer(k revmark.Key, session string) (uint64, bool) {
	if r == nil {
		return 0, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if ref, ok := r.greatestSessionLocked(k, session); ok {
		return ref, true
	}
	var keys [][]byte
	if r.db == nil {
		for key := range r.mem {
			keys = append(keys, []byte(key))
		}
	} else {
		_ = r.db.View(func(tx *bolt.Tx) error {
			b := tx.Bucket(revmark.Bucket())
			if b == nil {
				return nil
			}
			prefix := k.ArtifactPrefix()
			c := b.Cursor()
			for key, _ := c.Seek(prefix); key != nil && bytes.HasPrefix(key, prefix); key, _ = c.Next() {
				keys = append(keys, append([]byte(nil), key...))
			}
			return nil
		})
	}
	var best uint64
	found := false
	for _, key := range keys {
		if !sameArtifactScope(key, k) {
			continue
		}
		if mark, ok := r.readMarkLocked(key); ok && (!found || mark > best) {
			best, found = mark, true
		}
	}
	return best, found
}

// greatestSessionLocked returns the greatest session reference of session
// for k's registry, artifact ID, and scope across every layer. The caller
// holds r.mu.
func (r *resolutionCache) greatestSessionLocked(k revmark.Key, session string) (uint64, bool) {
	var best uint64
	found := false
	for sk, ref := range r.sessions {
		if sk.session == session && sameArtifactScope([]byte(sk.mark), k) && (!found || ref > best) {
			best, found = ref, true
		}
	}
	return best, found
}

// sameArtifactScope reports whether encoded is a mark key of the current form
// with k's registry, artifact ID, and scope, of any layer.
func sameArtifactScope(encoded []byte, k revmark.Key) bool {
	d, ok := revmark.DecodeKey(encoded)
	return ok && d.Registry == k.Registry && d.ArtifactID == k.ArtifactID && d.Scope == k.Scope
}

// noteServingLayer records layer as the serving layer of the accepted
// version 3 `latest` answer under k's registry, artifact ID, and scope, and
// returns the layer of the previous such answer when it differs, so the
// caller logs the move between copies.
//
// Spec: §6.5 (Revision marks)
func (r *resolutionCache) noteServingLayer(k revmark.Key, layer string) (previous string, changed bool) {
	if r == nil {
		return "", false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	key := k.Registry + "\x00" + k.ArtifactID + "\x00" + k.Scope
	previous, seen := r.servingLayers[key]
	if r.servingLayers == nil {
		r.servingLayers = map[string]string{}
	}
	r.servingLayers[key] = layer
	return previous, seen && previous != layer
}

// heldMark is one mark the cap weighs: its key and when it was last used.
type heldMark struct {
	key     string
	written uint64
}

// evictionVictim returns the index of the mark the cap deletes first among
// held, the marks of one registry and artifact ID under prefix: the least
// recently used mark of an opaque credential, and when none remains the
// least recently used mark of an account. Ties go to the lower key, so the
// choice is deterministic.
//
// Spec: §6.5 (Revision marks)
func evictionVictim(held []heldMark) int {
	victim := 0
	for i, m := range held {
		mo, vo := opaqueMarkScope(markScopeOf(m.key)), opaqueMarkScope(markScopeOf(held[victim].key))
		switch {
		case mo != vo:
			if mo {
				victim = i
			}
		case m.written < held[victim].written || (m.written == held[victim].written && m.key < held[victim].key):
			victim = i
		}
	}
	return victim
}

// capMarks makes room for one more mark under prefix, the marks of one
// registry and artifact ID: while the bucket holds MaxMarksPerArtifact or more
// of them, it deletes evictionVictim through del, nil meaning the bucket's own
// Delete. A mark that does not parse counts as written at time 0. The keys are
// collected before any deletion because bbolt forbids mutating a bucket under
// a cursor walk.
//
// Spec: §6.5 (Revision marks)
func capMarks(b *bolt.Bucket, prefix []byte, del func(*bolt.Bucket, []byte) error) error {
	if del == nil {
		del = (*bolt.Bucket).Delete
	}
	var held []heldMark
	c := b.Cursor()
	for k, v := c.Seek(prefix); k != nil && bytes.HasPrefix(k, prefix); k, v = c.Next() {
		// A mark in an earlier key form is never read and does not count
		// toward the cap (§6.5).
		if _, ok := revmark.DecodeKey(k); !ok {
			continue
		}
		m, _ := parseMark(v)
		held = append(held, heldMark{key: string(k), written: m.written})
	}
	for len(held) >= revmark.MaxMarksPerArtifact {
		i := evictionVictim(held)
		if err := del(b, []byte(held[i].key)); err != nil {
			return err
		}
		held = append(held[:i], held[i+1:]...)
	}
	return nil
}

// capMemMarks is capMarks for the in-memory marks of a process that could not
// open the index DB.
//
// Spec: §6.5 (Revision marks)
func capMemMarks(mem map[string]storedMark, prefix []byte) {
	var held []heldMark
	for k, m := range mem {
		if strings.HasPrefix(k, string(prefix)) {
			held = append(held, heldMark{key: k, written: m.written})
		}
	}
	for len(held) >= revmark.MaxMarksPerArtifact {
		i := evictionVictim(held)
		delete(mem, held[i].key)
		held = append(held[:i], held[i+1:]...)
	}
}

// latestEntries returns the encoded resolution entry a `latest` resolution
// of the copy of layerRef writes, keyed by resolution key. A bare request
// records the layer on its latest entry; a qualified request's latest key
// names the layer. The entry holds the resolved version, the content hash,
// and the answer's members itself, so a `latest` write never touches the
// copy key of the resolved version, which a layer-qualified exact-version
// load records its own members on.
func latestEntries(scope, id string, qualified bool, layerRef, version, contentHash string, members *entryMembers, now time.Time) (map[string][]byte, error) {
	want := map[string]resolutionEntry{}
	latestKey := resolutionKey(scope, id, "")
	var layer *string
	if qualified {
		latestKey = copyKey(scope, id, layerRef, "")
	} else {
		layer = &layerRef
	}
	want[latestKey] = resolutionEntry{ResolvedVersion: version, ContentHash: contentHash, Layer: layer, Members: members, FetchedAt: now}
	out := make(map[string][]byte, len(want))
	for k, e := range want {
		body, err := json.Marshal(e)
		if err != nil {
			return nil, err
		}
		out[k] = body
	}
	return out, nil
}

// PutVersion records a bare pinned (id, version) → content_hash resolution
// of a version 2 answer, under the lookup scope.
func (r *resolutionCache) PutVersion(id, version, contentHash string, now time.Time) {
	if scope, ok := r.currentScope(); ok {
		r.putVersionIn(scope, id, false, revmark.ReservedLayer, version, contentHash, nil, now)
	}
}

// putVersionIn records a pinned resolution of the copy of layerRef under
// scope: on the bare key with the layer when the request named no layer,
// because the serving layer of a bare pin can change, and on the copy key
// otherwise.
//
// Spec: §6.5 (Resolution cache)
func (r *resolutionCache) putVersionIn(scope, id string, qualified bool, layerRef, version, contentHash string, members *entryMembers, now time.Time) {
	if qualified {
		r.putEntry(copyKey(scope, id, layerRef, version), resolutionEntry{ContentHash: contentHash, Members: members, FetchedAt: now})
		return
	}
	r.putEntry(resolutionKey(scope, id, version), resolutionEntry{ContentHash: contentHash, Layer: &layerRef, Members: members, FetchedAt: now})
}

// RefreshLatest bumps the (id, "latest") entry's fetch timestamp after a
// successful HEAD revalidation (§6.5 always-revalidate), restarting the TTL
// window without rewriting the entry. A no-op when no latest entry exists.
func (r *resolutionCache) RefreshLatest(id string, now time.Time) {
	if scope, ok := r.currentScope(); ok {
		r.refreshLatestIn(scope, id, now)
	}
}

// refreshLatestIn bumps the (id, "latest") entry under scope.
func (r *resolutionCache) refreshLatestIn(scope, id string, now time.Time) {
	key := resolutionKey(scope, id, "")
	e, ok := r.getEntry(key)
	if !ok {
		return
	}
	e.FetchedAt = now
	r.putEntry(key, e)
}

// Resolve returns the cached content hash for a bare (id, version), the
// reference a request that names no layer resolves.
func (r *resolutionCache) Resolve(id, version string, now time.Time, ttl time.Duration, allowStale bool) (hash string, hit bool) {
	c, hit := r.resolveCopy(id, version, "", now, ttl, allowStale)
	return c.hash, hit
}

// resolveCopy returns the cached content hash for (id, version) and the
// layer reference of the copy it belongs to, which names the copy's
// delivery directory. layerRef is the layer reference a qualified request
// names, empty for a bare request. A `latest` entry, and a bare or
// layer-qualified pin other than an exact version or a content hash, older
// than ttl is a miss unless allowStale is set: offline-only mode and the
// degraded-network fallback serve a stale entry because they cannot refresh
// it. A layer-qualified exact version or content hash is immutable and never
// expires. A bare entry that records no layer, which an earlier release
// wrote, is a miss. The members the entry recorded come back with the hit;
// a cache delivery reads none from an entry that recorded none.
//
// Spec: §6.5 (Resolution cache)
func (r *resolutionCache) resolveCopy(id, version, layerRef string, now time.Time, ttl time.Duration, allowStale bool) (c cachedRef, hit bool) {
	// §13.8: report the lookup outcome once, on the way out, but only when the
	// cache is operational so a disabled cache does not inflate the miss count.
	if r != nil && r.db != nil && r.observe != nil {
		defer func() { r.observe(hit) }()
	}
	scope, readable := r.currentScope()
	if !readable {
		return cachedRef{}, false
	}
	key, copyRef := copyKey(scope, id, layerRef, version), layerRef
	if layerRef == "" {
		key = resolutionKey(scope, id, version)
	}
	e, ok := r.getEntry(key)
	if !ok || e.ContentHash == "" {
		return cachedRef{}, false
	}
	if layerRef == "" {
		if e.Layer == nil {
			return cachedRef{}, false
		}
		copyRef = *e.Layer
	}
	expires := version == "" || layerRef == "" || !immutablePin(version)
	if expires && !allowStale && ttl > 0 && now.Sub(e.FetchedAt) > ttl {
		return cachedRef{}, false
	}
	return cachedRef{hash: e.ContentHash, ref: copyRef, members: e.Members}, true
}

// immutablePin reports whether a pin names one version of a copy for good:
// an exact version, a registry-assigned version, or a content hash or content
// digest. A range pin resolves afresh as the copy gains versions.
func immutablePin(pin string) bool {
	p, err := version.ParsePin(pin)
	return err == nil && (p.Kind == version.PinExact || p.Kind == version.PinContentHash || p.Kind == version.PinContentDigest)
}

// Len returns the number of cached resolution keys, surfaced as the §13.9
// health tool's cache size. A disabled cache reports 0.
func (r *resolutionCache) Len() int {
	if r == nil || r.db == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	_ = r.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(resolutionBucket)
		if b == nil {
			return nil
		}
		c := b.Cursor()
		for k, _ := c.First(); k != nil; k, _ = c.Next() {
			n++
		}
		return nil
	})
	return n
}

// loadArtifactFromCache reconstructs a loadArtifactResponse from the content
// cache at contentHash for the artifact idHint. Used by the offline-first /
// offline-only cache modes, the always-revalidate HEAD-revalidated hit, the 304
// path, and the degraded-network fallback. Each caller passes the result
// through deliverLoadArtifact, which re-runs the §6.6 delivery check and the
// §4.7.9 policy, so no cache mode serves an unverified record.
//
// The served document, body, delivery pair, sensitivity, version, and type
// come from the per-copy delivery files putDelivery wrote. A bucket without
// them for idHint, including one written before the delivery record or the
// version and type files existed, is a miss, and so is a per-copy directory
// whose id file names another artifact or whose layer and record version
// name another copy.
//
// membersOf returns the members of resp that the entry of the reference
// it answered keeps (§6.5 Resolution cache). The layer member is recorded
// only for a version 2 record, whose layer lies outside the record.
//
// Spec: §6.5 (Resolution cache), §7.2
func membersOf(resp loadArtifactResponse) *entryMembers {
	m := &entryMembers{
		DeliveryHash:       resp.DeliveryHash,
		ETag:               resp.ETag,
		Overrides:          resp.Overrides,
		Deprecated:         resp.Deprecated,
		ReplacedBy:         resp.ReplacedBy,
		DeprecationWarning: resp.DeprecationWarning,
	}
	if len(resp.Attestations) > 0 {
		m.Attestations = append(json.RawMessage(nil), resp.Attestations...)
	}
	if !version.FramesLayer(resp.RecordVersion) {
		m.ServedLayer = resp.Layer
	}
	return m
}

// cachedCopy reads the cached record the resolution entry c confirms: the
// record in the delivery directory of c's copy, served with the members
// the entry recorded. The lookup is a miss when the entry records no
// delivery hash, which an entry an earlier release wrote does not, and
// when the directory holds a record with another delivery hash or other
// attestation members, so a revalidation that confirmed the entry's entity
// tag delivers only the record that tag names.
//
// Spec: §6.5 (Resolution cache)
func (s *mcpServer) cachedCopy(c cachedRef, id string) (*loadArtifactResponse, error) {
	m := c.members
	if m == nil || m.DeliveryHash == "" {
		return nil, fmt.Errorf("cache miss for %s: the resolution entry records no delivery hash", c.hash)
	}
	rec, err := s.loadCopyFromCache(c.hash, c.ref, id, m.DeliveryHash, m.Attestations)
	if err != nil {
		return nil, err
	}
	rec.ETag = m.ETag
	rec.Overrides = m.Overrides
	rec.Deprecated, rec.ReplacedBy, rec.DeprecationWarning = m.Deprecated, m.ReplacedBy, m.DeprecationWarning
	if !version.FramesLayer(rec.RecordVersion) {
		rec.Layer = m.ServedLayer
	}
	return rec, nil
}

// sameJSON reports whether two raw JSON members hold the same text once
// insignificant whitespace is removed; two absent members match.
func sameJSON(a, b json.RawMessage) bool {
	if len(a) == 0 || len(b) == 0 {
		return len(a) == len(b)
	}
	var ca, cb bytes.Buffer
	if json.Compact(&ca, a) != nil || json.Compact(&cb, b) != nil {
		return false
	}
	return bytes.Equal(ca.Bytes(), cb.Bytes())
}

// loadCopyFromCache reconstructs a loadArtifactResponse from the content
// cache at contentHash for the record of the copy of layerRef and idHint
// whose delivery hash and attestation members are deliveryHash and
// attestations. Used by the offline-first / offline-only cache modes, the
// always-revalidate HEAD-revalidated hit, the 304 path, and the
// degraded-network fallback, each through cachedCopy. The record is read
// from the directory recordName names, which a writer publishes whole, and
// the files read must hold that delivery hash and those members, so a
// reader never takes a record it did not look up.
//
// Spec: §6.5 (Content cache, Resolution cache), §6.6 step 2, §4.7.10
func (s *mcpServer) loadCopyFromCache(contentHash, layerRef, idHint, deliveryHash string, attestations json.RawMessage) (*loadArtifactResponse, error) {
	bucket := filepath.Join(s.cfg.cacheDir, sanitizeHash(contentHash))
	dir := filepath.Join(bucket, "delivery", deliverySegment(layerRef, idHint), recordName(deliveryHash, attestations))
	d, err := readDeliveryFiles(dir, idHint)
	if err != nil {
		return nil, fmt.Errorf("cache miss for %s: %w", contentHash, err)
	}
	if d.DeliveryHash != deliveryHash || !sameJSON(json.RawMessage(d.Attestations), attestations) {
		return nil, fmt.Errorf("cache miss for %s: the delivery directory holds another record", contentHash)
	}
	resp := &loadArtifactResponse{
		RecordVersion:     d.RecordVersion,
		Layer:             d.Layer,
		ID:                idHint,
		ContentHash:       contentHash,
		ContentDigest:     d.ContentDigest,
		Frontmatter:       d.Frontmatter,
		ManifestBody:      d.Body,
		Sensitivity:       d.Sensitivity,
		DeliveryHash:      d.DeliveryHash,
		DeliverySignature: d.DeliverySignature,
		ArtifactRevision:  d.ArtifactRevision,
		Version:           d.Version,
		Type:              d.Type,
		Resources:         map[string]string{},
	}
	// The directory of one copy never holds the record of another: the
	// record version and the layer it holds must name the copy it was looked
	// up for.
	if copyRefOf(*resp) != layerRef {
		return nil, fmt.Errorf("cache miss for %s: the delivery record belongs to another copy", contentHash)
	}
	if d.Attestations != "" {
		resp.Attestations = json.RawMessage(d.Attestations)
	}
	// A skill's verbatim SKILL.md is bucket-level, because the authored
	// package the content hash names carries it.
	if sr, err := os.ReadFile(filepath.Join(bucket, "skill_raw")); err == nil {
		resp.SkillRaw = string(sr)
	}
	resourcesDir := filepath.Join(bucket, "resources")
	_ = filepath.Walk(resourcesDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(resourcesDir, path)
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		resp.Resources[filepath.ToSlash(rel)] = string(data)
		return nil
	})
	// §6.5 last-access accounting: a content bucket is written once
	// and only read afterward, so `podium cache prune` (mtime-based) would
	// evict a frequently-read but never-rewritten bucket. Touch the bucket on
	// every cache hit so a read counts as access.
	touchBucket(bucket)
	return resp, nil
}

// readDeliveryFiles reads the record putDelivery published in dir. Every
// file the writer writes is required, so a record that a writer is removing,
// or that a writer stopped while removing, is a miss rather than a record
// with an empty value that its delivery check would refuse. The id file must
// hold id verbatim.
//
// Spec: §6.5, §6.6, §4.7.10
func readDeliveryFiles(dir, id string) (deliveryFiles, error) {
	required := map[string]string{}
	for _, name := range recordFileNames {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return deliveryFiles{}, fmt.Errorf("delivery %s: %w", name, err)
		}
		required[name] = string(b)
	}
	if required["id"] != id {
		return deliveryFiles{}, fmt.Errorf("delivery record belongs to %q, not %q", required["id"], id)
	}
	if required["delivery_hash"] == "" {
		return deliveryFiles{}, errors.New("delivery record carries no delivery hash")
	}
	recordVersion, err := strconv.Atoi(required["record_version"])
	if err != nil || (recordVersion != version.DeliveryRecordV2 && !version.FramesLayer(recordVersion)) {
		return deliveryFiles{}, fmt.Errorf("delivery record_version %q is not 2, 3, or 4", required["record_version"])
	}
	// Spec: §6.5 — the layer file holds the layer a version 3 record
	// frames; the layer member of a version 2 answer depends on the caller
	// and is never read from the directory.
	layer, contentDigest := "", ""
	if version.FramesLayer(recordVersion) {
		layer, contentDigest = required["layer"], required["content_digest"]
		// Spec: §4.7.10, §6.5 — every version 3 record the registry serves
		// carries a content digest. A record without one was cached by a
		// build that framed version 3 with SHA-256, and its delivery check
		// would refuse it with materialize.content_hash_mismatch; a miss
		// fetches the record again instead.
		if contentDigest == "" {
			return deliveryFiles{}, fmt.Errorf("version %d delivery record carries no content digest", recordVersion)
		}
	}
	return deliveryFiles{
		RecordVersion:     recordVersion,
		Layer:             layer,
		Frontmatter:       required["frontmatter"],
		Body:              required["body"],
		DeliveryHash:      required["delivery_hash"],
		DeliverySignature: required["delivery_signature"],
		Sensitivity:       required["sensitivity"],
		ArtifactRevision:  required["artifact_revision"],
		Version:           required["version"],
		Type:              required["type"],
		Attestations:      required["attestations"],
		ContentDigest:     contentDigest,
	}, nil
}

// touchBucket updates the bucket's file mtimes to now so a cache read refreshes
// its "last access" time for prune (§6.5).
func touchBucket(bucket string) {
	now := time.Now()
	for _, name := range []string{"frontmatter", "body"} {
		_ = os.Chtimes(filepath.Join(bucket, name), now, now)
	}
}

// errOfflineCacheMiss is returned in offline-only mode when the requested
// artifact (or discovery result) is not in the local cache. §7.4 mandates a
// "structured error if cache miss" but does not name a code; the §6.10
// namespace list (auth.*, config.*, ingest.*, materialize.*, quota.*, mcp.*,
// network.*, registry.*, domain.*) has no cache.* namespace, so the code lives
// under network.* — the same namespace as network.registry_unreachable, which
// is the other degraded-network code.
var errOfflineCacheMiss = errors.New("network.offline_cache_miss: requested content not in offline cache")

// argsIDAndVersion converts a generic argument map's `id` and `version` fields
// to canonical strings.
func argsIDAndVersion(args map[string]any) (string, string) {
	id, _ := args["id"].(string)
	version, _ := args["version"].(string)
	return strings.TrimSpace(id), strings.TrimSpace(version)
}
