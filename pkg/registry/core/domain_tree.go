package core

import (
	"sort"
	"strings"

	domainpkg "github.com/lennylabs/podium/pkg/domain"
	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/store"
)

// domainTree is one caller's view of the §4.5 domain hierarchy: the candidate
// pool of each domain, the subtree set of each domain, the artifacts folding
// collapses into a domain, and which domains exist. load_domain and the
// §7.3.6 domain listing both read it, so the two decide membership and
// existence by one rule.
//
// The tree is built per request from the caller's serving rows and its merged
// DOMAIN.md records, so every set it returns holds only what the caller can
// see. Pools and subtree sets are memoized for the life of the request.
type domainTree struct {
	// visible holds the serving rows of every ID in the caller's view, every
	// version included.
	visible []store.ManifestRecord
	// byID maps each ID to the §4.7.6 latest row of its serving copy.
	byID map[string]store.ManifestRecord
	// children maps a domain path to the IDs whose canonical home it is, in
	// ascending order.
	children map[string][]string
	merged   map[string]*manifest.Domain
	resolve  func(include, exclude []string) []string
	// listed holds every domain the tree knows that §4.5.3 leaves in
	// enumeration, in ascending byte-wise order. The root is not in it.
	listed   []string
	isListed map[string]bool
	pools    map[string][]string
	holders  map[string]map[string][]string
}

// newDomainTree builds the tree over visible, the caller's serving rows, and
// merged, the caller's merged DOMAIN.md records. Import globs resolve over the
// IDs of visible through the §12 per-snapshot import cache.
func (r *Registry) newDomainTree(visible []store.ManifestRecord, merged map[string]*manifest.Domain) *domainTree {
	allIDs := manifestIDs(visible)
	t := &domainTree{
		visible:  visible,
		byID:     latestByID(visible),
		children: map[string][]string{},
		merged:   merged,
		resolve: func(include, exclude []string) []string {
			return r.resolveImports(include, exclude, allIDs)
		},
		pools:   map[string][]string{},
		holders: map[string]map[string][]string{},
	}
	for _, id := range allIDs {
		home := parentPath(id)
		t.children[home] = append(t.children[home], id)
	}
	t.isListed = listedDomainPaths(allIDs, merged)
	t.listed = make([]string, 0, len(t.isListed))
	for p := range t.isListed {
		t.listed = append(t.listed, p)
	}
	sort.Strings(t.listed)
	return t
}

// listedDomainPaths returns every domain path that §4.5.3 leaves in
// enumeration and that the caller's view establishes: the canonical home of a
// visible artifact, the path of a merged DOMAIN.md, and every ancestor of
// either. A home that lies under an unlisted folder establishes nothing, not
// even its listed ancestors, so a folder that holds only an unlisted subtree
// stays indistinguishable from a typo.
//
// Spec: §4.5.3, §4.5.5 (Unknown paths)
func listedDomainPaths(ids []string, merged map[string]*manifest.Domain) map[string]bool {
	out := map[string]bool{}
	add := func(home string) {
		if home == "" || out[home] || unlistedAt(home, merged) {
			return
		}
		for p := home; p != "" && !out[p]; p = parentPath(p) {
			out[p] = true
		}
	}
	for _, id := range ids {
		add(parentPath(id))
	}
	for p := range merged {
		add(p)
	}
	return out
}

// exists reports whether path resolves to a domain the caller can see. The
// root always exists. Any other path exists when it is listed and the caller's
// view establishes it, whatever the §4.5.5 rendering budget and the §5 bridge
// filter would leave of its load_domain response.
//
// Spec: §4.5.5 (Unknown paths), §7.3.6 (Domain listing)
func (t *domainTree) exists(path string) bool {
	return path == "" || t.isListed[path]
}

