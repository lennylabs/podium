package core

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/version"
)

// Page sizes and the longest query text of the §7.3.6 domain listing.
const (
	DomainListingDefaultLimit = 50
	DomainListingMaxLimit     = 200
	DomainListingMaxQuery     = 200
)

// The §7.3.6 domain listing's sort keys.
const (
	ListingSortID          = "id"
	ListingSortDomain      = "domain"
	ListingSortType        = "type"
	ListingSortVersion     = "version"
	ListingSortLoads       = "loads"
	ListingSortDescription = "description"
)

// DomainListingQuery holds the §7.3.6 domain listing's parameters. Path is
// the domain path, empty for the root. IncludeSubdomains selects the subtree
// set over the direct set. Query, Sort, Order, and Cursor are the raw
// parameters, empty for absent. Limit is the page size, 0 for the default.
// Retention is the configured PODIUM_USAGE_RETENTION_DAYS, which bounds the
// §8.7 window the loads key reads.
type DomainListingQuery struct {
	Path              string
	IncludeSubdomains bool
	Query             string
	Sort              string
	Order             string
	Limit             int
	Cursor            string
	Retention         int
}

// DomainListingEntry is one artifact of a §7.3.6 domain listing.
type DomainListingEntry struct {
	ID                 string         `json:"id"`
	Name               string         `json:"name,omitempty"`
	Type               string         `json:"type"`
	Version            string         `json:"version"`
	Layer              string         `json:"layer,omitempty"`
	Description        string         `json:"description"`
	Tags               []string       `json:"tags"`
	Domain             string         `json:"domain"`
	Featured           bool           `json:"featured,omitempty"`
	FoldedFrom         string         `json:"folded_from,omitempty"`
	Deprecated         bool           `json:"deprecated,omitempty"`
	AttestationOutcome *ServedOutcome `json:"attestation_outcome,omitempty"`
}

// DomainListing is the GET /v1/domain_artifacts response.
//
// Spec: §7.3.6 (Domain listing)
type DomainListing struct {
	Path              string               `json:"path"`
	IncludeSubdomains bool                 `json:"include_subdomains"`
	DirectCount       int                  `json:"direct_count"`
	SubtreeCount      int                  `json:"subtree_count"`
	Matched           int                  `json:"matched"`
	Artifacts         []DomainListingEntry `json:"artifacts"`
	NextCursor        *string              `json:"next_cursor"`
}

// listingKey is what orders one artifact of the listing: the value of the
// sort key, as text or, for loads, as a count, and the ID that breaks a tie.
type listingKey struct {
	text  string
	count int64
	id    string
}

// listingCursor is the opaque next_cursor: the parameters the list depends
// on and the last artifact's key. A position from one set, query, or order
// names no position in another, so every one of them is recorded and checked.
type listingCursor struct {
	Path    string `json:"p"`
	Subtree bool   `json:"s,omitempty"`
	Query   string `json:"q,omitempty"`
	Sort    string `json:"o"`
	Desc    bool   `json:"d,omitempty"`
	Text    string `json:"t,omitempty"`
	Count   int64  `json:"n,omitempty"`
	ID      string `json:"id"`
}

// listingPage is a validated query, order, limit, and optional position.
type listingPage struct {
	query string
	sort  string
	desc  bool
	limit int
	after *listingKey
}

