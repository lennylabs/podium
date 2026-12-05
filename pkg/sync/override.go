package sync

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/lennylabs/podium/pkg/manifest"

	"github.com/lennylabs/podium/internal/clock"
	"github.com/lennylabs/podium/pkg/adapter"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/filesystem"
	"github.com/lennylabs/podium/pkg/version"
)

// Errors related to override / save-as / profile edit.
var (
	// ErrProfileNotFound signals that the named profile is missing
	// from sync.yaml.
	ErrProfileNotFound = errors.New("override: profile not found")
	// ErrInvalidArtifactID signals an empty or malformed --add /
	// --remove argument.
	ErrInvalidArtifactID = errors.New("override: invalid artifact id")
)

// OverrideOptions captures the §7.5.5 invocation parameters.
type OverrideOptions struct {
	// LockStaleAfter is passed to the run that materializes the change
	// (Options.LockStaleAfter).
	LockStaleAfter time.Duration
	Target         string
	// Add IDs to materialize on top of the resolved profile. An entry may
	// name a layer as <id>@layer:<layer-ref> (§7.5.5).
	Add []string
	// Remove IDs to drop from the resolved profile. Each is a bare ID,
	// because a target holds one copy of an ID.
	Remove []string
	// Reset clears every toggle, equivalent to a manual sync.
	Reset bool
	// DryRun resolves the new state and reports without writing.
	DryRun bool
	// Clock provides timestamps; defaults to clock.Real.
	Clock clock.Clock

	// Materialization inputs (§7.5.5). When RegistryPath is set and DryRun is
	// false, Override re-materializes the target after updating the toggles:
	// --add then writes the artifact's files through the active adapter and
	// --remove deletes them, just like a full sync would. The scope and
	// profile come from the lock so the baseline matches the last sync. When
	// RegistryPath is empty, Override only records the toggles (the caller
	// materializes separately).
	RegistryPath    string
	AdapterID       string
	AdapterRegistry *adapter.Registry
	OverlayPath     string
	HTTPClient      *http.Client
	// Token is the caller credential of the re-materialization's
	// server-source requests (Options.Token), so an override that adds a
	// copy from a layer only the caller can see reaches it.
	Token string
	// Delivery resolves the §4.7.10 delivery check of the re-materialization's
	// server-source load. It is copied into the Run call, so a resolution
	// refusal arrives after the toggle change is written (§7.5).
	Delivery DeliveryCheckFunc
	// OnUnparseable is copied into the re-materialization's Run call, so an
	// override keeps or removes an unparseable artifact's previous output as
	// a sync does (§13.11.3).
	OnUnparseable OnUnparseable
	// Attestation is copied into the re-materialization's Run call, so an
	// override checks the records it writes as a sync does (§7.5).
	Attestation AttestationFunc
	// LayerVerification is copied into the re-materialization's Run call,
	// so an override applies the §4.7.10 layer verification setting.
	LayerVerification LayerVerificationFunc
}

// OverrideResult is what Override returns: the new lock state, whether
// anything actually changed, and any advisory warnings (e.g. a redundant
// --add on an already-materialized artifact, per §7.5.5).
type OverrideResult struct {
	Lock     *LockFile
	Changed  bool
	Warnings []string
	// Dropped lists the artifacts the re-materialization dropped under the
	// §4.1 unparseable-manifest rule, the §4.6 no-inheritance rule, or the
	// §4.1 removed-type rule (§13.11.3); empty under DryRun, without a
	// RegistryPath, and for a server source.
	Dropped []layer.Drop
	// Shadowed lists the copies the re-materialization's filesystem-source
	// composition overrode (§13.11.3), with the same emptiness as Dropped.
	Shadowed []filesystem.Shadow
	// Materialized is the re-materialization's Result, which the caller reads
	// for the §7.5.8 listing report. It is nil under DryRun and without a
	// RegistryPath, which run no re-materialization.
	Materialized *Result
}

