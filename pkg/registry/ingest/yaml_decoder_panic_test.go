package ingest_test

import (
	"testing"

	"github.com/lennylabs/podium/pkg/manifest"
)

// decoderPanicSkill returns a SKILL.md named name whose frontmatter is valid
// YAML and makes yaml.v3 panic: the sequence [k] is a key of the root
// mapping, which also holds a merge key, and the merge code hashes every key
// of that mapping.
func decoderPanicSkill(name string) string {
	return "---\nname: " + name + "\ndescription: d\n<<: {license: x}\n? [k]\n: v\n---\n\nSkill body of " + name + ".\n"
}

// Spec: §4.1 (Unparseable manifests), §7.3.1 — a layer author's ARTIFACT.md
// or SKILL.md whose frontmatter makes the YAML decoder panic does not parse.
// Ingest refuses that artifact alone with ingest.invalid_artifact and the
// manifest_unparseable constraint, stores the valid sibling, and returns,
// so the registry process keeps running.
func TestIngest_DecoderPanicRefusedPerArtifact(t *testing.T) {
	t.Parallel()
	st := newStore(t)
	badArtifact := "---\ntype: agent\nversion: 1.0.0\ndescription: d\n<<: {license: x}\n? [k]\n: v\n---\n\nbody\n"
	res := erIngest(t, st, "team", map[string]string{
		"ops/badskill/SKILL.md":       decoderPanicSkill("badskill"),
		"ops/badartifact/ARTIFACT.md": badArtifact,
		"ops/sibling/ARTIFACT.md":     erDoc("agent", "1.0.0", "", "Sibling body."),
	})
	if res.Accepted != 1 || len(res.Rejected) != 2 {
		t.Fatalf("result = %+v, want the sibling accepted and two refusals", res)
	}
	_, skillErr := manifest.ParseSkill([]byte(decoderPanicSkill("badskill")))
	_, artifactErr := manifest.ParseArtifact([]byte(badArtifact))
	if skillErr == nil || artifactErr == nil {
		t.Fatalf("fixtures parse: SKILL.md %v, ARTIFACT.md %v", skillErr, artifactErr)
	}
	erAssertUnparseable(t, res, "ops/badskill", "ops/badskill/SKILL.md", skillErr)
	erAssertUnparseable(t, res, "ops/badartifact", "ops/badartifact/ARTIFACT.md", artifactErr)
	for _, id := range []string{"ops/badskill", "ops/badartifact"} {
		erAssertNotIngested(t, res, id)
		erAssertNotStored(t, st, id, "1.0.0")
	}
}