// parseListingPage validates every parameter of q before anything resolves,
// so a refused request is refused whatever the caller's view holds.
//
// Spec: §7.3.6 (Domain listing), §6.10
func parseListingPage(q DomainListingQuery) (listingPage, error) {
	if utf8.RuneCountInString(q.Query) > DomainListingMaxQuery {
		return listingPage{}, fmt.Errorf("%w: query must be at most %d characters", ErrInvalidArgument, DomainListingMaxQuery)
	}
	p := listingPage{query: q.Query, sort: q.Sort, limit: q.Limit}
	switch q.Sort {
	case "":
		p.sort = ListingSortID
	case ListingSortID, ListingSortDomain, ListingSortType, ListingSortVersion, ListingSortLoads, ListingSortDescription:
	default:
		return listingPage{}, fmt.Errorf("%w: sort must be id, domain, type, version, loads, or description, got %q", ErrInvalidArgument, q.Sort)
	}
	switch q.Order {
	case "", UsageOrderAsc:
	case UsageOrderDesc:
		p.desc = true
	default:
		return listingPage{}, fmt.Errorf("%w: order must be asc or desc, got %q", ErrInvalidArgument, q.Order)
	}
	if p.limit == 0 {
		p.limit = DomainListingDefaultLimit
	}
	if p.limit < 1 || p.limit > DomainListingMaxLimit {
		return listingPage{}, fmt.Errorf("%w: limit must be an integer from 1 to %d", ErrInvalidArgument, DomainListingMaxLimit)
	}
	if q.Cursor == "" {
		return p, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(q.Cursor)
	var c listingCursor
	if err != nil || json.Unmarshal(raw, &c) != nil || c.ID == "" {
		return listingPage{}, fmt.Errorf("%w: cursor is not a next_cursor value", ErrInvalidArgument)
	}
	if c.Path != q.Path || c.Subtree != q.IncludeSubdomains || c.Query != q.Query || c.Sort != p.sort || c.Desc != p.desc {
		return listingPage{}, fmt.Errorf("%w: cursor was issued for other parameters", ErrInvalidArgument)
	}
	p.after = &listingKey{text: c.Text, count: c.Count, id: c.ID}
	return p, nil
}

// before reports whether a sorts before b: by the sort key in the page's
// direction, then by ID in ascending byte-wise order in either direction.
//
// Spec: §7.3.6 (Domain listing)
func (p listingPage) before(a, b listingKey) bool {
	var c int
	switch p.sort {
	case ListingSortID:
		c = strings.Compare(a.id, b.id)
	case ListingSortLoads:
		c = compareCounts(a.count, b.count)
	case ListingSortVersion:
		c = compareVersions(a.text, b.text)
	default:
		c = strings.Compare(a.text, b.text)
	}
	if c != 0 {
		return (c < 0) != p.desc
	}
	return a.id < b.id
}

func compareCounts(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// compareVersions orders two versions by semver precedence, the order that
// breaks an ingest-time tie when §4.7.6 selects latest. A version that does
// not parse as semver, which only a row an earlier release stored can carry,
// compares below every version that does, and two such versions compare byte
// for byte, so the order is total and a cursor lists each artifact or
// version once. The domain listing's version key and the version list's tie
// order both read it.
//
// Spec: §7.3.6 (Domain listing, Version list), §4.7.6
func compareVersions(a, b string) int {
	if c, ok := version.CompareExact(a, b); ok {
		return c
	}
	aok, bok := version.IsExact(a), version.IsExact(b)
	switch {
	case aok:
		return 1
	case bok:
		return -1
	}
	return strings.Compare(a, b)
}

// matches reports whether m's ID or name contains the page's query, or one of
// its tags does, compared without regard to case.
func (p listingPage) matches(m store.ManifestRecord) bool {
	if p.query == "" {
		return true
	}
	needle := strings.ToLower(p.query)
	if strings.Contains(strings.ToLower(m.ArtifactID), needle) || strings.Contains(strings.ToLower(m.Name), needle) {
		return true
	}
	for _, tag := range m.Tags {
		if strings.Contains(strings.ToLower(tag), needle) {
			return true
		}
	}
	return false
}

// cursor returns the next_cursor value for the artifact k under q.
func (p listingPage) cursor(q DomainListingQuery, k listingKey) string {
	raw, _ := json.Marshal(listingCursor{ // strings, a count, and two bools always marshal
		Path: q.Path, Subtree: q.IncludeSubdomains, Query: q.Query, Sort: p.sort, Desc: p.desc,
		Text: k.text, Count: k.count, ID: k.id,
	})
	return base64.RawURLEncoding.EncodeToString(raw)
}

// listingRow is one artifact of the listed set before it is paged.
type listingRow struct {
	m      store.ManifestRecord
	member setMember
	domain string
	key    listingKey
}

// DomainListing lists the artifacts of the domain at q.Path that the caller
// can see: the direct set, or under q.IncludeSubdomains the subtree set, each
// ID once as the latest version of the caller's serving copy, filtered by
// q.Query, ordered, and paged. It reads the caller's view under its read
// scopes alone, applies no §5 bridge filter, records no §8.1 event, counts no
// §8.7 use, takes no §4.7.8 quota, and reads or records no session pin.
//
// Spec: §7.3.6 (Domain listing), §4.5.5, §4.6 (Same-ID copies), §6.3.1
func (r *Registry) DomainListing(ctx context.Context, id layer.Identity, q DomainListingQuery) (*DomainListing, error) {
	page, err := parseListingPage(q)
	if err != nil {
		return nil, err
	}
	visible, err := r.visibleManifests(ctx, id)
	if err != nil {
		return nil, err
	}
	merged, err := r.mergedDomains(ctx, id)
	if err != nil {
		return nil, err
	}
	tree := r.newDomainTree(visible, merged)
	if !tree.exists(q.Path) {
		return nil, fmt.Errorf("%w: %s", ErrDomainNotFound, q.Path)
	}
	knobs := resolveKnobs(LoadDomainOptions{}, merged[q.Path], r.discoveryDefaults, r.allowPerDomainOverrides)
	direct := tree.directSet(q.Path, knobs)
	holders := tree.subtreeHolders(q.Path)
	out := &DomainListing{
		Path:              q.Path,
		IncludeSubdomains: q.IncludeSubdomains,
		DirectCount:       len(direct),
		SubtreeCount:      len(holders),
	}
	rows := listedRows(tree, q, direct, holders, page)
	out.Matched = len(rows)
	if err := r.keyRows(ctx, id, q, page, tree, rows); err != nil {
		return nil, err
	}
	sort.Slice(rows, func(i, j int) bool { return page.before(rows[i].key, rows[j].key) })
	selected, next := page.slice(q, rows)
	out.NextCursor = next
	out.Artifacts, err = r.listingEntries(ctx, selected, merged)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// listedRows returns the artifacts of the set q selects that match the
// page's query, each carrying the domain its element names.
func listedRows(tree *domainTree, q DomainListingQuery, direct []setMember, holders map[string][]string, page listingPage) []listingRow {
	var rows []listingRow
	add := func(member setMember, domain string) {
		m := tree.byID[member.id]
		if page.matches(m) {
			rows = append(rows, listingRow{m: m, member: member, domain: domain})
		}
	}
	if !q.IncludeSubdomains {
		for _, member := range direct {
			add(member, q.Path)
		}
		return rows
	}
	for artifactID, hs := range holders {
		add(setMember{id: artifactID}, subtreeDomain(artifactID, hs))
	}
	return rows
}

// keyRows sets each row's sort key. The loads key reads the §8.7 loads count
// of the row's ID over the default window, summed across the caller's
// effective layers under its read scopes, which is the figure the usage
// report gives the artifact when the request names no window, no layer, and
// no copy_layer. The usage store is read only when the list sorts by loads.
//
// Spec: §7.3.6 (Domain listing), §8.7
func (r *Registry) keyRows(ctx context.Context, id layer.Identity, q DomainListingQuery, page listingPage, tree *domainTree, rows []listingRow) error {
	var loads map[string]int64
	if page.sort == ListingSortLoads {
		var err error
		if loads, err = r.listingLoads(ctx, id, q.Retention, tree, rows); err != nil {
			return err
		}
	}
	for i := range rows {
		k := listingKey{id: rows[i].m.ArtifactID}
		switch page.sort {
		case ListingSortDomain:
			k.text = rows[i].domain
		case ListingSortType:
			k.text = rows[i].m.Type
		case ListingSortVersion:
			k.text = rows[i].m.Version
		case ListingSortDescription:
			k.text = rows[i].m.Description
		case ListingSortLoads:
			k.count = loads[k.id]
		}
		rows[i].key = k
	}
	return nil
}

// listingLoads returns the §8.7 loads count of each row's ID that the usage
// report gives it when the request names no window, layer, or copy_layer.
func (r *Registry) listingLoads(ctx context.Context, id layer.Identity, retention int, tree *domainTree, rows []listingRow) (map[string]int64, error) {
	w, err := resolveUsageWindow(r.usageNow(), UsageQuery{Retention: retention})
	if err != nil {
		return nil, err
	}
	layers := r.usageLayers(ctx, id, dedupeLatest(tree.visible))
	served := make([]store.ManifestRecord, len(rows))
	for i, row := range rows {
		served[i] = row.m
	}
	src := newUsageSums(r.store, r.TenantFor(ctx), w, layers, layer.ParseScopes(id.Scopes))
	totals, err := artifactTotals(ctx, src, served)
	if err != nil {
		return nil, err
	}
	out := make(map[string]int64, len(totals))
	for artifactID, acc := range totals {
		out[artifactID] = acc.totals.Loads
	}
	return out, nil
}

// slice returns the page of rows, which are in the page's order, and the
// cursor of the page after it, or nil when none remains.
func (p listingPage) slice(q DomainListingQuery, rows []listingRow) ([]listingRow, *string) {
	start := 0
	if p.after != nil {
		start = sort.Search(len(rows), func(i int) bool { return p.before(*p.after, rows[i].key) })
	}
	end := min(start+p.limit, len(rows))
	if end >= len(rows) {
		return rows[start:], nil
	}
	next := p.cursor(q, rows[end-1].key)
	return rows[start:end], &next
}

// listingEntries renders the page's rows. featured reads the merged
// discovery.featured list of the element's domain, which a tenant that sets
// discovery.allow_per_domain_overrides: false disables. deprecated is the
// member a load of the version carries, and attestation_outcome the outcome
// the registry serves for the version.
//
// Spec: §7.3.6 (Domain listing), §4.5.4, §4.5.5, §7.2, §4.7.11 (Served outcome)
func (r *Registry) listingEntries(ctx context.Context, rows []listingRow, merged map[string]*manifest.Domain) ([]DomainListingEntry, error) {
	outcomes := r.outcomeReader(r.TenantFor(ctx))
	out := make([]DomainListingEntry, 0, len(rows))
	for _, row := range rows {
		m := row.m
		so, err := outcomes.served(ctx, m)
		if err != nil {
			return nil, err
		}
		tags := append([]string{}, m.Tags...)
		out = append(out, DomainListingEntry{
			ID:                 m.ArtifactID,
			Name:               m.Name,
			Type:               m.Type,
			Version:            m.Version,
			Layer:              m.Layer,
			Description:        m.Description,
			Tags:               tags,
			Domain:             row.domain,
			Featured:           r.allowPerDomainOverrides && featuredIn(merged[row.domain], m.ArtifactID),
			FoldedFrom:         row.member.foldedFrom,
			Deprecated:         servedDeprecated(m),
			AttestationOutcome: so,
		})
	}
	return out, nil
}

// featuredIn reports whether the merged discovery.featured list of d names
// artifactID.
func featuredIn(d *manifest.Domain, artifactID string) bool {
	if d == nil || d.Discovery == nil {
		return false
	}
	for _, f := range d.Discovery.Featured {
		if f == artifactID {
			return true
		}
	}
	return false
}

// servedDeprecated reports the deprecated member a load of m carries: the
// flag that §4.3.4 resolves from the row's stored manifest and SKILL.md, or
// the stored flag of a row whose bytes resolve to nothing, which admission
// serves with its stored values. The domain listing and the version list
// both mark a version with it.
//
// Spec: §7.2 (Deprecation members), §7.3.6 (Domain listing, Version list),
// §4.3.4, §13.4
func servedDeprecated(m store.ManifestRecord) bool {
	if a := admittedArtifact(m); a != nil {
		return a.Deprecated
	}
	return m.Deprecated
}
