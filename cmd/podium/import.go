package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/lennylabs/podium/internal/yamlsafe"
	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/materialize"
	"github.com/lennylabs/podium/pkg/registry/filesystem"
)

// importCmd normalizes a directory of skills into a Podium filesystem layer
// of plain Agent Skills directories. Each immediate subdirectory of --source
// that is not dot-prefixed is one skill whose directory name is the artifact
// ID. The output for a
// skill is its SKILL.md, with metadata.version set to --version, plus every
// other file copied verbatim as a bundled resource. The command never writes
// ARTIFACT.md, because §4.3.4 makes a skill's ARTIFACT.md an optional overlay
// the author writes by hand, and it never modifies the source.
//
// Usage:
//
//	podium import --source <dir> --target <dir> [--version 1.0.0] [--dry-run]
//
// Every refusal happens while planning, before any write and also under
// --dry-run, so a refused import leaves the target untouched.
//
// Spec: §4.3.4
func importCmd(args []string) int {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	setUsage(fs, "Normalize a directory of skills into a layer of plain skill directories.")
	source := fs.String("source", "", "directory of skill subdirectories (required)")
	target := fs.String("target", "", "destination layer directory (required)")
	version := fs.String("version", "1.0.0", "major.minor.patch version written to each SKILL.md metadata.version")
	dryRun := fs.Bool("dry-run", false, "report the plan; write nothing")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return parseExit(err)
	}
	if *source == "" || *target == "" {
		fmt.Fprintln(os.Stderr, "error: --source and --target are required")
		return 2
	}
	// ValidateVersion accepts major.minor.patch only, so it also refuses the
	// registry-reserved 0.0.0-auto.<N> form an author cannot write (§4.7.6).
	if err := manifest.ValidateVersion(*version); err != nil {
		fmt.Fprintf(os.Stderr, "error: --version: %v (want major.minor.patch)\n", err)
		return 2
	}
	plan, err := buildImportPlan(*source, *version)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	if len(plan) == 0 {
		fmt.Fprintln(os.Stderr, "error: source directory contained no skills")
		return 1
	}
	if *dryRun {
		fmt.Printf("would write %d artifact(s) to %s:\n", len(plan), *target)
		for _, p := range plan {
			fmt.Printf("  %s/\n", p.id)
		}
		return 0
	}
	if err := os.MkdirAll(*target, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	for _, p := range plan {
		if err := writeImportedSkill(*target, p); err != nil {
			fmt.Fprintf(os.Stderr, "error: write %s: %v\n", p.id, err)
			return 1
		}
		fmt.Printf("wrote %s/\n", filepath.Join(*target, p.id))
	}
	return 0
}

// importedSkill is one planned output directory: the normalized SKILL.md
// bytes and the bundled resources keyed by slash-separated relative path.
type importedSkill struct {
	id        string
	skill     []byte
	resources map[string][]byte
}

// buildImportPlan plans one skill per immediate subdirectory of source. A
// dot-prefixed subdirectory is skipped, as §4.2 package discovery never
// descends into one, so a Git clone's .git and .github directories yield no
// skill and cause no refusal. A subdirectory with no root-level .md file
// yields no body and is skipped as well, so a skill nested deeper is not
// imported. Every refusal names the directory or file it concerns.
//
// Spec: §4.2, §4.3.4
func buildImportPlan(source, version string) ([]importedSkill, error) {
	entries, err := os.ReadDir(source)
	if err != nil {
		return nil, err
	}
	out := []importedSkill{}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		dir := filepath.Join(source, e.Name())
		// The directory name becomes the artifact ID and a directory of the
		// target, so a name the target's filesystem resolves to .git, such as
		// GIT~1, would write the skill's files into the target repository's
		// .git. The §4.2 canonical-ID rules refuse it before any write.
		if err := filesystem.ValidateCanonicalID(e.Name()); err != nil {
			return nil, fmt.Errorf("%s: %w", dir, err)
		}
		bodyName, body, resources, err := collectSkillFiles(dir)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", dir, err)
		}
		if body == nil {
			continue
		}
		skill, err := setSkillMetadataVersion(body, version)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Join(dir, bodyName), err)
		}
		out = append(out, importedSkill{id: e.Name(), skill: skill, resources: resources})
	}
	return out, nil
}

