package ingest_test

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// TestStoredVersionEdges derives the edges of stored versions as an ingest
// records them: a delegates_to entry gives an edge with its pin stripped, an
// mcpServers entry gives one only when an mcp-server version in the same
// layer declares its server identifier, each edge names the version's layer,
// and a version that names no layer or whose manifest does not parse gives
// none.
//
// Spec: §8.4, §4.7.3
func TestStoredVersionEdges(t *testing.T) {
	agent := "---\ntype: agent\nversion: 1.0.0\ndescription: dependent\n" +
		"delegates_to:\n  - finance/sub-agent@1.x\n" +
		"mcpServers:\n  - name: warehouse\n    command: npx\n    args: [\"-y\", \"@company/warehouse-mcp\"]\n---\n\nbody\n"
	server := "---\ntype: mcp-server\nversion: 1.0.0\ndescription: warehouse\nserver_identifier: npx:@company/warehouse-mcp\n---\n\nbody\n"
	recs := []store.ManifestRecord{
		{ArtifactID: "finance/dependent", Version: "1.0.0", Layer: "L", Frontmatter: []byte(agent)},
		{ArtifactID: "infra/warehouse", Version: "1.0.0", Layer: "L", Frontmatter: []byte(server)},
		{ArtifactID: "other/dependent", Version: "2.0.0", Layer: "M", Frontmatter: []byte(agent)},
		{ArtifactID: "legacy/dependent", Version: "1.0.0", Layer: "", Frontmatter: []byte(agent)},
		{ArtifactID: "plain/skill", Version: "1.0.0", Layer: "L"},
	}
	var got []string
	for _, ve := range ingest.StoredVersionEdges(recs) {
		got = append(got, fmt.Sprintf("%s@%s %s->%s %s", ve.Edge.From, ve.Version, ve.Edge.Kind, ve.Edge.To, ve.Edge.Layer))
	}
	sort.Strings(got)
	want := strings.Join([]string{
		"finance/dependent@1.0.0 delegates_to->finance/sub-agent L",
		"finance/dependent@1.0.0 mcpServers->infra/warehouse L",
		"other/dependent@2.0.0 delegates_to->finance/sub-agent M",
	}, "\n")
	if s := strings.Join(got, "\n"); s != want {
		t.Errorf("derived edges:\n%s\nwant:\n%s", s, want)
	}
}