// Override applies the §7.5.5 toggle semantics to the lock file at
// opts.Target/.podium/sync.lock. Toggles persist across watcher
// events and survive until the next manual `podium sync` (which
// clears them).
func Override(opts OverrideOptions) (*OverrideResult, error) {
	if opts.Target == "" {
		return nil, ErrNoTarget
	}
	// An invalid setting is refused before a toggle is recorded, rather than
	// by the re-materialization after the lock is written.
	if err := opts.OnUnparseable.check(); err != nil {
		return nil, err
	}
	if opts.Clock == nil {
		opts.Clock = clock.Real{}
	}
	adds, err := parseAdds(opts.Add)
	if err != nil {
		return nil, err
	}
	for _, id := range opts.Remove {
		if id == "" {
			return nil, fmt.Errorf("%w: empty id", ErrInvalidArtifactID)
		}
		// Spec: §7.5.5 — --remove takes a bare ID.
		if strings.Contains(id, "@") {
			return nil, fmt.Errorf("%w: --remove %q takes a bare ID, because a target holds one copy of an ID", ErrInvalidArtifactID, id)
		}
	}
	// Spec: §7.5.3 — a lock that cannot be read, such as one that does not
	// parse or holds a YAML anchor, is named on standard error and the
	// override proceeds as if no prior lock existed; an unusable .podium
	// fails it.
	lock, err := readPriorLock(opts.Target)
	if err != nil {
		return nil, err
	}
	// Spec: §7.5.3 (Record version floor) — a floor above the implemented
	// version is refused before a toggle is recorded.
	if err := checkLockFloor(lock); err != nil {
		return nil, err
	}
	if lock == nil {
		lock = &LockFile{Version: 1, Target: opts.Target}
	}

	now := opts.Clock.Now().UTC()
	changed := false
	var warnings []string

	if opts.Reset {
		if len(lock.Toggles.Add) > 0 || len(lock.Toggles.Remove) > 0 {
			changed = true
		}
		lock.Toggles = LockToggles{}
	}

	// "Already materialized" is the set in the lock's artifacts list, minus any
	// pending removal: an ID slated for removal is not currently on disk, so
	// re-adding it is a real operation rather than a redundant no-op.
	materialized := map[string]string{}
	for _, a := range lock.Artifacts {
		materialized[a.ID] = a.Layer
	}
	pendingRemove := map[string]bool{}
	for _, t := range lock.Toggles.Remove {
		pendingRemove[t.ID] = true
	}

	for _, add := range adds {
		id := add.ID
		// spec: §7.5.5 — "running --add on something already materialized is a
		// no-op with a warning." An ID already in toggles.add with the same
		// layer, or already in the resolved/materialized set (and not pending
		// removal) from the layer the add names, is redundant: skip the toggle
		// so it does not survive into a later save-as as a stray pinned
		// include, and surface a warning.
		layerOnDisk, onDisk := materialized[id]
		if addedAs(lock.Toggles.Add, add) || (onDisk && !pendingRemove[id] && (add.Layer == "" || add.Layer == layerOnDisk)) {
			// §4.2: the reference begins with the ID, written as itself
			// unless it needs quoting.
			warnings = append(warnings, fmt.Sprintf("%s is already materialized; --add is a no-op", manifest.QuoteForLine(add.String())))
			continue
		}
		// A target holds one copy of an ID, so an add replaces an earlier
		// toggle of the ID that names another layer.
		lock.Toggles.Add = append(removeToggleByID(lock.Toggles.Add, id), LockToggle{
			ID:      id,
			Layer:   add.Layer,
			AddedAt: now,
		})
		changed = true
		// An add invalidates any prior remove for the same ID.
		lock.Toggles.Remove = removeToggleByID(lock.Toggles.Remove, id)
	}
	for _, id := range opts.Remove {
		if !alreadyAdded(lock.Toggles.Remove, id) {
			lock.Toggles.Remove = append(lock.Toggles.Remove, LockToggle{
				ID:        id,
				RemovedAt: now,
			})
			changed = true
		}
		lock.Toggles.Add = removeToggleByID(lock.Toggles.Add, id)
	}

	if !opts.DryRun && changed {
		if err := WriteLock(opts.Target, lock); err != nil {
			return nil, err
		}
	}

	// §7.5.5: --add writes the artifact's files and --remove deletes them.
	// Re-materialize the target from the lock's scope + the updated toggles
	// so the on-disk set matches. PreserveToggles keeps the toggles we just
	// wrote and rewrites the lock with the new materialized paths.
	var remat *Result
	if !opts.DryRun && opts.RegistryPath != "" {
		res, err := Run(Options{
			LockStaleAfter:    opts.LockStaleAfter,
			RegistryPath:      opts.RegistryPath,
			Target:            opts.Target,
			AdapterID:         opts.AdapterID,
			AdapterRegistry:   opts.AdapterRegistry,
			OverlayPath:       opts.OverlayPath,
			HTTPClient:        opts.HTTPClient,
			Token:             opts.Token,
			Delivery:          opts.Delivery,
			LayerVerification: opts.LayerVerification,
			OnUnparseable:     opts.OnUnparseable,
			Attestation:       opts.Attestation,
			Profile:           string(lock.Profile),
			Scope: ScopeFilter{
				Include: lock.Scope.Include,
				Exclude: lock.Scope.Exclude,
				Types:   lock.Scope.Type,
			},
			PreserveToggles: true,
			// spec: §7.5.3 — override-driven lock writes stamp
			// last_synced_by: override.
			LastSyncedBy: "override",
		})
		if err != nil {
			return nil, fmt.Errorf("override: materialize: %w", err)
		}
		// The toggles and the lock are already written, so a drop does not
		// roll the override back; the caller reports it (§13.11.3).
		remat = res
		// Reflect the rewritten lock (materialized paths, last_synced_at) in
		// the returned state.
		if reread, rerr := ReadLock(opts.Target); rerr == nil && reread != nil {
			lock = reread
		}
	}
	out := &OverrideResult{Lock: lock, Changed: changed, Warnings: warnings, Materialized: remat}
	if remat != nil {
		out.Dropped = remat.Dropped
		out.Shadowed = remat.Shadowed
	}
	return out, nil
}