// collectSkillFiles reads one source skill directory. The body is the
// root-level SKILL.md, or, when there is none, the single root-level .md
// file. Every other file, other .md files and a SKILL.md in a subdirectory
// included, is a bundled resource copied verbatim, so a nested SKILL.md stays
// a resource of this skill. It returns a nil body when the root holds no .md
// file, and it refuses an ARTIFACT.md anywhere in the tree (see
// readSkillTree).
//
// Spec: §4.3.4, §4.4
func collectSkillFiles(dir string) (bodyName string, body []byte, resources map[string][]byte, err error) {
	mds, err := rootMarkdownFiles(dir)
	if err != nil || len(mds) == 0 {
		return "", nil, nil, err
	}
	resources, err = readSkillTree(dir)
	if err != nil {
		return "", nil, nil, err
	}
	bodyName, err = chooseSkillBody(mds)
	if err != nil {
		return "", nil, nil, err
	}
	body = resources[bodyName]
	delete(resources, bodyName)
	return bodyName, body, resources, nil
}

// rootMarkdownFiles returns the names of the regular .md files directly in
// dir, in directory order.
func rootMarkdownFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var mds []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".md") {
			mds = append(mds, e.Name())
		}
	}
	return mds, nil
}

// readSkillTree reads every file below dir, keyed by slash-separated
// relative path. It refuses a file named ARTIFACT.md at any depth. Import
// never writes an ARTIFACT.md, and a nested one would also start a separate
// package under §4.4, which removes its subtree from this skill's resource
// set and carries into the output an artifact the operator did not write for
// this layer.
//
// A directory or file named exactly .git is version-control data that §4.4
// leaves out of the bundled set, so a source skill that is a Git clone is
// imported without its repository, and no nested repository with the
// source's .git/config reaches the target. Any other name that a filesystem
// resolves to .git, such as GIT~1, is refused at any depth, as ingest refuses
// it with lint.resource_path_reserved.
//
// Spec: §4.3.4, §4.4, §7.5.3
func readSkillTree(dir string) (map[string][]byte, error) {
	files := map[string][]byte{}
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if path != dir {
			if skip, err := skipOrRefuseDotGit(info, rel); skip || err != nil {
				return err
			}
		}
		if info.IsDir() {
			return nil
		}
		if info.Name() == "ARTIFACT.md" {
			return fmt.Errorf("holds %s; import writes plain skill directories and never copies an ARTIFACT.md", filepath.ToSlash(rel))
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = data
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

// skipOrRefuseDotGit applies the .git rules of readSkillTree to one walk entry
// below the skill root. It reports skip for version-control data, returning
// filepath.SkipDir for a directory so its files are never read, and an error
// for any other name that resolves to .git.
func skipOrRefuseDotGit(info os.FileInfo, rel string) (bool, error) {
	switch {
	case filesystem.SkipVersionControl(info.Name()) && info.IsDir():
		return true, filepath.SkipDir
	case filesystem.SkipVersionControl(info.Name()):
		return true, nil
	case materialize.AliasesDotGit(info.Name()):
		return false, fmt.Errorf("holds %s, whose name %q a filesystem resolves to .git; rename or remove it", filepath.ToSlash(rel), info.Name())
	}
	return false, nil
}

// chooseSkillBody returns the root-level file among mds that becomes the
// skill's SKILL.md. It refuses several root .md files with no SKILL.md,
// because no rule picks one of them as the body.
func chooseSkillBody(mds []string) (string, error) {
	switch {
	case slices.Contains(mds, "SKILL.md"):
		return "SKILL.md", nil
	case len(mds) > 1:
		return "", fmt.Errorf("holds several .md files (%s) and no SKILL.md; rename the skill's file to SKILL.md", strings.Join(mds, ", "))
	}
	return mds[0], nil
}

// setSkillMetadataVersion returns src with metadata.version set to version.
// A src whose metadata.version already equals version is returned unchanged,
// byte for byte. Otherwise only the frontmatter header is re-marshaled, and
// every byte from the closing delimiter on is appended unchanged, so the body
// keeps its comments and blank lines. It refuses a src with no frontmatter
// block, a metadata that is not a mapping, a metadata.version that is not a
// string, and a metadata.version that differs from version.
//
// Spec: §4.3.4, §4.7.6
func setSkillMetadataVersion(src []byte, version string) ([]byte, error) {
	header, body, err := manifest.SplitFrontmatter(src)
	if err != nil {
		return nil, fmt.Errorf("has no frontmatter block (%w)", err)
	}
	var doc yaml.Node
	if err := yamlsafe.Unmarshal(header, &doc); err != nil {
		return nil, fmt.Errorf("parse frontmatter: %w", err)
	}
	root, err := headerMapping(&doc)
	if err != nil {
		return nil, err
	}
	meta, err := metadataMapping(root)
	if err != nil {
		return nil, err
	}
	current, found, err := mappingString(meta, "version")
	if err != nil {
		return nil, err
	}
	if found {
		if current != version {
			return nil, fmt.Errorf("metadata.version %q differs from --version %q", current, version)
		}
		return src, nil
	}
	meta.Content = append(meta.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "version"},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: version, Style: yaml.DoubleQuotedStyle},
	)
	encoded, err := encodeHeader(&doc)
	if err != nil {
		return nil, err
	}
	out := append([]byte("---\n"), encoded...)
	out = append(out, "---"...)
	return append(out, src[closingDelimiterEnd(src, body):]...), nil
}

