package sync

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/lennylabs/podium/pkg/version"
)

// ScopeError reports a scope that a run refuses as configuration: an exclude
// pattern with a layer qualifier, an include whose qualifier is not in the
// §4.2 canonical encoding, and two qualified includes that select two layers
// for one ID. The CLI reports it with exit status 2.
type ScopeError struct {
	Err error
}

// Error returns the underlying message.
func (e *ScopeError) Error() string { return e.Err.Error() }

// Unwrap returns the underlying error.
func (e *ScopeError) Unwrap() error { return e.Err }

// SplitIncludePattern splits a §7.5.1 include pattern into its glob and the
// layer ID its qualifier names, empty for an unqualified pattern. A pattern
// that holds @ other than as one qualifier at its end, or whose qualifier
// breaks the §4.6 layer ID rule, is refused.
//
// Spec: §7.5.1 (Layer-qualified includes), §4.2 (Layer-qualified
// references)
func SplitIncludePattern(pattern string) (glob, layerID string, err error) {
	glob, rest, qualified := strings.Cut(pattern, "@")
	if !qualified {
		return pattern, "", nil
	}
	if !strings.HasPrefix(rest, version.LayerQualifier) {
		return "", "", fmt.Errorf("config.invalid: include %q: the text after @ must be a layer qualifier, layer:<layer-ref>", pattern)
	}
	layerID, err = version.ParseLayerRef(strings.TrimPrefix(rest, version.LayerQualifier))
	if err != nil || glob == "" {
		return "", "", fmt.Errorf("config.invalid: include %q: %v", pattern, refOrEmpty(err))
	}
	return glob, layerID, nil
}

// refOrEmpty names the cause of a refused qualified include.
func refOrEmpty(err error) error {
	if err != nil {
		return err
	}
	return fmt.Errorf("the pattern names no IDs before the qualifier")
}

// Validate refuses a scope that §7.5.1 does not admit: an include pattern
// whose qualifier is not one canonical layer qualifier, and an exclude
// pattern that carries one. Each refusal is a *ScopeError with
// config.invalid.
//
// Spec: §7.5.1 (Layer-qualified includes)
func (f ScopeFilter) Validate() error {
	for _, p := range f.Include {
		if _, _, err := SplitIncludePattern(p); err != nil {
			return &ScopeError{Err: err}
		}
	}
	for _, p := range f.Exclude {
		if strings.Contains(p, "@") {
			return &ScopeError{Err: fmt.Errorf("config.invalid: exclude %q: an exclude pattern carries no layer qualifier", p)}
		}
	}
	return nil
}

// includeMatches reports whether an include pattern selects the record of id
// that the run loaded from layerID: an unqualified pattern selects whatever
// copy the run loaded for a matching ID, and a qualified pattern selects only
// a copy of its own layer. A server-source run loads the qualified layer's
// copy when that layer holds one, so a qualified include of a layer that
// holds no copy selects nothing. A pattern that does not split matches
// nothing; Validate refuses it before a run.
//
// Spec: §7.5.1 (Layer-qualified includes)
func includeMatches(pattern, id, layerID string) bool {
	glob, qualifier, err := SplitIncludePattern(pattern)
	if err != nil || !matchGlob(glob, id) {
		return false
	}
	return qualifier == "" || qualifier == layerID
}

// includesRecord reports whether any include pattern selects the record.
func includesRecord(patterns []string, id, layerID string) bool {
	for _, p := range patterns {
		if includeMatches(p, id, layerID) {
			return true
		}
	}
	return false
}

// layerPlan holds the layers a server-source run names when it loads an ID:
// the layers of the qualified includes and the layer of each toggles.add
// entry that records one.
type layerPlan struct {
	qualified []qualifiedInclude
	toggles   map[string]string
}

// qualifiedInclude is one include pattern with a layer qualifier.
type qualifiedInclude struct {
	glob, layerID string
}

