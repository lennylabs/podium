package adapter

import (
	"context"
	"path"
	"sort"
	"strings"

	"github.com/lennylabs/podium/internal/yamlsafe"
	"github.com/lennylabs/podium/pkg/manifest"
)

// ClaudeCode is the adapter for the Anthropic Claude Code CLI (§6.7).
// Outputs:
//
//   - .claude/agents/<name>.md          for type: agent
//   - .claude/skills/<name>/SKILL.md    for type: skill (agentskills.io layout)
//   - .claude/skills/<name>/<resource>  for skill bundled resources
//   - .claude/rules/<name>.md           for type: rule
//   - .claude/podium/<artifact-id>/...  for agent bundled resources and
//     extension types
//
// A skill whose invocation is user carries disable-model-invocation: true in
// its SKILL.md. Frontmatter mapping follows the §6.7.1 capability matrix.
type ClaudeCode struct{}

// ID returns "claude-code".
func (ClaudeCode) ID() string { return "claude-code" }

// Adapt translates src into the Claude Code layout. Outputs are sorted
// alphabetically for golden-file stability.
func (c ClaudeCode) Adapt(ctx context.Context, src Source) ([]File, error) {
	ty := frontmatterType(src.ArtifactBytes)
	// §4.4.2 — the document-level source: declares the default trust region
	// for the manifest's prose. For a skill it lives in ARTIFACT.md while the
	// prose lives in SKILL.md, so it is read from ARTIFACT.md for every type.
	source := documentSource(src.ArtifactBytes)
	out := []File{}
	name := lastSegmentClaude(src.ArtifactID)

	switch ty {
	case "skill":
		skillRoot := path.Join(".claude", "skills", name)
		if len(src.SkillBytes) > 0 {
			// Spec: §4.3.4, §6.7: skillMarkdown derives compatibility like
			// every SKILL.md writer and adds disable-model-invocation for a
			// user-invoked skill, and withClaudeWhenToUse writes the resolved
			// when_to_use at the top level, where Claude Code reads it. Both run before the §4.4.2 provenance
			// rewrite, so the rewrite sees the final frontmatter.
			skill := withClaudeWhenToUse(skillMarkdown(src, controlFrontmatter), src)
			// §4.4.2 — rewrite imported provenance blocks into
			// Claude Code <untrusted-data> regions so the host
			// can apply differential trust at read time.
			out = append(out, File{Path: path.Join(skillRoot, "SKILL.md"), Content: rewriteProvenanceForClaude(skill, source)})
		}
		for rel, data := range src.Resources {
			out = append(out, File{Path: path.Join(skillRoot, rel), Content: data})
		}
	// §4.4.2 — every type's materialized body has its imported
	// provenance blocks rewritten into Claude Code <untrusted-data>
	// regions, not just skills, so the prompt-injection defense covers
	// every body the harness reads. rewriteProvenanceForClaude only
	// touches imported blocks, so passing the full ARTIFACT.md
	// (frontmatter included) is a no-op when none are present.
	case "rule":
		// A Claude Code rule file carries the rule prose under Claude-native
		// scoping frontmatter (paths for glob, description for auto). The
		// Podium-internal fields (type, version, rule_mode, rule_globs, ...) are
		// catalog metadata, not Claude Code rule fields, so they are dropped.
		// Provenance markers in the body are rewritten to <untrusted-data>
		// regions (§4.4.2).
		out = append(out, File{
			Path:    path.Join(".claude", "rules", name+".md"),
			Content: rewriteProvenanceForClaude(claudeRuleBody(src), source),
		})
	case "agent":
		out = append(out, File{
			Path:    path.Join(".claude", "agents", name+".md"),
			Content: rewriteProvenanceForClaude(src.ArtifactBytes, source),
		})
		for rel, data := range src.Resources {
			out = append(out, File{
				Path:    path.Join(".claude", "podium", src.ArtifactID, rel),
				Content: data,
			})
		}
	case "hook":
		// §6.7 — a hook config-merges its registration into the shared
		// settings.json; bundled scripts materialize to the harness-neutral
		// .podium/resources/<id>/ bucket and the merged command references them.
		return hookConfigOut(".claude/settings.json", hookFragmentJSON(claudeHooks, src), src), nil
	case "mcp-server":
		return []File{{Path: ".mcp.json", Op: OpMergeJSON, Content: mcpFragmentJSON(src)}}, nil
	default:
		// Spec: §4.1, §6.7 — extension types land under .claude/podium/<id>/
		// with the canonical layout. A workspace-overlay artifact of a
		// removed type (command, context) reaches this arm too, because the
		// overlay applies no ingest refusal.
		out = append(out, File{
			Path:    path.Join(".claude", "podium", src.ArtifactID, "ARTIFACT.md"),
			Content: rewriteProvenanceForClaude(src.ArtifactBytes, source),
		})
		out = appendResources(out, path.Join(".claude", "podium", src.ArtifactID), src.Resources)
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// frontmatterType extracts the type field from the leading YAML
// frontmatter block of an ARTIFACT.md without paying for the full
// manifest parser. Returns "" when the frontmatter is missing.
func frontmatterType(src []byte) string {
	s := string(src)
	if !strings.HasPrefix(s, "---\n") && !strings.HasPrefix(s, "---\r\n") {
		return ""
	}
	end := strings.Index(s[3:], "\n---")
	if end < 0 {
		return ""
	}
	fm := s[3 : 3+end]
	var holder struct {
		Type string `yaml:"type"`
	}
	if err := yamlsafe.Unmarshal([]byte(fm), &holder); err != nil {
		return ""
	}
	return holder.Type
}

// documentSource extracts the §4.4.2 document-level `source:` provenance
// field from the leading frontmatter of an ARTIFACT.md, using the same
// lightweight parse as frontmatterType. Returns "" when absent or
// unparseable.
func documentSource(src []byte) string {
	s := string(src)
	if !strings.HasPrefix(s, "---\n") && !strings.HasPrefix(s, "---\r\n") {
		return ""
	}
	end := strings.Index(s[3:], "\n---")
	if end < 0 {
		return ""
	}
	fm := s[3 : 3+end]
	var holder struct {
		Source string `yaml:"source"`
	}
	if err := yamlsafe.Unmarshal([]byte(fm), &holder); err != nil {
		return ""
	}
	return holder.Source
}

func lastSegmentClaude(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

// claudeRuleBody renders a Claude Code rule file: the rule prose under the
// Claude-native scoping frontmatter Claude Code documents for `.claude/rules/`.
// Only `paths:` is a native rules field, and it is a YAML list of globs, so a
// glob rule writes `paths:` from rule_globs (comma-split). always, auto, and
// explicit carry no scoping key: a `.claude/rules/` file without `paths:` loads
// at launch like CLAUDE.md, which is native for always and the load-always
// fallback for auto and explicit (Claude Code has no description-attach or
// mention-only rule mode). The Podium-internal frontmatter is dropped. On a
// parse error the raw ARTIFACT.md is returned so nothing is silently lost.
func claudeRuleBody(src Source) []byte {
	art, err := manifest.ParseArtifact(src.ArtifactBytes)
	if err != nil || art == nil {
		return src.ArtifactBytes
	}
	var fm strings.Builder
	if art.RuleMode == manifest.RuleModeGlob && art.RuleGlobs != "" {
		fm.WriteString("paths:\n")
		// Spec: §6.7 (Encoding): a glob is author text, so it is encoded; a
		// quote or a line break in it would otherwise add frontmatter keys.
		for _, g := range splitGlobs(art.RuleGlobs) {
			fm.WriteString("  - " + yamlDoubleQuote(g) + "\n")
		}
	}
	var b strings.Builder
	if fm.Len() > 0 {
		b.WriteString("---\n")
		b.WriteString(fm.String())
		b.WriteString("---\n\n")
	}
	b.WriteString(art.Body)
	return []byte(b.String())
}

// splitGlobs splits a comma-separated rule_globs string into trimmed,
// non-empty patterns for the Claude Code `paths:` list.
func splitGlobs(globs string) []string {
	var out []string
	for _, g := range strings.Split(globs, ",") {
		if g = strings.TrimSpace(g); g != "" {
			out = append(out, g)
		}
	}
	return out
}