// headerMapping returns the top-level mapping of a decoded frontmatter
// header. An empty or comment-only header gains an empty mapping, so a skill
// whose frontmatter declares nothing still receives metadata.version.
func headerMapping(doc *yaml.Node) (*yaml.Node, error) {
	if doc.Kind == 0 {
		doc.Kind = yaml.DocumentNode
	}
	if len(doc.Content) == 0 {
		doc.Content = []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, errors.New("frontmatter is not a mapping")
	}
	return root, nil
}

// metadataMapping returns the metadata mapping of root, appending an empty one
// when the key is absent.
func metadataMapping(root *yaml.Node) (*yaml.Node, error) {
	if v := mappingValue(root, "metadata"); v != nil {
		if v.Kind != yaml.MappingNode {
			return nil, errors.New("metadata is not a mapping")
		}
		return v, nil
	}
	meta := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	root.Content = append(root.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "metadata"},
		meta,
	)
	return meta, nil
}

// mappingString returns the string value of key in m and whether the key is
// present. A present value that is not a string scalar, such as the integer
// in `version: 1`, is an error.
func mappingString(m *yaml.Node, key string) (string, bool, error) {
	v := mappingValue(m, key)
	if v == nil {
		return "", false, nil
	}
	if v.Kind != yaml.ScalarNode || v.Tag != "!!str" {
		return "", true, fmt.Errorf("metadata.%s is not a string", key)
	}
	return v.Value, true, nil
}

// mappingValue returns the value node of key in mapping m, or nil.
func mappingValue(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// encodeHeader marshals a frontmatter document with the two-space indent that
// `podium artifact scaffold` writes. Encode and Close fail only on a node
// yaml.v3 cannot represent, which a node it decoded never is, so no test
// reaches the error branches.
func encodeHeader(doc *yaml.Node) ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, fmt.Errorf("encode frontmatter: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("encode frontmatter: %w", err)
	}
	return buf.Bytes(), nil
}

// closingDelimiterEnd returns the offset just past the closing "---" of src.
// body is the suffix of src that manifest.SplitFrontmatter returned, which
// drops the CR and LF bytes after the delimiter, so stepping back over those
// bytes from the start of body lands on the delimiter's end. Reusing the
// parser's split keeps import and the registry agreed on where the header
// ends.
func closingDelimiterEnd(src, body []byte) int {
	end := len(src) - len(body)
	for end > 0 && (src[end-1] == '\n' || src[end-1] == '\r') {
		end--
	}
	return end
}

// writeImportedSkill writes one planned skill directory under target.
func writeImportedSkill(target string, p importedSkill) error {
	dest := filepath.Join(target, p.id)
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dest, "SKILL.md"), p.skill, 0o644); err != nil {
		return err
	}
	for rel, body := range p.resources {
		full := filepath.Join(dest, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(full, body, 0o644); err != nil {
			return err
		}
	}
	return nil
}
