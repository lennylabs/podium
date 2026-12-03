package lint

import (
	"fmt"

	"github.com/lennylabs/podium/pkg/registry/filesystem"
)

// ShadowedArtifactCode is the code of the warning on a canonical ID that two
// layers of a filesystem registry hold.
//
// Spec: §4.6 (Same-ID copies), §7.3.1 (podium lint output)
const ShadowedArtifactCode = "lint.shadowed_artifact"

// ShadowedArtifacts returns one lint.shadowed_artifact warning for each
// overridden copy a walk of a filesystem registry reported. The warning names
// the ID, the higher-precedence layer whose copy a filesystem-source sync
// keeps, and the layer of the overridden copy. Two layers that hold one ID do
// not fail the walk, because each is a copy of its own (§4.6), so the warning
// tells the author which copy a sync and a server serve.
//
// Spec: §4.6 (Same-ID copies), §7.3.1 (podium lint output), §13.11.3
func ShadowedArtifacts(shadows []filesystem.Shadow) []Diagnostic {
	out := make([]Diagnostic, 0, len(shadows))
	for _, s := range shadows {
		out = append(out, Diagnostic{
			ArtifactID: s.ArtifactID,
			Code:       ShadowedArtifactCode,
			Severity:   SeverityWarning,
			Message: fmt.Sprintf("layer %q holds a copy of %q that layer %q overrides; a filesystem-source sync keeps the copy of layer %q",
				s.Overridden, s.ArtifactID, s.Layer, s.Layer),
		})
	}
	return out
}
