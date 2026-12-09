// Package revmark holds the key, path, and encoding helpers for the §6.5
// revision marks that podium-mcp keeps for `latest` loads, and the reset that
// `podium cache reset-revisions` runs against them. The marks live in the
// MCP server's resolution index DB; podium-mcp owns the bucket, and this
// package exposes no bbolt type so the storage stays an implementation detail.
//
// Spec: §6.5
package revmark

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
	bolterrors "go.etcd.io/bbolt/errors"

	"github.com/lennylabs/podium/pkg/version"
)

// DirName is the dot-prefixed directory under the cache directory that holds
// the resolution index DB. `podium cache prune` skips it.
const DirName = ".resolutions"

// indexFile is the BoltDB file inside DirName.
const indexFile = "index.db"

// bucketName is the BoltDB bucket that holds the revision marks.
const bucketName = "revisions"

// openTimeout bounds the wait for the BoltDB file lock. podium-mcp holds the
// lock for its whole lifetime, so a reset against a directory a running
// server uses fails after this interval instead of blocking.
const openTimeout = 2 * time.Second

// revisionLayout is the §7.2.1 fixed layout of artifact_revision.
const revisionLayout = "2006-01-02T15:04:05.000000Z"

// ErrIndexLocked reports that another process holds the index DB lock.
var ErrIndexLocked = errors.New("revmark: index DB is locked")

// ErrMalformedRevision reports an artifact_revision value that is not in the
// canonical §7.2.1 form.
var ErrMalformedRevision = errors.New("revmark: malformed artifact_revision")

// IndexPath returns the resolution index DB path under cacheDir.
func IndexPath(cacheDir string) string {
	return filepath.Join(cacheDir, DirName, indexFile)
}

// Bucket returns the name of the BoltDB bucket that holds the revision marks.
// It returns a fresh slice on each call so a caller cannot alter the name.
func Bucket() []byte {
	return []byte(bucketName)
}

// MaxMarksPerArtifact is the most revision marks podium-mcp keeps for one
// registry and artifact ID across every scope and layer.
//
// Spec: §6.5 (Revision marks)
const MaxMarksPerArtifact = 64

// ReservedLayer is the layer component of the key under which a podium-mcp
// release before 0.9.0 recorded a version 2 answer, which attests no layer.
// The §4.2 canonical encoding writes @ as %40 and the empty layer ID as the
// empty string, so no layer reference equals it. This release refuses a
// version 2 answer and records no mark under it, and DecodeKey refuses such
// a key, so an earlier mark is never read and the cap does not count it;
// Reset still deletes it by its artifact ID.
//
// Spec: §6.5 (Revision marks)
const ReservedLayer = "@"

// Key identifies one revision mark: a normalized registry URL, an artifact
// ID, the layer of the answers it records, and the credential scope of those
// answers. The scope names the registry, the tenant header, and the account
// of the credential a registry call sent, so one end user's accepted `latest`
// never decides another's load over a shared cache directory, and a rotation
// of the same end user's JWT keeps the mark. Layer is the §4.2 layer
// reference of the layer the record frames, so a move to an older copy of
// another layer is compared with that layer's mark.
//
// Spec: §6.5 (Revision marks)
type Key struct {
	Scope      string
	Registry   string
	ArtifactID string
	Layer      string
}

// Encode returns the stored form of k: the registry, the artifact ID, the
// layer, and the scope joined by NUL. No component contains NUL, because a
// layer reference writes a NUL byte as %00, so the split is unambiguous, and
// the marks of one registry and artifact share the prefix ArtifactPrefix
// returns. A mark that an earlier release stored holds fewer NULs: the
// registry and the artifact ID joined by one NUL, or those two and the scope
// joined by NUL. DecodeKey refuses both forms, and a key whose layer is
// ReservedLayer, so no lookup reads them and the cap does not count them, and
// Reset still matches them by their artifact ID.
func (k Key) Encode() []byte {
	out := append(k.ArtifactPrefix(), k.Layer...)
	out = append(out, 0)
	return append(out, k.Scope...)
}

// DecodeKey splits an encoded key of the current form into its components.
// It reports false for a key in an earlier form, which holds fewer than
// three NULs, and for a key under ReservedLayer, which a release before 0.9.0
// wrote for a version 2 answer.
//
// Spec: §6.5 (Revision marks)
func DecodeKey(encoded []byte) (Key, bool) {
	parts := bytes.SplitN(encoded, []byte{0}, 4)
	if len(parts) != 4 || bytes.IndexByte(parts[3], 0) >= 0 || string(parts[2]) == ReservedLayer {
		return Key{}, false
	}
	return Key{Registry: string(parts[0]), ArtifactID: string(parts[1]), Layer: string(parts[2]), Scope: string(parts[3])}, true
}