// newLayerPlan builds the plan of a scope and the toggles of a run.
func newLayerPlan(scope ScopeFilter, toggles map[string]string) layerPlan {
	plan := layerPlan{toggles: toggles}
	for _, p := range scope.Include {
		glob, layerID, err := SplitIncludePattern(p)
		if err == nil && layerID != "" {
			plan.qualified = append(plan.qualified, qualifiedInclude{glob: glob, layerID: layerID})
		}
	}
	return plan
}

// qualifiedLayers returns, in ascending order, the distinct layers of the
// qualified includes whose glob matches id.
func (p layerPlan) qualifiedLayers(id string) []string {
	seen := map[string]bool{}
	var out []string
	for _, q := range p.qualified {
		if !seen[q.layerID] && matchGlob(q.glob, id) {
			seen[q.layerID] = true
			out = append(out, q.layerID)
		}
	}
	sort.Strings(out)
	return out
}

// chooseCopy is the filesystem-source counterpart of serverFetcher.fetchEntry:
// of the layers that hold a copy of id, highest precedence first, it picks
// the layer that the toggles.add entry of id names, then the one layer of the
// qualified includes that match id and hold a copy, and otherwise "", the
// highest-precedence copy. A named layer that holds no copy selects nothing,
// so the next choice applies. Two qualified includes that both select a copy
// of id refuse the run with a *ScopeError, as they refuse a server-source run.
//
// Spec: §7.5, §7.5.1 (Layer-qualified includes), §7.5.5, §13.11.3
func (p layerPlan) chooseCopy(id string, layers []string) (string, error) {
	holds := func(l string) bool { return slices.Contains(layers, l) }
	if l := p.toggleLayer(id); l != "" && holds(l) {
		return l, nil
	}
	var selected []string
	for _, l := range p.qualifiedLayers(id) {
		if holds(l) {
			selected = append(selected, l)
		}
	}
	switch len(selected) {
	case 0:
		return "", nil
	case 1:
		return selected[0], nil
	}
	return "", &ScopeError{Err: fmt.Errorf("config.invalid: two layer-qualified includes select two layers for %s (%s and %s)",
		id, selected[0], selected[1])}
}

// selectsNamedLayer reports whether the plan names layerID for id
// explicitly: a qualified include whose glob matches id and whose qualifier
// names layerID, or the toggles.add entry of id that records layerID.
//
// Spec: §7.5.1 (Layer-qualified includes), §7.5.5, §6.4
func (p layerPlan) selectsNamedLayer(id, layerID string) bool {
	if layerID == "" {
		return false
	}
	return p.toggleLayer(id) == layerID || slices.Contains(p.qualifiedLayers(id), layerID)
}

// toggleLayer returns the layer the toggles.add entry of id names, empty
// when it names none.
func (p layerPlan) toggleLayer(id string) string {
	return p.toggles[id]
}

// toggleLayersOf maps each toggles.add entry that records a layer to it.
func toggleLayersOf(toggles []LockToggle) map[string]string {
	out := map[string]string{}
	for _, t := range toggles {
		if t.Layer != "" {
			out[t.ID] = t.Layer
		}
	}
	return out
}

// LayerChange is one ID whose record the run took from another layer than
// the one the target's previous lock records for it.
type LayerChange struct {
	ID       string
	Layer    string
	Previous string
}

// layerChanges compares the layer of each record the run materializes with
// the layer the previous lock records for its ID. An ID the previous lock
// does not record, and a record whose layer is unknown on either side, is no
// change.
//
// Spec: §7.5
func layerChanges(artifacts []ArtifactResult, prior *LockFile) []LayerChange {
	if prior == nil {
		return nil
	}
	previous := map[string]string{}
	for _, a := range prior.Artifacts {
		previous[a.ID] = a.Layer
	}
	var out []LayerChange
	for _, a := range artifacts {
		was, ok := previous[a.ID]
		if ok && was != a.Layer && was != "" && a.Layer != "" {
			out = append(out, LayerChange{ID: a.ID, Layer: a.Layer, Previous: was})
		}
	}
	return out
}