// parseAdds parses the --add arguments. Each is a canonical ID, optionally
// followed by a §4.2 layer qualifier in the canonical encoding; a pin or a
// malformed qualifier is refused with ErrInvalidArtifactID.
//
// Spec: §7.5.5, §4.2 (Layer-qualified references)
func parseAdds(args []string) ([]version.Reference, error) {
	out := make([]version.Reference, 0, len(args))
	for _, arg := range args {
		if arg == "" {
			return nil, fmt.Errorf("%w: empty id", ErrInvalidArtifactID)
		}
		ref, err := version.ParseReference(arg)
		if err != nil {
			return nil, fmt.Errorf("%w: --add %q: %v", ErrInvalidArtifactID, arg, err)
		}
		if ref.Pin != "" {
			return nil, fmt.Errorf("%w: --add %q names a version; --add takes an ID and an optional layer qualifier", ErrInvalidArtifactID, arg)
		}
		out = append(out, ref)
	}
	return out, nil
}

// addedAs reports whether toggles.add already holds add with the same layer.
func addedAs(toggles []LockToggle, add version.Reference) bool {
	for _, t := range toggles {
		if t.ID == add.ID && t.Layer == add.Layer {
			return true
		}
	}
	return false
}

// alreadyAdded reports whether id appears in the toggle list.
func alreadyAdded(toggles []LockToggle, id string) bool {
	for _, t := range toggles {
		if t.ID == id {
			return true
		}
	}
	return false
}

// removeToggleByID returns toggles with any matching id removed.
func removeToggleByID(toggles []LockToggle, id string) []LockToggle {
	out := toggles[:0]
	for _, t := range toggles {
		if t.ID != id {
			out = append(out, t)
		}
	}
	return out
}

// SaveAsOptions captures the §7.5.6 invocation parameters.
type SaveAsOptions struct {
	Target  string
	Profile string
	Update  bool
	DryRun  bool
}

// SaveAsResult is what SaveAs returns.
type SaveAsResult struct {
	Profile Profile
	Wrote   bool
}

