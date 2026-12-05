package lint

import (
	"context"
	"fmt"

	"github.com/lennylabs/podium/pkg/registry/filesystem"
	"github.com/lennylabs/podium/pkg/version"
)

// catalogRule is a §7.3.1 catalog advisory. `podium lint` runs it over the
// overridden copies of a filesystem registry as well as the records a
// filesystem-source sync keeps, so Linter.Lint calls checkCatalog in place of
// Check. Check runs it over the records alone.
type catalogRule interface {
	Rule
	checkCatalog(ctx context.Context, c catalog) []Diagnostic
}

// catalog is the input of a catalog advisory: the kept records followed by
// the overridden copies. The copies of one canonical ID are one artifact
// (§7.3.1), so artifact maps every copy of an ID to one owner, and the
// pairwise advisories never pair two sets of one owner.
type catalog struct {
	records []filesystem.ArtifactRecord
	// kept is the number of leading records a filesystem-source sync keeps;
	// every record at or after it is an overridden copy.
	kept int
	// owners holds, for each record, the index of the first record of its
	// canonical ID.
	owners []int
}

// newCatalog builds the catalog of the kept records and the overridden
// copies.
func newCatalog(kept, copies []filesystem.ArtifactRecord) catalog {
	records := make([]filesystem.ArtifactRecord, 0, len(kept)+len(copies))
	records = append(append(records, kept...), copies...)
	c := catalog{records: records, kept: len(kept), owners: make([]int, len(records))}
	first := make(map[string]int, len(records))
	for i, rec := range records {
		owner, seen := first[rec.ID]
		if !seen {
			owner = i
			first[rec.ID] = i
		}
		c.owners[i] = owner
	}
	return c
}

// owner returns the artifact that record i is a copy of, as the index of the
// first record of its canonical ID.
func (c catalog) owner(i int) int { return c.owners[i] }

// overridden reports whether record i is an overridden copy.
func (c catalog) overridden(i int) bool { return i >= c.kept }

// name returns how a diagnostic names record i among the artifacts it
// overlaps or duplicates: the canonical ID of a kept record, and the
// layer-qualified reference <id>@layer:<layer-ref> of an overridden copy,
// which tells it apart from the kept copy of the same ID. The layer-ref is
// the layer ID written as it is. Lint opens a registry whose directory names
// derive no valid layer ID, so the name is not percent-encoded either: it
// matches the layer the copy's own message and lint.shadowed_artifact name.
//
// Spec: §4.2 (Layer-qualified references), §7.3.1
func (c catalog) name(i int) string {
	rec := c.records[i]
	if !c.overridden(i) {
		return rec.ID
	}
	return rec.ID + "@" + version.LayerQualifier + rec.Layer.ID
}

// warn returns the warning of code on record i. The diagnostic carries the
// canonical ID, and the message of an overridden copy opens with the copy's
// layer, so two copies of one ID draw distinguishable diagnostics.
//
// Spec: §7.3.1
func (c catalog) warn(i int, code, msg string) Diagnostic {
	rec := c.records[i]
	if c.overridden(i) {
		msg = fmt.Sprintf("overridden copy in layer %q: %s", rec.Layer.ID, msg)
	}
	return warn(rec.ID, code, msg)
}

// OverriddenCopies returns the record of each overridden copy that shadows
// names, taken from walked, which holds every record a walk read from every
// layer (filesystem.WalkOptions.OnLayer). A shadow whose copy walked does not
// hold is skipped. The copies come back in the order of shadows.
//
// Spec: §4.6 (Same-ID copies), §7.3.1
func OverriddenCopies(walked []filesystem.ArtifactRecord, shadows []filesystem.Shadow) []filesystem.ArtifactRecord {
	type key struct{ layer, id string }
	byKey := make(map[key]int, len(walked))
	for i, rec := range walked {
		byKey[key{rec.Layer.ID, rec.ID}] = i
	}
	out := make([]filesystem.ArtifactRecord, 0, len(shadows))
	for _, s := range shadows {
		if i, ok := byKey[key{s.Overridden, s.ArtifactID}]; ok {
			out = append(out, walked[i])
		}
	}
	return out
}