// ArtifactPrefix returns the prefix every scoped mark of k's registry and
// artifact ID carries.
func (k Key) ArtifactPrefix() []byte {
	return []byte(k.Registry + "\x00" + k.ArtifactID + "\x00")
}

// artifactIDOf returns the artifact-ID component of an encoded key, the one
// after the first NUL, and false when the key holds no separator. It reads a
// scoped key and the unscoped key of an earlier release alike.
func artifactIDOf(encoded []byte) (string, bool) {
	i := bytes.IndexByte(encoded, 0)
	if i < 0 {
		return "", false
	}
	rest := encoded[i+1:]
	if j := bytes.IndexByte(rest, 0); j >= 0 {
		rest = rest[:j]
	}
	return string(rest), true
}

// NormalizeRegistry returns the canonical form of a registry URL for a mark
// key, so equivalent spellings of one PODIUM_REGISTRY share their marks. It
// lowercases the scheme and host, drops the default port (:80 on http, :443
// on https), and removes trailing slashes. A value that does not parse as an
// absolute URL is returned trimmed.
func NormalizeRegistry(raw string) string {
	trimmed := strings.TrimSpace(raw)
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return trimmed
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	if p := u.Port(); (u.Scheme == "http" && p == "80") || (u.Scheme == "https" && p == "443") {
		u.Host = strings.TrimSuffix(u.Host, ":"+p)
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return strings.TrimRight(u.String(), "/")
}

// ParseRevision parses a served artifact_revision into Unix microseconds. It
// accepts only the canonical form version.FormatArtifactRevision writes, so
// the empty string, a decimal integer, a value with other than six fractional
// digits, a numeric zone offset, and a time before 1970 are all rejected with
// an error wrapping ErrMalformedRevision. FormatArtifactRevision of
// time.UnixMicro(int64(n)) is its inverse.
func ParseRevision(s string) (uint64, error) {
	t, err := time.Parse(revisionLayout, s)
	if err != nil {
		return 0, fmt.Errorf("%w: %q: %w", ErrMalformedRevision, s, err)
	}
	if t.UnixMicro() < 0 {
		return 0, fmt.Errorf("%w: %q is before the epoch", ErrMalformedRevision, s)
	}
	if version.FormatArtifactRevision(t) != s {
		return 0, fmt.Errorf("%w: %q is not canonical", ErrMalformedRevision, s)
	}
	return uint64(t.UnixMicro()), nil
}

// Reset deletes the revision marks under cacheDir whose artifact ID is in
// ids, or every mark when ids is empty, under every scope and registry and in
// the unscoped form an earlier release stored. found reports whether the bucket held
// at least one mark before the call, and deleted counts the marks removed.
//
// Reset creates nothing: an absent index file, an absent bucket (an index DB
// written by a podium-mcp that predates the marks holds only the resolution
// bucket), and an empty bucket all return (0, false, nil). A lock held by a
// running podium-mcp returns ErrIndexLocked.
//
// Spec: §6.5
func Reset(ctx context.Context, cacheDir string, ids []string) (deleted int, found bool, err error) {
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	path := IndexPath(cacheDir)
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, false, nil
		}
		return 0, false, fmt.Errorf("revmark: stat %s: %w", path, err)
	}
	db, err := bolt.Open(path, 0o644, &bolt.Options{Timeout: openTimeout})
	if err != nil {
		if errors.Is(err, bolterrors.ErrTimeout) {
			return 0, false, fmt.Errorf("%w: %s", ErrIndexLocked, path)
		}
		return 0, false, fmt.Errorf("revmark: open %s: %w", path, err)
	}
	defer func() { _ = db.Close() }()
	err = db.Update(func(tx *bolt.Tx) error {
		deleted, found, err = deleteMarks(tx.Bucket(Bucket()), ids)
		return err
	})
	if err != nil {
		return 0, false, fmt.Errorf("revmark: reset %s: %w", path, err)
	}
	return deleted, found, nil
}

// deleteMarks removes the keys of b that match ids, or every key when ids is
// empty. The keys are collected first because bbolt forbids mutating a bucket
// inside ForEach. A nil bucket holds no mark.
func deleteMarks(b *bolt.Bucket, ids []string) (deleted int, found bool, err error) {
	if b == nil {
		return 0, false, nil
	}
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	var victims [][]byte
	if err := b.ForEach(func(k, _ []byte) error {
		found = true
		if len(want) == 0 {
			victims = append(victims, append([]byte(nil), k...))
			return nil
		}
		if id, ok := artifactIDOf(k); ok && want[id] {
			victims = append(victims, append([]byte(nil), k...))
		}
		return nil
	}); err != nil {
		return 0, false, err
	}
	for _, k := range victims {
		if err := b.Delete(k); err != nil {
			return 0, false, err
		}
	}
	return len(victims), found, nil
}