// SaveAs renders the current lock-file state (scope + toggles) as a
// profile in sync.yaml per §7.5.6. The mapping:
//
//	scope.include    → profile.include (verbatim)
//	scope.exclude    → profile.exclude (verbatim)
//	toggles.add      → profile.include (one entry per id)
//	toggles.remove   → profile.exclude (one entry per id)
//	scope.type       → profile.type (verbatim)
//
// On success the lock file's toggles are cleared (the toggles are now
// part of the profile's scope).
func SaveAs(opts SaveAsOptions) (*SaveAsResult, error) {
	if opts.Target == "" {
		return nil, ErrNoTarget
	}
	if opts.Profile == "" {
		return nil, fmt.Errorf("save-as: profile name required")
	}
	lock, err := ReadLock(opts.Target)
	if err != nil {
		return nil, err
	}
	if lock == nil {
		lock = &LockFile{Version: 1, Target: opts.Target}
	}
	// Detect a fresh sync.yaml so the write can emit the empty defaults: block
	// §7.5.6 documents for a newly created file.
	cfg, err := readStateConfig(opts.Target)
	if err != nil {
		return nil, err
	}
	fresh := cfg == nil
	if cfg == nil {
		cfg = &SyncConfig{Profiles: map[string]Profile{}}
	}
	if cfg.Profiles == nil {
		cfg.Profiles = map[string]Profile{}
	}
	if _, exists := cfg.Profiles[opts.Profile]; exists && !opts.Update {
		return nil, fmt.Errorf("save-as: profile %q already exists; pass --update to overwrite", opts.Profile)
	}

	prof := Profile{
		Include: append([]string(nil), lock.Scope.Include...),
		Exclude: append([]string(nil), lock.Scope.Exclude...),
		Type:    append([]string(nil), lock.Scope.Type...),
	}
	// Spec: §7.5.6 — a toggle that records a layer becomes an include
	// pinned to the ID and followed by the layer qualifier.
	for _, t := range lock.Toggles.Add {
		prof.Include = append(prof.Include, version.Reference{ID: t.ID, Layer: t.Layer}.String())
	}
	for _, t := range lock.Toggles.Remove {
		prof.Exclude = append(prof.Exclude, t.ID)
	}
	res := &SaveAsResult{Profile: prof}
	if opts.DryRun {
		return res, nil
	}
	cfg.Profiles[opts.Profile] = prof
	if err := writeConfig(opts.Target, cfg, fresh); err != nil {
		return nil, err
	}
	// spec: §7.5.6 / §11 "Save-as test" — the toggles are now part of the
	// profile's scope, so clear them, and the saved profile becomes the target's
	// active profile (the lock's `profile:` field).
	lock.Toggles = LockToggles{}
	lock.Profile = nullProfile(opts.Profile)
	if err := WriteLock(opts.Target, lock); err != nil {
		return nil, err
	}
	res.Wrote = true
	return res, nil
}

// ProfileEditOptions captures the §7.5.7 invocation parameters.
type ProfileEditOptions struct {
	Target        string
	Profile       string
	AddInclude    []string
	RemoveInclude []string
	AddExclude    []string
	RemoveExclude []string
	DryRun        bool
}

// ProfileEditResult reports the resulting profile.
type ProfileEditResult struct {
	Profile Profile
	Wrote   bool
}

// ProfileEdit modifies an entry in sync.yaml's `profiles:` block per
// §7.5.7. The target directory and lock file are untouched; a
// subsequent `podium sync` picks up the change. The edit round-trips the
// file through a yaml.Node tree so comments and formatting around the
// untouched keys survive (§7.5.7 "preserving formatting and comments").
func ProfileEdit(opts ProfileEditOptions) (*ProfileEditResult, error) {
	if opts.Target == "" {
		return nil, ErrNoTarget
	}
	if opts.Profile == "" {
		return nil, fmt.Errorf("profile edit: profile name required")
	}
	return editProfileYAML(opts)
}

func removeStrings(haystack, drop []string) []string {
	if len(drop) == 0 {
		return haystack
	}
	dropSet := map[string]bool{}
	for _, d := range drop {
		dropSet[d] = true
	}
	out := haystack[:0]
	for _, s := range haystack {
		if !dropSet[s] {
			out = append(out, s)
		}
	}
	return out
}

// Compile-time assertion that time.Time is in the unused import path
// only when the build references it; the package keeps the symbol
// reachable for clock-aware tests.
var _ = time.Time{}
