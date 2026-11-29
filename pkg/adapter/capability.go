package adapter

import (
	"fmt"
	"sort"
	"strings"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/spi"
)

// This file encodes the spec §6.7.1 capability matrix as a production data
// structure "maintained alongside the adapters" (§6.7.1 mitigation 2), and
// the queries the ingest lint (§6.7.1 / §4.3.5) and the §6.9
// "Adapter cannot translate an artifact" materialization guard run against
// it. The matrix and the documented core feature set (§6.7.1 mitigation 1)
// share a single source so they cannot drift apart.

// Support is the per-(field, harness) capability level from the §6.7.1
// matrix: ✓ native, ⚠ fallback, ✗ unsupported.
type Support int

// Support levels, mirroring the §6.7.1 legend.
const (
	// SupportNative is ✓: the adapter maps the field to a native harness
	// equivalent. No lint diagnostic.
	SupportNative Support = iota
	// SupportFallback is ⚠: the adapter emits a degraded fallback. The
	// capability lint warns when an artifact's target_harnesses names a
	// harness whose cell is ⚠.
	SupportFallback
	// SupportUnsupported is ✗: the harness has no equivalent. The
	// capability lint errors when an artifact's target_harnesses names a
	// harness whose cell is ✗, and §6.9 fails materialization for it.
	SupportUnsupported
)

// firstClassHarnessOrder is the column order of the §6.7.1 capability
// matrix. The capability rows below carry one Support per harness in this
// order.
var firstClassHarnessOrder = []string{
	"claude-code", "claude-desktop", "claude-cowork",
	"cursor", "codex", "opencode", "gemini", "pi", "hermes",
}

// harnessColumn maps a harness ID to its column index in
// firstClassHarnessOrder.
var harnessColumn = func() map[string]int {
	m := make(map[string]int, len(firstClassHarnessOrder))
	for i, h := range firstClassHarnessOrder {
		m[h] = i
	}
	return m
}()

// Capability identifies one row of the §6.7.1 matrix: a canonical field,
// optionally qualified by a value. Plain fields leave Value empty; the
// rule_mode modes (always / glob / auto / explicit) are distinct rows, so
// they set Value.
type Capability struct {
	Field string
	Value string
}

// String renders the capability the way the spec rows name it, e.g.
// "sandbox_profile" or "rule_mode: glob".
func (c Capability) String() string {
	if c.Value != "" {
		return c.Field + ": " + c.Value
	}
	return c.Field
}

// capabilityMatrix transcribes spec §6.7.1 verbatim. Each value is one
// Support per harness in firstClassHarnessOrder, decoded from a 9-rune
// string so the source reads like the spec table: N native (✓),
// F fallback (⚠), X unsupported (✗).
//
//	column order: claude-code claude-desktop claude-cowork cursor codex
//	              opencode gemini pi hermes
var capabilityMatrix = map[Capability][]Support{
	// Type materialization (§6.7): can the harness materialize this artifact
	// type at project scope? rule and hook are graded by their dedicated rows.
	{Field: "type", Value: "skill"}:      row("NXXNNNNNX"),
	{Field: "type", Value: "agent"}:      row("NXXNNNNXX"),
	{Field: "type", Value: "mcp-server"}: row("NXXNNNNXX"),
	// Frontmatter-field fidelity, exercised on a type: agent carrier: does the
	// field survive the harness's agent output? Pass-through .md preserves
	// everything; the Codex TOML translation keeps only name/description; a
	// harness with no agent surface drops the field.
	{Field: "description"}:      row("NXXNNNNXX"),
	{Field: "mcpServers"}:       row("NXXNXNNXX"),
	{Field: "delegates_to"}:     row("NXXNXNNXX"),
	{Field: "requiresApproval"}: row("NXXNXNNXX"),
	{Field: "sandbox_profile"}:  row("NXXNXNNXX"),
	// rule_mode (type: rule). Native per-file scoping is the discriminator.
	// Cursor and Hermes write .mdc and support every mode natively. Claude Code
	// writes .claude/rules/ files: always is native (load-at-launch), glob is
	// native via the `paths:` list, and auto/explicit fall back to load-always
	// (Claude Code has no description-attach or mention-only rule mode). The
	// AGENTS.md/GEMINI.md inject harnesses support always natively and degrade
	// glob/auto/explicit to the always-loaded block. Cowork has no project-scope
	// rule surface (it consumes rules through the published Claude marketplace),
	// so every mode is ✗.
	{Field: "rule_mode", Value: "always"}:   row("NXXNNNNNN"),
	{Field: "rule_mode", Value: "glob"}:     row("NXXNFFFFN"),
	{Field: "rule_mode", Value: "auto"}:     row("FXXNFFFFN"),
	{Field: "rule_mode", Value: "explicit"}: row("FXXNFFFFN"),
	// hook_event (type: hook). Config-merge harnesses translate the §4.3.5
	// event to a native event: claude-code, codex, and gemini cover the common
	// events (✓); Cursor exposes only per-category subtype events, so it covers a
	// subset (⚠). The no-hook harnesses (claude-desktop, opencode, pi, hermes)
	// are unsupported (✗), as is cowork, whose hooks ship through the published
	// Claude marketplace rather than a project-scope surface.
	{Field: "hook_event"}: row("NXXFNXNXX"),
	// invocation: user (type: skill). ✓ where the adapter writes the harness's
	// user-only skill control (disable-model-invocation on claude-code,
	// cursor, and pi; agents/openai.yaml on codex), ⚠ where it writes the
	// harness's native command file instead (opencode, gemini), and ✗ where
	// the harness has no project-scope skill surface. Every ✗ cell is also ✗
	// in the skill type row, so the row adds no §6.9 guard failure.
	{Field: "invocation", Value: "user"}: row("NXXNNFFNX"),
}