// pool returns the §4.5.5 candidate pool of path: its canonical children that
// its merged exclude: does not match, then the artifacts its merged include:
// brings in after exclude:, each ID once.
//
// Spec: §4.5.2, §4.5.5 (Candidate pool), §7.3.6 (Domain listing)
func (t *domainTree) pool(path string) []string {
	if p, ok := t.pools[path]; ok {
		return p
	}
	var include, exclude []string
	if d := t.merged[path]; d != nil {
		include, exclude = d.Include, d.Exclude
	}
	seen := map[string]bool{}
	out := []string{}
	for _, id := range t.children[path] {
		if !domainpkg.MatchAny(exclude, id) {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, id := range t.resolve(include, exclude) {
		if _, ok := t.byID[id]; ok && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	t.pools[path] = out
	return out
}

// subtreeHolders returns the subtree set of path as a map from each ID to the
// domains whose pools hold it, in ascending byte-wise order of path. The
// domains are path and every listed domain below it.
//
// Spec: §7.3.6 (Domain listing)
func (t *domainTree) subtreeHolders(path string) map[string][]string {
	if h, ok := t.holders[path]; ok {
		return h
	}
	out := map[string][]string{}
	add := func(d string) {
		for _, id := range t.pool(d) {
			out[id] = append(out[id], d)
		}
	}
	// path sorts before every path below it, and the paths below it are one
	// contiguous run of the sorted list, so the holders of each ID stay in
	// ascending order.
	add(path)
	prefix := path + "/"
	if path == "" {
		prefix = ""
	}
	for _, d := range t.listed[sort.SearchStrings(t.listed, prefix):] {
		if !strings.HasPrefix(d, prefix) {
			break
		}
		add(d)
	}
	t.holders[path] = out
	return out
}

// subtreeDomain is the domain a subtree listing gives id: the domain of its
// canonical home where that domain's pool holds it, and otherwise the first
// holder in ascending byte-wise order.
//
// Spec: §7.3.6 (Domain listing)
func subtreeDomain(id string, holders []string) string {
	home := parentPath(id)
	for _, d := range holders {
		if d == home {
			return d
		}
	}
	return holders[0]
}

// setMember is one artifact of a domain set and the subpath folding collapsed
// it from, empty for an artifact of the domain's own pool.
type setMember struct {
	id         string
	foldedFrom string
}

// childNames returns the names of the immediate subdomains of path that the
// caller's view establishes, in ascending byte-wise order: the listed domains
// one segment below path. A child whose only content is a DOMAIN.md, such as
// a domain whose artifacts all arrive through include:, is one of them, and a
// folder whose artifacts lie only under an unlisted folder is not, so the
// subdomains load_domain renders are the domains that exist (§4.5.5 Unknown
// paths) and that the §7.3.6 subtree listing names.
//
// Spec: §4.5.3, §4.5.5 (Root domain, Unknown paths), §7.3.6 (Domain listing)
func (t *domainTree) childNames(path string) []string {
	prefix := path + "/"
	if path == "" {
		prefix = ""
	}
	var out []string
	for _, d := range t.listed[sort.SearchStrings(t.listed, prefix):] {
		if !strings.HasPrefix(d, prefix) {
			break
		}
		if rest := d[len(prefix):]; rest != "" && !strings.Contains(rest, "/") {
			out = append(out, rest)
		}
	}
	return out
}

// foldedSubdomains returns the set of immediate subdomains of path that
// §4.5.5 fold_below_artifacts collapses into its leaf set. A child folds when
// the artifacts folding would surface, those foldedFrom returns under
// exclude, the merged exclude: of path, number fewer than foldBelow, and its
// subtree set holds no other artifact that exclude leaves in: an artifact
// that a DOMAIN.md of the subtree imports from outside the child would not
// surface, so a child that holds one stays a subdomain and folding hides no
// artifact of the subtree.
//
// Spec: §4.5.5 (Folding mechanics, Visibility-aware counts)
func (t *domainTree) foldedSubdomains(path string, foldBelow int, exclude []string) map[string]bool {
	out := map[string]bool{}
	if foldBelow <= 0 {
		return out
	}
	for _, name := range t.childNames(path) {
		child := joinPath(path, name)
		surfaced, hidden := 0, false
		for id := range t.subtreeHolders(child) {
			switch {
			case domainpkg.MatchAny(exclude, id):
			case inPrefix(id, child) && id != child:
				surfaced++
			default:
				hidden = true
			}
		}
		if !hidden && surfaced < foldBelow {
			out[child] = true
		}
	}
	return out
}

// foldedFrom returns the artifacts folding collapses into path from its
// subdomain sub: each artifact of sub's subtree set whose canonical home lies
// under sub and that exclude, the merged exclude: of path, does not match.
// Folding therefore surfaces no artifact under an unlisted folder that no
// listed domain of sub's subtree imports, and none that sub's own enumeration
// leaves out. Each member carries its home's subpath relative to path.
//
// Spec: §4.5.5 (Folding mechanics), §7.3.6 (Domain listing)
func (t *domainTree) foldedFrom(path, sub string, exclude []string) []setMember {
	holders := t.subtreeHolders(sub)
	ids := make([]string, 0, len(holders))
	for id := range holders {
		if inPrefix(id, sub) && id != sub && !domainpkg.MatchAny(exclude, id) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	out := make([]setMember, 0, len(ids))
	for _, id := range ids {
		out = append(out, setMember{id: id, foldedFrom: stripPrefix(parentPath(id), path)})
	}
	return out
}

// directSet returns the direct set of path under knobs: its pool, then the
// artifacts folding collapses into it from each folded subdomain in ascending
// order of path, each ID once. An ID of the pool carries no folded_from.
//
// Spec: §7.3.6 (Domain listing), §4.5.5
func (t *domainTree) directSet(path string, knobs domainKnobs) []setMember {
	seen := map[string]bool{}
	out := []setMember{}
	for _, id := range t.pool(path) {
		seen[id] = true
		out = append(out, setMember{id: id})
	}
	folded := t.foldedSubdomains(path, knobs.foldBelow, knobs.exclude)
	subs := make([]string, 0, len(folded))
	for s := range folded {
		subs = append(subs, s)
	}
	sort.Strings(subs)
	for _, sub := range subs {
		for _, m := range t.foldedFrom(path, sub, knobs.exclude) {
			if !seen[m.id] {
				seen[m.id] = true
				out = append(out, m)
			}
		}
	}
	return out
}
