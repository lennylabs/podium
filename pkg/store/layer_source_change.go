package store

import (
	"database/sql"
	"net/url"
	"strings"
)

// sourceRule names the comparison a write of a live layer row applies to
// decide whether it changes the layer's source, which empties the layer's
// last ingested reference and clears its ingest claim in the same write.
type sourceRule int

const (
	// sourceRuleUpdate is the rule of an update: a git layer whose stored
	// ref the write changes. An update never changes the remote, only its
	// credential, so it compares no repo.
	sourceRuleUpdate sourceRule = iota
	// sourceRuleStart is the rule of a registry start's write of a layer it
	// finds registered: a ref or a repo that differs from the stored one,
	// the repo compared without its credential.
	sourceRuleStart
)

// layerIngestClear is the assignment a write of a live row appends to its
// update arm when it changes the layer's source. It empties
// last_ingested_ref and clears the ingest claim, as an unregister clears it,
// and it leaves last_ingested_at as stored. A cycle in flight then fails its
// next claim check, so its record write cannot put back a reference of the
// earlier source, and the next cycle makes no force-push comparison.
//
// Spec: §7.3.1 (Patch semantics on the update body, Declared layers, Removed artifacts)
const layerIngestClear = `,
			last_ingested_ref = '',
			ingest_claim = NULL`

// layerClaimClear is the assignment the registration write appends to its
// update arm: a register under the ID of a stored layer clears the layer's
// claim, so a cycle of the earlier registration stores and records nothing
// on the new one.
//
// Spec: §7.3.1 (Removed artifacts)
const layerClaimClear = `,
			ingest_claim = NULL`

// sourceChanged reports whether a write of next over held, both carrying the
// registered repo in Repo, changes the layer's source under rule.
//
// Spec: §7.3.1 (Patch semantics on the update body, Declared layers)
func sourceChanged(held, next LayerConfig, rule sourceRule) bool {
	if rule == sourceRuleUpdate {
		return held.SourceType == "git" && held.Ref != next.Ref
	}
	return held.Ref != next.Ref || repoComparisonForm(held.Repo) != repoComparisonForm(next.Repo)
}

// UpdateEmptiesIngestedRef reports whether an update write of next over the
// row read reads as, at the revision read carries, empties the layer's
// last_ingested_ref. The write applies only to that revision, so the rule
// evaluated on read is the one the store evaluates on the held row, and a
// caller reports the effect of a write it made without reading the row back.
//
// Spec: §7.3.1 (Patch semantics on the update body)
func UpdateEmptiesIngestedRef(read, next LayerConfig) bool {
	return sourceChanged(read, next, sourceRuleUpdate)
}

// repoComparisonForm returns the form of a registered repo the start's
// source comparison reads: the registered bytes with the userinfo and the
// '@' that ends it removed, where the value parses as a URL with a non-empty
// scheme and userinfo, and the whole value otherwise. A start that changes
// only the declared repository credential therefore keeps the reference, so a
// token injected afresh at each start does not skip the force-push
// comparison of the next cycle.
//
// The cut follows url.Parse rather than repourl.Split, which also refuses an
// http or https value with '@' after its authority: such a value still parses
// with userinfo, and the comparison removes it.
//
// Spec: §7.3.1 (Declared layers)
func repoComparisonForm(registered string) string {
	u, err := url.Parse(registered)
	if err != nil || u.Scheme == "" || u.User == nil {
		return registered
	}
	// url.Parse sets User only for a value whose scheme is followed by "//",
	// and a scheme holds no '/', so the first "//" opens the authority. It
	// reads the authority up to the first '/', '?', or '#', and the userinfo
	// up to the last '@' in it.
	head := strings.Index(registered, "//") + len("//")
	authority := registered[head:]
	if i := strings.IndexAny(authority, "/?#"); i >= 0 {
		authority = authority[:i]
	}
	at := strings.LastIndex(authority, "@")
	return registered[:head] + registered[head+at+1:]
}

// liveWriteClears reports whether a SQL store's write of cfg over the live
// row whose source columns held and userinfo carry changes the layer's source
// under rule. Both sides are compared in their registered form: the stored
// row through the read rule, and cfg through the write rule, so a row an
// earlier release stored with its credential in the repo column compares as
// the registration it reads back as.
//
// Spec: §7.3.1 (Patch semantics on the update body, Declared layers, Repository credentials)
func liveWriteClears(held LayerConfig, userinfo sql.NullString, cfg LayerConfig, rule sourceRule) (bool, error) {
	next, err := registeredLayerRepo(cfg)
	if err != nil {
		return false, err
	}
	held.Repo = recombineLayerRepo(held.Repo, userinfo)
	cfg.Repo = next
	return sourceChanged(held, cfg, rule), nil
}