// row decodes a 9-rune capability string into per-harness Support values.
// It panics on a malformed row so a bad edit to capabilityMatrix fails at
// package init rather than silently mis-grading a cell.
func row(s string) []Support {
	if len(s) != len(firstClassHarnessOrder) {
		panic(fmt.Sprintf("capability row %q: want %d cells, got %d", s, len(firstClassHarnessOrder), len(s)))
	}
	out := make([]Support, len(s))
	for i, r := range s {
		switch r {
		case 'N':
			out[i] = SupportNative
		case 'F':
			out[i] = SupportFallback
		case 'X':
			out[i] = SupportUnsupported
		default:
			panic(fmt.Sprintf("capability row %q: bad rune %q", s, string(r)))
		}
	}
	return out
}

// FirstClassHarnesses returns the §6.7.1 harness column order. The slice is
// a copy; callers may sort or mutate it freely.
func FirstClassHarnesses() []string {
	return append([]string(nil), firstClassHarnessOrder...)
}

// Cell returns the §6.7.1 support level for capability c on harness. ok is
// false when c is not a matrix row or harness is not a first-class harness
// (for example "none" or a custom adapter), in which case the matrix
// imposes no contract on the cell.
func Cell(c Capability, harness string) (level Support, ok bool) {
	col, hok := harnessColumn[harness]
	if !hok {
		return SupportNative, false
	}
	supports, cok := capabilityMatrix[c]
	if !cok {
		return SupportNative, false
	}
	return supports[col], true
}

// UsedCapabilities returns the §6.7.1 capability rows the artifact exercises
// that can carry a non-native cell. The artifact's type is emitted as a
// `type` capability for the types graded by a type row (skill, agent,
// mcp-server); rule and hook are graded by their dedicated rule_mode and
// hook_event rows instead. A skill whose resolved invocation is user also
// emits the `invocation: user` row. The frontmatter-field rows (mcpServers,
// delegates_to, requiresApproval, sandbox_profile) are emitted when the field
// is set.
func UsedCapabilities(art *manifest.Artifact) []Capability {
	if art == nil {
		return nil
	}
	var out []Capability
	switch art.Type {
	case manifest.TypeSkill, manifest.TypeAgent, manifest.TypeMCPServer:
		out = append(out, Capability{Field: "type", Value: string(art.Type)})
	}
	// Spec: §6.7.1, §4.3.4 — a user-invoked skill is graded by the
	// invocation: user row, so the target_harnesses lint warns on its ⚠
	// command-file fallbacks and the §6.9 guard names the row.
	if art.UserInvoked() {
		out = append(out, Capability{Field: "invocation", Value: "user"})
	}
	// spec: §6.7.1 — mcpServers is a graded frontmatter-field row (✗ for codex,
	// pi, hermes). Emit it when the agent carries it so the §6.7.1 lint and the
	// §6.9 untranslatable guard evaluate the row rather than dropping the field
	// silently.
	if len(art.MCPServers) > 0 {
		out = append(out, Capability{Field: "mcpServers"})
	}
	if len(art.DelegatesTo) > 0 {
		out = append(out, Capability{Field: "delegates_to"})
	}
	if len(art.RequiresApproval) > 0 {
		out = append(out, Capability{Field: "requiresApproval"})
	}
	if art.SandboxProfile != "" {
		out = append(out, Capability{Field: "sandbox_profile"})
	}
	if art.Type == manifest.TypeRule {
		// spec: §6.7.1 / §4.3 — an unset rule_mode is a valid ingest; the §4.3
		// default is always, and the adapter defaults it to always only later,
		// after the §6.9 guard runs (pkg/adapter/builtins.go). Emit the default
		// always cell so an unset-mode rule presents the same rule_mode: always
		// capability as an explicit one and TranslationError evaluates it.
		mode := string(art.RuleMode)
		if mode == "" {
			mode = string(manifest.RuleModeAlways)
		}
		out = append(out, Capability{Field: "rule_mode", Value: mode})
	}
	if art.Type == manifest.TypeHook && art.HookEvent != "" {
		out = append(out, Capability{Field: "hook_event"})
	}
	return out
}

// Mismatch is one non-native (field, harness) cell an artifact exercises.
type Mismatch struct {
	Capability Capability
	Harness    string
	Support    Support
}

