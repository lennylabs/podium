package manifest

import (
	"errors"
	"testing"

	"github.com/lennylabs/podium/internal/yamlsafe"
)

// decoderPanicFrontmatter is frontmatter that is valid YAML and that makes
// yaml.v3 panic: the sequence [k] is a key of the root mapping, which also
// holds a merge key, and the merge code hashes every key of that mapping.
const decoderPanicFrontmatter = "type: skill\nversion: 1.0.0\nname: bad\ndescription: d\n<<: {license: x}\n? [k]\n: v\n"

// decoderPanicManifest returns a manifest whose frontmatter is
// decoderPanicFrontmatter.
func decoderPanicManifest() []byte {
	return []byte("---\n" + decoderPanicFrontmatter + "---\n\nbody\n")
}

// Spec: §4.1 (Unparseable manifests) — frontmatter that the YAML decoder
// cannot process does not parse. ParseArtifact, ParseSkill, and ParseDomain
// return ErrInvalidYAML wrapping the decoder failure instead of ending the
// process, and the predicates that read frontmatter report no value.
func TestParse_DecoderPanicIsInvalidYAML(t *testing.T) {
	t.Parallel()
	src := decoderPanicManifest()
	parsers := map[string]func([]byte) error{
		"ParseArtifact": func(b []byte) error { _, err := ParseArtifact(b); return err },
		"ParseSkill":    func(b []byte) error { _, err := ParseSkill(b); return err },
		"ParseDomain":   func(b []byte) error { _, err := ParseDomain(b); return err },
	}
	for name, parse := range parsers {
		err := parse(src)
		if !errors.Is(err, ErrInvalidYAML) || !errors.Is(err, yamlsafe.ErrUnprocessable) {
			t.Errorf("%s = %v, want ErrInvalidYAML wrapping yamlsafe.ErrUnprocessable", name, err)
		}
	}
	if DeclaresExtends(src) {
		t.Error("DeclaresExtends = true, want false for frontmatter that does not decode")
	}
	if got := FrontmatterFields(src, []string{"name"}); got != nil {
		t.Errorf("FrontmatterFields = %v, want nil for frontmatter that does not decode", got)
	}
}

// Spec: §4.3 — a field decoded through an UnmarshalYAML method, such as a
// schema reference, refuses the construct in place, so the enclosing parse
// fails with ErrInvalidYAML.
func TestParse_DecoderPanicInsideAField(t *testing.T) {
	t.Parallel()
	src := []byte("---\ntype: tool\nversion: 1.0.0\ndescription: d\ninput:\n  <<: {$ref: a}\n  ? [k]\n  : v\n---\n")
	_, err := ParseArtifact(src)
	if !errors.Is(err, ErrInvalidYAML) || !errors.Is(err, yamlsafe.ErrUnprocessable) {
		t.Fatalf("ParseArtifact = %v, want ErrInvalidYAML wrapping yamlsafe.ErrUnprocessable", err)
	}
}
