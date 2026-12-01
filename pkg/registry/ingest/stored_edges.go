package ingest

import (
	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/store"
)

// StoredVersionEdges derives the §4.7.3 dependency edges of each stored
// version that names a layer from its stored manifest, as an ingest records
// them: a delegates_to entry gives an edge, and an mcpServers entry gives one
// when its server identifier resolves to an mcp-server version stored in the
// same layer. Each edge names the version's layer. A version whose manifest
// does not parse records no edge, as a plain skill records none at ingest.
//
// Spec: §8.4, §4.7.3
func StoredVersionEdges(recs []store.ManifestRecord) []store.VersionEdge {
	parsed := make([]*manifest.Artifact, len(recs))
	servers := map[string]map[string]string{}
	for i, rec := range recs {
		if rec.Layer == "" {
			continue
		}
		a, err := manifest.ParseArtifact(rec.Frontmatter)
		if err != nil || a == nil {
			continue
		}
		parsed[i] = a
		if a.Type == manifest.TypeMCPServer && a.ServerIdentifier != "" {
			if servers[rec.Layer] == nil {
				servers[rec.Layer] = map[string]string{}
			}
			servers[rec.Layer][a.ServerIdentifier] = rec.ArtifactID
		}
	}
	var out []store.VersionEdge
	for i, rec := range recs {
		if parsed[i] == nil {
			continue
		}
		for _, edge := range edgesFor(parsed[i], rec.ArtifactID, servers[rec.Layer]) {
			edge.Layer = rec.Layer
			out = append(out, store.VersionEdge{Version: rec.Version, Edge: edge})
		}
	}
	return out
}
