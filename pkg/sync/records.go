package sync

import (
	"fmt"

	"github.com/lennylabs/podium/pkg/adapter"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/manifest"
)

// Record is one source-neutral artifact ready for a HarnessAdapter or a §7.8
// marketplace emitter. It is the exported projection of the internal
// materialRecord: the marketplace render (Render) reads the same effective view
// as a workspace sync by calling FetchRecords, so a published marketplace
// reflects the publishing identity's effective view (§4.6) exactly as a
// workspace sync would. The fields mirror the adapter.Source inputs an emitter
// consumes.
type Record struct {
	// ID is the canonical artifact path under the registry root.
	ID string
	// LayerID is the layer the artifact resolved from.
	LayerID string
	// Artifact is the parsed manifest. It is nil when the served frontmatter
	// did not parse, so callers that gate on the §4.3 fields guard for nil.
	Artifact *manifest.Artifact
	// ArtifactBytes is the verbatim ARTIFACT.md frontmatter (and body, for a
	// non-skill type) the adapter or emitter renders from.
	ArtifactBytes []byte
	// SkillBytes is the verbatim SKILL.md (frontmatter+body) for a skill,
	// empty otherwise.
	SkillBytes []byte
	// Resources are bundled non-manifest files keyed by relative path inside
	// the artifact directory.
	Resources map[string][]byte
	// ContentHash is the registry's authoritative §6.6 content hash for a
	// server-source record, empty for a filesystem source.
	ContentHash string
}

// Select returns the records the scope filter selects, applying the §7.5.1
// include, exclude, and type globs over the canonical artifact IDs. An empty
// filter selects every record (ScopeFilter.IsEmpty). It is the Record-typed form
// of the internal filterMaterial used by Run, so the marketplace render
// intersects a plugin's scope filter with the effective view through the same
// glob semantics `podium sync` applies to a target scope.
func (f ScopeFilter) Select(records []Record) []Record {
	if f.IsEmpty() {
		return records
	}
	out := make([]Record, 0, len(records))
	for _, rec := range records {
		if len(f.Include) > 0 && !includesRecord(f.Include, rec.ID, rec.LayerID) {
			continue
		}
		if matchesAny(rec.ID, f.Exclude) {
			continue
		}
		if len(f.Types) > 0 {
			ty := ""
			if rec.Artifact != nil {
				ty = string(rec.Artifact.Type)
			}
			if !containsType(f.Types, ty) {
				continue
			}
		}
		out = append(out, rec)
	}
	return out
}

// FetchRecords resolves the caller's effective view from the registry source in
// opts and returns the source-neutral records, dispatching on the §7.5.2 source
// rule: an http(s):// RegistryPath reads the effective view over HTTP with
// opts.Token, every other value reads the local filesystem registry. The
// marketplace render and the workspace materialization both read the same view
// through it, so the two output kinds stay byte-equivalent for the same identity.
//
// The §6.4 workspace overlay in opts.OverlayPath applies identically to both
// sources. Scope and toggles are not applied here: FetchRecords returns the full
// effective view, and the caller narrows it (the marketplace render intersects
// each plugin's scope filter; the workspace materialization applies its target
// scope).
//
// spec: §7.5.2 (source dispatch), §7.8 (the marketplace render reads the same
// view as a workspace sync).
//
// The second return lists the artifacts a filesystem-source composition
// dropped under the §4.6 collision rule, the §4.6 no-inheritance rule, or the
// §4.1 removed-type rule (§13.11.3); a server source returns none.
//
// A record that the §4.7.11 well-formed rule or request binding refuses
// fails the call, as it fails a §7.8 render. FetchRecords runs no
// attestation check, which a caller applies to the records it selects.
func FetchRecords(opts Options) ([]Record, []layer.Drop, error) {
	view, err := fetchView(opts)
	if err != nil {
		return nil, nil, err
	}
	out := make([]Record, len(view.records))
	for i, rec := range view.records {
		out[i] = rec.export()
	}
	return out, view.dropped, nil
}

// fetchView resolves the effective view of opts and fails on the first
// record that the well-formed rule or the request binding refused at load.
//
// Spec: §7.8 (Author attestation)
func fetchView(opts Options) (resolvedView, error) {
	if opts.RegistryPath == "" {
		return resolvedView{}, ErrNoRegistry
	}
	view, err := resolveRecords(opts)
	if err != nil {
		return view, err
	}
	for _, rec := range view.records {
		if rec.refusal != nil {
			return view, &RecordRefusedError{ID: rec.ID, Err: rec.refusal}
		}
	}
	return view, nil
}

// export returns the exported projection of the record.
func (rec materialRecord) export() Record {
	return Record{
		ID:            rec.ID,
		LayerID:       rec.LayerID,
		Artifact:      rec.Artifact,
		ArtifactBytes: rec.ArtifactBytes,
		SkillBytes:    rec.SkillBytes,
		Resources:     rec.Resources,
		ContentHash:   rec.ContentHash,
	}
}

// RecordRefusedError reports a record that the §4.7.11 well-formed rule, the
// request binding, or the attestation check under require refused, which
// fails a §7.8 render before it writes. Its message names the record's ID
// with the code and the constraint.
type RecordRefusedError struct {
	ID  string
	Err error
}

// Error renders the refusal.
func (e *RecordRefusedError) Error() string {
	return fmt.Sprintf("%s refused: %v", e.ID, e.Err)
}

// Unwrap returns the refusal.
func (e *RecordRefusedError) Unwrap() error { return e.Err }

// Reconcile removes from target every materialized path the prior lock recorded
// that the current render did not write, reusing the §7.5 stale-file cleanup: a
// standalone path is deleted and its empty parents pruned when its bytes still
// match the file_hash the entry records, and a §6.7 config-merge path (the
// PodiumOwnedKey JSON manifests, the inject blocks) is reconciled in place so
// the operator's other entries survive. It is the exported form of the internal
// sync cleanup so the marketplace render reconciles a marketplace tree on
// re-render through the same code path `podium sync` uses, giving an idempotent
// re-render and stale-file removal (§7.8 reconciliation).
//
// prior maps each prior materialized path to the lock entry that records it, as
// PriorPaths returns from a lock; the cleanup reads the entry's Merge and
// FileHash. current is the set of paths the render wrote this time. The result
// lists each stale standalone file the file-hash check left in place, which the
// render turns into a failure (ErrStaleFilesKept).
//
// Spec: §7.5.3, §7.8
func Reconcile(target string, prior map[string]LockArtifact, current map[string]bool) []StaleFileKept {
	// A marketplace lock records no artifact IDs, so no previous output is
	// kept (§13.11.3 applies to a target lock that records the artifact).
	left, _ := removeStalePaths(target, prior, current, keptOutput{}, nil)
	return left
}

// PriorPaths returns the materialized paths a lock recorded, each mapped to the
// entry that records it, for the Reconcile prior argument. A nil lock returns an
// empty map.
func PriorPaths(lock *LockFile) map[string]LockArtifact {
	return lockPriorPaths(lock)
}

// MergeKindForOp maps an adapter.FileOp to the lock's config-merge kind string
// ("json", "inject", or "" for a standalone write), so the marketplace render
// records the same Merge value in its lock that sync does and Reconcile treats
// the path identically on the next render.
func MergeKindForOp(op adapter.FileOp) string {
	return mergeKind(op)
}
