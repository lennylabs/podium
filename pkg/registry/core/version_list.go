package core

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/version"
)

// Page sizes and the query bound of the §7.3.6 version list.
const (
	VersionListDefaultLimit = 50
	VersionListMaxLimit     = 200
	VersionListMaxQuery     = 200
)

// VersionListQuery is a validated §7.3.6 version list request. Limit zero is
// the default page size.
type VersionListQuery struct {
	ArtifactID string
	// Layer names the layer whose copy the request lists, and the empty
	// string lists the copy of the caller's serving layer.
	Layer  string
	Query  string
	Limit  int
	Cursor string
}

// VersionEntry is one element of the version list's versions member.
type VersionEntry struct {
	Version    string `json:"version"`
	IngestedAt string `json:"ingested_at"`
	// Deprecated is true when a load of the version carries deprecated true,
	// and omitted otherwise.
	Deprecated bool `json:"deprecated,omitempty"`
	// AttestationOutcome is the §7.2 member a load of the version carries,
	// nil for not_evaluated.
	AttestationOutcome *ServedOutcome `json:"attestation_outcome,omitempty"`
}

// VersionList is the GET /v1/artifact_versions response.
//
// Spec: §7.3.6 (Version list)
type VersionList struct {
	ID string `json:"id"`
	// Layer is the layer whose copy the response lists, omitted for a copy an
	// earlier release stored with no layer.
	Layer        string         `json:"layer,omitempty"`
	Latest       string         `json:"latest"`
	VersionCount int            `json:"version_count"`
	Versions     []VersionEntry `json:"versions"`
	NextCursor   *string        `json:"next_cursor"`
}

// versionCursor is the opaque next_cursor of the version list: the request
// values it was issued for and the position of the last version it held. The
// position is the ingest time and the version rather than an offset, so a
// version ingested between two requests, which sorts ahead of the position,
// moves no later page. At is a pointer so a cursor without a time is told
// apart from the zero time of a row written with none, which a cursor
// issued after such a row carries.
type versionCursor struct {
	ID      string     `json:"id"`
	Layer   string     `json:"l,omitempty"`
	Query   string     `json:"q,omitempty"`
	At      *time.Time `json:"t"`
	Version string     `json:"v"`
}

// versionPosition is one version's place in the list order.
type versionPosition struct {
	at      time.Time
	version string
}

// before reports whether a lists before b: the later ingest time first, and
// for one ingest time the higher semver precedence first, which is the order
// in which §4.7.6 selects latest.
func (a versionPosition) before(b versionPosition) bool {
	if !a.at.Equal(b.at) {
		return a.at.After(b.at)
	}
	return version.ComparePrecedence(a.version, b.version) > 0
}

func positionOf(m store.ManifestRecord) versionPosition {
	return versionPosition{at: m.IngestedAt, version: m.Version}
}

// checkVersionListQuery refuses a request whose parameters are outside their
// values. It reads nothing, so a refused request is refused whatever the
// caller's view holds. It returns the position the cursor names, nil when the
// request carries none.
//
// Spec: §7.3.6 (Version list)
func checkVersionListQuery(q VersionListQuery) (*versionPosition, error) {
	if q.ArtifactID == "" || strings.Contains(q.ArtifactID, "@") {
		return nil, fmt.Errorf("%w: id must be a canonical artifact ID without @", ErrInvalidArgument)
	}
	if utf8.RuneCountInString(q.Query) > VersionListMaxQuery {
		return nil, fmt.Errorf("%w: query must be at most %d characters", ErrInvalidArgument, VersionListMaxQuery)
	}
	if q.Limit < 0 || q.Limit > VersionListMaxLimit {
		return nil, fmt.Errorf("%w: limit must be an integer from 1 to %d", ErrInvalidArgument, VersionListMaxLimit)
	}
	if q.Cursor == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(q.Cursor)
	var c versionCursor
	// Spec: §7.3.6 (Version list) — a cursor that does not carry a position,
	// the last version's ingest time and version, does not parse.
	if err != nil || json.Unmarshal(raw, &c) != nil || c.ID == "" || c.Version == "" || c.At == nil {
		return nil, fmt.Errorf("%w: cursor is not a next_cursor value", ErrInvalidArgument)
	}
	if c.ID != q.ArtifactID || c.Layer != q.Layer || c.Query != q.Query {
		return nil, fmt.Errorf("%w: cursor was issued for another id, layer, or query", ErrInvalidArgument)
	}
	return &versionPosition{at: *c.At, version: c.Version}, nil
}