// Evaluate returns the ⚠ and ✗ cells for every capability the artifact uses
// against every harness in harnesses, in (capability, harness) order.
// Harnesses absent from the §6.7.1 matrix are skipped: they declare their
// own coverage and impose no per-field contract here.
func Evaluate(art *manifest.Artifact, harnesses []string) []Mismatch {
	var out []Mismatch
	for _, c := range UsedCapabilities(art) {
		for _, h := range harnesses {
			level, ok := Cell(c, h)
			if !ok || level == SupportNative {
				continue
			}
			out = append(out, Mismatch{Capability: c, Harness: h, Support: level})
		}
	}
	return out
}

// CoreFeatureSet returns the §6.7.1 mitigation-1 "core feature set": the
// capability cells every built-in adapter supports natively (✓ across all
// first-class harnesses). An artifact that stays within this set
// materializes the same way on every harness. The result is sorted for a
// stable documented reference.
func CoreFeatureSet() []Capability {
	var out []Capability
	for c, supports := range capabilityMatrix {
		core := true
		for _, s := range supports {
			if s != SupportNative {
				core = false
				break
			}
		}
		if core {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Field != out[j].Field {
			return out[i].Field < out[j].Field
		}
		return out[i].Value < out[j].Value
	})
	return out
}

// InCoreFeatureSet reports whether c is a §6.7.1 core-feature-set cell
// (native on every first-class harness).
func InCoreFeatureSet(c Capability) bool {
	supports, ok := capabilityMatrix[c]
	if !ok {
		return false
	}
	for _, s := range supports {
		if s != SupportNative {
			return false
		}
	}
	return true
}

// TranslationError implements the §6.9 "Adapter cannot translate an
// artifact" failure mode for harnessID. It returns a structured error
// naming the untranslatable fields (the ✗ cells the artifact exercises for
// harnessID) and suggesting harness: none, or nil when every used field is
// translatable. harness "none" (raw output) never fails, and harnesses
// absent from the §6.7.1 matrix carry no per-field contract. An mcp-server
// whose declared name the §4.1 rule refuses fails on every other harness
// first, with MCPServerNameError.
func TranslationError(harnessID string, art *manifest.Artifact) error {
	if harnessID == "" || harnessID == "none" {
		return nil
	}
	if err := MCPServerNameError(harnessID, art); err != nil {
		return err
	}
	var unsupported []string
	for _, c := range UsedCapabilities(art) {
		if level, ok := Cell(c, harnessID); ok && level == SupportUnsupported {
			unsupported = append(unsupported, c.String())
		}
	}
	if len(unsupported) == 0 {
		return nil
	}
	sort.Strings(unsupported)
	// Structured per §9.3; the §6.10 code prefix in Message is preserved so
	// callers that match the code in the message string are unaffected.
	return &spi.Error{
		Code: "materialize.untranslatable",
		Message: fmt.Sprintf("materialize.untranslatable: adapter %q cannot translate %s; use harness: none for raw output",
			harnessID, strings.Join(unsupported, ", ")),
		Details: map[string]any{"harness": harnessID, "unsupported": unsupported},
	}
}

// MCPServerNameError refuses to materialize, for harnessID, an mcp-server
// whose declared name breaks the §4.1 MCP server name rule. Ingest refuses
// such a name, but a stored row ingested before the rule and a workspace
// overlay artifact reach a consumer unchecked, and the name is the key of the
// server's entry in the harness's shared configuration file. The error is the
// §6.9 materialize.untranslatable failure; its message holds no part of the
// name, which can hold a line break, and its constraint is the one ingest
// reports for the rule. It returns nil for any other artifact.
//
// Spec: §4.1 (MCP server names), §6.9
func MCPServerNameError(harnessID string, art *manifest.Artifact) error {
	if !manifest.MCPServerNameRefused(art) {
		return nil
	}
	return &spi.Error{
		Code: "materialize.untranslatable",
		Message: fmt.Sprintf("materialize.untranslatable: adapter %q cannot write this mcp-server name as a configuration key; "+
			"an mcp-server name is 1 to 64 ASCII letters, digits, '_', or '-'", harnessID),
		Details: map[string]any{"harness": harnessID, "constraint": layer.MCPServerNameConstraint},
	}
}

// ArtifactIDError refuses to materialize, for harnessID, a record whose
// canonical ID breaks the §4.2 control-character rule, for every harness,
// none included. Ingest refuses such an ID, but a stored row ingested before
// the rule and a workspace overlay artifact reach a consumer unchecked, and
// the consumer writes the ID into marker comments and paths. The error is the
// §6.9 materialize.untranslatable failure; its message holds no part of the
// ID. It returns nil for any other ID.
//
// Spec: §4.2 (Control characters in canonical IDs), §6.9
func ArtifactIDError(harnessID, id string) error {
	if !manifest.HasIDControlCharacter(id) {
		return nil
	}
	return &spi.Error{
		Code:    "materialize.untranslatable",
		Message: fmt.Sprintf("materialize.untranslatable: adapter %q cannot write an artifact whose canonical ID holds a control character", harnessID),
		Details: map[string]any{"harness": harnessID, "constraint": layer.IDControlCharacterConstraint},
	}
}