// ArtifactVersions lists the versions of one copy of an artifact: the copy of
// the named layer, or of the caller's serving layer when the request names
// none. It resolves the copy as a load resolves it, from the caller's servable
// rows under its read scope, so the list holds no soft-deleted or retired
// row, and latest is the version a load naming no version and no session
// serves. It loads nothing: it counts no use, records no event, is charged to
// no quota, and neither reads nor records a session pin. Every case in which
// the caller sees no copy is answered with one not-found error.
//
// Spec: §7.3.6 (Version list), §4.6 (Same-ID copies, Layer-qualified reads),
// §4.7.6, §6.3.1
func (r *Registry) ArtifactVersions(ctx context.Context, id layer.Identity, q VersionListQuery) (*VersionList, error) {
	after, err := checkVersionListQuery(q)
	if err != nil {
		return nil, err
	}
	copies, err := r.loadCopies(ctx, id, q.ArtifactID, LoadArtifactOptions{Layer: q.Layer})
	if err != nil {
		return nil, err
	}
	if len(copies.ids) == 0 {
		// Spec: §7.3.6, §4.6 (What a caller learns about other layers) — a
		// hidden, missing, soft-deleted, or empty layer, a hidden ID, and
		// an ID outside the read scope give this one answer.
		return nil, fmt.Errorf("%w: artifact %s", ErrNotFound, q.ArtifactID)
	}
	serving := copies.copies[q.ArtifactID][0]
	matched := make([]store.ManifestRecord, 0, len(serving.rows))
	for _, m := range serving.rows {
		if strings.Contains(m.Version, q.Query) {
			matched = append(matched, m)
		}
	}
	sort.Slice(matched, func(i, j int) bool { return positionOf(matched[i]).before(positionOf(matched[j])) })
	page, next := versionPage(matched, after, q)
	out := &VersionList{
		ID:           q.ArtifactID,
		Layer:        serving.layer,
		Latest:       pickLatest(serving.rows).Version,
		VersionCount: len(matched),
		Versions:     make([]VersionEntry, 0, len(page)),
		NextCursor:   next,
	}
	outcomes := r.outcomeReader(r.TenantFor(ctx))
	for _, m := range page {
		so, err := outcomes.served(ctx, m)
		if err != nil {
			return nil, err
		}
		out.Versions = append(out.Versions, VersionEntry{
			Version:            m.Version,
			IngestedAt:         version.FormatArtifactRevision(m.IngestedAt),
			Deprecated:         servedDeprecated(m),
			AttestationOutcome: so,
		})
	}
	return out, nil
}

// versionPage returns the page of rows, which are in list order, that starts
// after the position after names, and the cursor of the page that follows it,
// nil when no version remains.
func versionPage(rows []store.ManifestRecord, after *versionPosition, q VersionListQuery) ([]store.ManifestRecord, *string) {
	start := 0
	if after != nil {
		start = sort.Search(len(rows), func(i int) bool { return after.before(positionOf(rows[i])) })
	}
	limit := q.Limit
	if limit == 0 {
		limit = VersionListDefaultLimit
	}
	end := min(start+limit, len(rows))
	if end >= len(rows) {
		return rows[start:], nil
	}
	last := rows[end-1]
	// A struct of strings and a time always marshals.
	at := last.IngestedAt
	raw, _ := json.Marshal(versionCursor{ID: q.ArtifactID, Layer: q.Layer, Query: q.Query, At: &at, Version: last.Version})
	next := base64.RawURLEncoding.EncodeToString(raw)
	return rows[start:end], &next
}

// servedDeprecated returns the deprecated member a load of m carries. A load
// serves the value that admission resolves from the row's bytes, which for a
// skill row that an earlier release stored can differ from the stored flag
// that resolution reads, and the stored flag for a row whose bytes do not
// resolve. It reads the bytes alone, so it needs no object read.
//
// Spec: §7.3.6 (Version list), §7.2 (Deprecation members), §13.4
func servedDeprecated(m store.ManifestRecord) bool {
	if a := admittedArtifact(m); a != nil {
		return a.Deprecated
	}
	return m.Deprecated
}
