package sync

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/lennylabs/podium/pkg/adapter"
)

// configFileScope labels which of the three §7.5.2 config files a value or
// profile came from. The order is the precedence order, low to high.
type configFileScope int

const (
	scopeUserGlobal configFileScope = iota
	scopeProjectShared
	scopeProjectLocal
)

// String renders the scope for the §7.5.2 collision warning.
func (s configFileScope) String() string {
	switch s {
	case scopeUserGlobal:
		return "user-global (~/.podium/sync.yaml)"
	case scopeProjectShared:
		return "project-shared (.podium/sync.yaml)"
	case scopeProjectLocal:
		return "project-local (.podium/sync.local.yaml)"
	default:
		return "unknown"
	}
}

// MergedConfig is the result of merging the §7.5.2 file scopes (user-global,
// project-shared, project-local) by per-key precedence. Defaults and Targets
// take the highest-precedence non-empty value; Profiles are an additive union
// with whole-profile overwrite on a name collision.
type MergedConfig struct {
	Defaults Defaults
	Profiles map[string]Profile
	Targets  []TargetEntry
	// ListingBudgets holds the `listing_budgets` entries of the three scopes,
	// merged by adapter value and, within an entry, per key by scope
	// precedence (§7.5.2). Entries are type-checked but not validated;
	// ListingBudgetFor validates the entry of the run's harness.
	ListingBudgets map[string]ListingBudget
	// Collisions maps a profile name defined in more than one scope to the
	// scopes that defined it, ordered low to high precedence. §7.5.2 warns
	// when such a profile is invoked.
	Collisions map[string][]configFileScope
}

// DiscoverWorkspace walks up from start until it finds a directory containing
// a `.podium/` subdirectory, mirroring how git locates `.git` (§7.5.2). It
// returns the directory holding `.podium` and true, or ("", false) when none
// is found before the filesystem root.
func DiscoverWorkspace(start string) (string, bool) {
	dir := start
	for {
		info, err := os.Stat(filepath.Join(dir, ".podium"))
		if err == nil && info.IsDir() {
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

// ConfigFileError is the error of a sync.yaml that exists and does not load
// because it cannot be read, it does not parse, its schema decode refuses
// it, or it holds a YAML anchor or alias. Such a file loads for no consumer
// of its defaults.attestation block, so podium sync refuses it as that
// block's readers do.
//
// Spec: §7.5.2 (defaults.attestation, YAML anchors and aliases)
type ConfigFileError struct {
	// Path is the file that does not load.
	Path string
	// Err is the read, parse, decode, or anchor error.
	Err error
}

// Error names the file and the failure.
func (e *ConfigFileError) Error() string { return e.Path + ": " + e.Err.Error() }

// Unwrap returns the read, parse, decode, or anchor error.
func (e *ConfigFileError) Unwrap() error { return e.Err }

// ReadConfigFile reads a SyncConfig from an explicit path. A missing file
// returns (nil, nil) so callers can treat absent scopes as empty. A file that
// cannot be read, such as one the process may not read or a directory at the
// path, or that does not parse, decode, or pass the anchor refusal, returns a
// *ConfigFileError.
func ReadConfigFile(path string) (*SyncConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, &ConfigFileError{Path: path, Err: fmt.Errorf("cannot read the file: %w", err)}
	}
	cfg := &SyncConfig{}
	if err := decodeStateYAML(data, cfg); err != nil {
		return nil, &ConfigFileError{Path: path, Err: err}
	}
	return cfg, nil
}

// LoadMergedConfig discovers the workspace by walking up from startDir, loads
// the three §7.5.2 file scopes, and merges them by per-key precedence
// (project-local > project-shared > user-global). homeDir locates the
// user-global file (`<homeDir>/.podium/sync.yaml`); tests pass an explicit
// directory. An absent scope file contributes nothing. The returned workspace
// is "" when no `.podium/` is found; only the user-global scope then applies.
func LoadMergedConfig(startDir, homeDir string) (*MergedConfig, string, error) {
	workspace, _ := DiscoverWorkspace(startDir)

	type scoped struct {
		scope configFileScope
		path  string
		cfg   *SyncConfig
	}
	var files []scoped
	if homeDir != "" {
		files = append(files, scoped{scope: scopeUserGlobal, path: filepath.Join(homeDir, ".podium", "sync.yaml")})
	}
	if workspace != "" {
		files = append(files,
			scoped{scope: scopeProjectShared, path: filepath.Join(workspace, ".podium", "sync.yaml")},
			scoped{scope: scopeProjectLocal, path: filepath.Join(workspace, ".podium", "sync.local.yaml")})
	}
	for i := range files {
		cfg, err := ReadConfigFile(files[i].path)
		if err != nil {
			return nil, workspace, err
		}
		files[i].cfg = cfg
	}

	merged := &MergedConfig{
		Profiles:       map[string]Profile{},
		ListingBudgets: map[string]ListingBudget{},
		Collisions:     map[string][]configFileScope{},
	}
	profileScopes := map[string][]configFileScope{}

	// files is ordered low to high precedence, so applying each in order lets
	// a higher-precedence non-empty value overwrite the prior one.
	for _, f := range files {
		if f.cfg == nil {
			continue
		}
		budgets, err := f.cfg.listingBudgets()
		if err != nil {
			return nil, workspace, fmt.Errorf("%s: listing_budgets: %w", f.path, err)
		}
		for id, lb := range budgets {
			merged.ListingBudgets[id] = mergeListingBudget(merged.ListingBudgets[id], lb)
		}
		mergeDefaults(&merged.Defaults, f.cfg.Defaults)
		if len(f.cfg.Targets) > 0 {
			merged.Targets = f.cfg.Targets
		}
		for name, prof := range f.cfg.Profiles {
			merged.Profiles[name] = prof
			profileScopes[name] = append(profileScopes[name], f.scope)
		}
	}
	for name, scopes := range profileScopes {
		if len(scopes) > 1 {
			merged.Collisions[name] = scopes
		}
	}
	return merged, workspace, nil
}

// mergeDefaults overlays src onto dst, keeping a non-empty src field.
func mergeDefaults(dst *Defaults, src Defaults) {
	if src.Registry != "" {
		dst.Registry = src.Registry
	}
	if src.Harness != "" {
		dst.Harness = src.Harness
	}
	if src.Target != "" {
		dst.Target = src.Target
	}
	if src.Profile != "" {
		dst.Profile = src.Profile
	}
	if src.MinServerVersion != "" {
		dst.MinServerVersion = src.MinServerVersion
	}
	if src.OnUnparseable != "" {
		dst.OnUnparseable = src.OnUnparseable
	}
}

// mergeListingBudget overlays src onto dst per key, keeping each key src sets.
// A nil field is unset; a non-nil empty Types or pointer to "" is set.
func mergeListingBudget(dst, src ListingBudget) ListingBudget {
	if src.MaxChars != nil {
		dst.MaxChars = src.MaxChars
	}
	if src.EntryOverheadChars != nil {
		dst.EntryOverheadChars = src.EntryOverheadChars
	}
	if src.MaxEntryChars != nil {
		dst.MaxEntryChars = src.MaxEntryChars
	}
	if src.Types != nil {
		dst.Types = src.Types
	}
	if src.Check != nil {
		dst.Check = src.Check
	}
	return dst
}

// Listing check values (§7.5.8).
const (
	ListingCheckOff     = "off"
	ListingCheckWarning = "warning"
	ListingCheckError   = "error"
)

// EffectiveListingBudget is a `listing_budgets` entry resolved over the §7.5.8
// defaults. MaxEntryChars 0 means unset: no per-entry report.
type EffectiveListingBudget struct {
	MaxChars           int
	EntryOverheadChars int
	MaxEntryChars      int
	Types              []string
	Check              string
}

// claudeCodeMaxEntryChars is the length at which Claude Code shortens a
// skill's description text in its listing, which is the §7.5.8 claude-code
// default for max_entry_chars.
const claudeCodeMaxEntryChars = 1536

// DefaultListingBudget returns the §7.5.8 defaults for adapterID. They are
// the same for every adapter except max_entry_chars, which is 1536 for
// claude-code and unset (0) for every other adapter.
//
// Spec: §7.5.8
func DefaultListingBudget(adapterID string) EffectiveListingBudget {
	b := EffectiveListingBudget{
		MaxChars:           8000,
		EntryOverheadChars: 5,
		MaxEntryChars:      0,
		Types:              []string{"skill"},
		Check:              ListingCheckWarning,
	}
	if adapterID == "claude-code" {
		b.MaxEntryChars = claudeCodeMaxEntryChars
	}
	return b
}

// ErrInvalidListingBudget marks a `listing_budgets` entry that §7.5.2 makes
// invalid. A sync whose harness has one exits 2.
var ErrInvalidListingBudget = errors.New("invalid listing_budgets entry")

// validateListingBudget applies the §7.5.2 validity rule to one entry: the
// adapter is registered and is not `none`, each integer key is 1 or more,
// `types` is not empty, and `check` is off, warning, or error. The keys are
// checked in schema order and the first invalid one is named.
//
// Spec: §7.5.2
func validateListingBudget(adapterID string, lb ListingBudget, reg *adapter.Registry) error {
	if adapterID == "none" {
		return fmt.Errorf("sync.yaml: listing_budgets.none: the none adapter feeds no harness listing: %w", ErrInvalidListingBudget)
	}
	if _, err := reg.Get(adapterID); err != nil {
		return fmt.Errorf("sync.yaml: listing_budgets.%s: no adapter of that name is registered: %w", adapterID, ErrInvalidListingBudget)
	}
	invalid := func(key, reason string) error {
		return fmt.Errorf("sync.yaml: listing_budgets.%s.%s: %s: %w", adapterID, key, reason, ErrInvalidListingBudget)
	}
	for _, f := range []struct {
		key string
		v   *int
	}{
		{"max_chars", lb.MaxChars},
		{"entry_overhead_chars", lb.EntryOverheadChars},
		{"max_entry_chars", lb.MaxEntryChars},
	} {
		if f.v != nil && *f.v < 1 {
			return invalid(f.key, fmt.Sprintf("%d is below 1", *f.v))
		}
	}
	if lb.Types != nil && len(lb.Types) == 0 {
		return invalid("types", "the list is empty")
	}
	if lb.Check != nil {
		switch *lb.Check {
		case ListingCheckOff, ListingCheckWarning, ListingCheckError:
		default:
			return invalid("check", fmt.Sprintf("%q is not off, warning, or error", *lb.Check))
		}
	}
	return nil
}

// ListingBudgetFor resolves the listing budget of adapterID: the §7.5.8
// defaults when m is nil or holds no entry for it, otherwise the entry over
// the defaults. An invalid entry returns an error wrapping
// ErrInvalidListingBudget. The caller passes the run's resolved harness, which
// is `none` when nothing sets one, so an entry for `none` fails a sync that
// sets no harness. A nil reg uses adapter.DefaultRegistry.
//
// Spec: §7.5.2, §7.5.8
func (m *MergedConfig) ListingBudgetFor(adapterID string, reg *adapter.Registry) (EffectiveListingBudget, error) {
	out := DefaultListingBudget(adapterID)
	if m == nil {
		return out, nil
	}
	lb, ok := m.ListingBudgets[adapterID]
	if !ok {
		return out, nil
	}
	if reg == nil {
		reg = adapter.DefaultRegistry()
	}
	if err := validateListingBudget(adapterID, lb, reg); err != nil {
		return EffectiveListingBudget{}, err
	}
	if lb.MaxChars != nil {
		out.MaxChars = *lb.MaxChars
	}
	if lb.EntryOverheadChars != nil {
		out.EntryOverheadChars = *lb.EntryOverheadChars
	}
	if lb.MaxEntryChars != nil {
		out.MaxEntryChars = *lb.MaxEntryChars
	}
	if lb.Types != nil {
		out.Types = append([]string(nil), lb.Types...)
	}
	if lb.Check != nil {
		out.Check = *lb.Check
	}
	return out, nil
}

// listingBudgetProblems validates every `listing_budgets` entry, in adapter
// order, and returns each invalid entry's message for `podium sync --check`.
// A nil reg uses adapter.DefaultRegistry.
//
// Spec: §7.5.2
func listingBudgetProblems(m *MergedConfig, reg *adapter.Registry) []string {
	if reg == nil {
		reg = adapter.DefaultRegistry()
	}
	ids := make([]string, 0, len(m.ListingBudgets))
	for id := range m.ListingBudgets {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var out []string
	for _, id := range ids {
		if err := validateListingBudget(id, m.ListingBudgets[id], reg); err != nil {
			out = append(out, err.Error())
		}
	}
	return out
}

// ResolveInput carries the sync CLI flag values. An empty string or slice
// means the flag was not given, so the next precedence level applies.
type ResolveInput struct {
	Registry string
	Target   string
	Harness  string
	Profile  string
	Include  []string
	Exclude  []string
	Types    []string
}

// Resolved is the merged outcome of CLI flags, `PODIUM_*` env vars, and the
// merged config per §7.5.2.
type Resolved struct {
	Registry string
	Target   string
	Harness  string // resolved adapter id; "none" when unset everywhere
	Profile  string // active profile name; "" when none
	Scope    ScopeFilter
	// CollisionWarning is non-empty when the invoked profile is defined in
	// more than one scope (§7.5.2). The CLI prints it to stderr.
	CollisionWarning string
}

// Resolve merges CLI flags (highest precedence), `PODIUM_*` env vars, and the
// merged config (lowest) per §7.5.2. It selects the active profile (explicit
// --profile, else defaults.profile), computes the scope (CLI lists replace the
// profile's per field), and reports a profile-name collision. env is
// os.Getenv or a test stub.
//
// spec: §7.5.2 (precedence, profile merge, collision warning).
func Resolve(in ResolveInput, merged *MergedConfig, env func(string) string) (*Resolved, error) {
	if merged == nil {
		merged = &MergedConfig{Profiles: map[string]Profile{}}
	}
	if env == nil {
		env = func(string) string { return "" }
	}
	out := &Resolved{}

	name := in.Profile
	explicit := in.Profile != ""
	if name == "" {
		name = merged.Defaults.Profile
	}
	var prof Profile
	if name != "" {
		p, ok := merged.Profiles[name]
		switch {
		case ok:
			prof = p
			out.Profile = name
			if cols := merged.Collisions[name]; len(cols) > 1 {
				out.CollisionWarning = fmt.Sprintf(
					"warning: profile %q is defined in multiple scopes (%s); the highest-precedence definition wins",
					name, joinScopes(cols))
			}
		case explicit:
			// An explicit --profile that names a missing profile is an error.
			return nil, fmt.Errorf("%w: %q", ErrProfileNotFound, name)
		default:
			// A stale defaults.profile is ignored rather than fatal.
		}
	}

	out.Registry = firstNonEmpty(in.Registry, env("PODIUM_REGISTRY"), merged.Defaults.Registry)
	out.Target = firstNonEmpty(in.Target, prof.Target, merged.Defaults.Target)
	// spec: §7.5.2 — harness resolves per key by precedence: CLI flag, then
	// PODIUM_HARNESS, then the active profile's harness, then defaults.harness,
	// then the built-in "none" adapter.
	out.Harness = firstNonEmpty(in.Harness, env("PODIUM_HARNESS"), prof.Harness, merged.Defaults.Harness, "none")
	out.Scope = ScopeFilter{
		Include: pickList(in.Include, prof.Include),
		Exclude: pickList(in.Exclude, prof.Exclude),
		Types:   pickList(in.Types, prof.Type),
	}
	return out, nil
}

// Check validates a merged config per §7.5.2 `podium sync --check` and returns
// the warnings (never errors): unresolved profile references (defaults.profile
// and per-target profile names), malformed include/exclude globs, duplicate
// target ids, profile-name collisions across scopes, and every invalid
// `listing_budgets` entry, judged against reg (nil uses
// adapter.DefaultRegistry). The returned slice is sorted for deterministic
// output and is empty when the config is clean.
//
// spec: §7.5.2 — "validate the merged config against the schema and report
// unresolved profile references, malformed globs, target collisions,
// profile-name collisions across scopes, and every invalid listing_budgets
// entry (warning, not error)".
func Check(merged *MergedConfig, reg *adapter.Registry) []string {
	if merged == nil {
		return nil
	}
	warns := listingBudgetProblems(merged, reg)

	for name, scopes := range merged.Collisions {
		if len(scopes) > 1 {
			warns = append(warns, fmt.Sprintf(
				"profile %q is defined in multiple scopes (%s); the highest-precedence definition wins",
				name, joinScopes(scopes)))
		}
	}

	if p := merged.Defaults.Profile; p != "" {
		if _, ok := merged.Profiles[p]; !ok {
			warns = append(warns, fmt.Sprintf("defaults.profile references undefined profile %q", p))
		}
	}

	for name, prof := range merged.Profiles {
		for _, g := range append(append([]string(nil), prof.Include...), prof.Exclude...) {
			if err := validateGlob(g); err != nil {
				warns = append(warns, fmt.Sprintf("profile %q: malformed glob %q (%v)", name, g, err))
			}
		}
	}

	seen := map[string]bool{}
	for _, t := range merged.Targets {
		if t.ID != "" && seen[t.ID] {
			warns = append(warns, fmt.Sprintf("target id %q is defined more than once", t.ID))
		}
		seen[t.ID] = true
		if t.Profile != "" {
			if _, ok := merged.Profiles[t.Profile]; !ok {
				warns = append(warns, fmt.Sprintf("target %q references undefined profile %q", t.ID, t.Profile))
			}
		}
		for _, g := range append(append([]string(nil), t.Include...), t.Exclude...) {
			if err := validateGlob(g); err != nil {
				warns = append(warns, fmt.Sprintf("target %q: malformed glob %q (%v)", t.ID, g, err))
			}
		}
	}

	sort.Strings(warns)
	return warns
}

// MultiTargetPlan is one resolved entry from a §7.5.2 `targets:` list. Each
// plan runs as an independent sync with its own target, scope, and lock. Kind
// selects the output format: "workspace" materializes the project-files layout
// (the Profile and Scope fields apply), and "marketplace" renders the git-repo
// distribution layout (§7.8) (the Harnesses, Git, CommitMessage, Plugins, and
// Identity fields apply). Workflow is the per-target prepare/publish command
// lists, carried for either kind (§7.5.2).
type MultiTargetPlan struct {
	ID       string
	Kind     string
	Registry string
	Target   string

	// Workspace-kind fields. Harness and Scope drive the project-files
	// materialization; Profile records the named profile for the run summary.
	Harness string
	Profile string
	Scope   ScopeFilter

	// Marketplace-kind fields. Identity is the §4.6 effective-view principal
	// resolved against defaults.identity, the documentary publishing identity
	// whose visibility defines what reaches the marketplace.
	Harnesses     []string
	Git           GitRemote
	CommitMessage string
	Plugins       []PluginFilter
	Identity      string

	// Workflow is the per-target prepare/publish command lists, available to
	// either kind (§7.5.2).
	Workflow Workflow
}

// Target kinds (§7.5.2). The empty value defaults to KindWorkspace.
const (
	KindWorkspace   = "workspace"
	KindMarketplace = "marketplace"
)

// PlanInput carries the CLI-level inputs the multi-target plan needs beyond the
// config file: the registry override (the --registry flag), the workspace the
// --config file lives in (for relative registry resolution), and whether the run
// requested the watch mode (§7.5.4). A `kind: marketplace` target rejects the
// watch mode, so PlanMultiTarget needs to see it to enforce the §7.5.2 rule.
//
// The ephemeral overrides (§7.5.5) reach the multi-target path through no field:
// `podium sync override` operates on a single target directory's lock file and
// never reads a `targets:` list, so it cannot carry a marketplace target, and the
// §7.5.2 rejection of an override on a marketplace entry is satisfied by the
// absence of a config surface that pairs the two.
type PlanInput struct {
	RegistryOverride string
	Workspace        string
	Watch            bool
}

// PlanMultiTarget resolves every entry in cfg.Targets into a runnable plan
// (§7.5.2 multi-target). Per entry the registry is the --config-shared registry:
// in.RegistryOverride (the --registry flag, else PODIUM_REGISTRY) or else
// defaults.registry, resolved against in.Workspace. The entry's kind selects
// the rest of the resolution.
//
// A `kind: workspace` entry (the default for an empty kind) resolves the harness
// (the entry's harness then defaults.harness then "none") and the scope (the
// named profile merged with any inline lists, or the inline lists directly).
//
// A `kind: marketplace` entry resolves the marketplace payload (the harness set,
// the git remote and branch, the commit message, the plugins, and the publishing
// identity inherited from defaults.identity) and skips the workspace scope
// resolution, so it does not become an empty-scope "none" workspace plan.
//
// PlanMultiTarget validates each entry against its kind before resolving it: a
// `kind: workspace` entry rejects the marketplace fields, and a `kind:
// marketplace` entry rejects the workspace scope fields and the watch mode
// (in.Watch). A marketplace harness set naming a non-publish harness (opencode
// or none) is rejected. A target with no resolvable directory, an unresolved
// profile reference, or a kind violation is an error.
//
// spec: §7.5.2 — "podium sync --config <path> iterates targets: and runs one
// sync per entry; each target writes its own lock".
func PlanMultiTarget(cfg *SyncConfig, in PlanInput) ([]MultiTargetPlan, error) {
	if cfg == nil || len(cfg.Targets) == 0 {
		return nil, fmt.Errorf("sync --config: no targets: defined")
	}
	registry := firstNonEmpty(in.RegistryOverride, cfg.Defaults.Registry)
	if registry == "" {
		return nil, ErrNoRegistry
	}
	registry = ResolveRegistryPath(in.Workspace, registry)

	plans := make([]MultiTargetPlan, 0, len(cfg.Targets))
	for _, entry := range cfg.Targets {
		kind := entry.Kind
		if kind == "" {
			kind = KindWorkspace
		}
		if err := validateTargetKind(kind, entry, in); err != nil {
			return nil, err
		}
		target := firstNonEmpty(entry.Target, cfg.Defaults.Target)
		if target == "" {
			return nil, fmt.Errorf("sync --config: target %q has no target directory", entry.ID)
		}

		plan := MultiTargetPlan{
			ID:       entry.ID,
			Kind:     kind,
			Registry: registry,
			Target:   target,
			Workflow: entry.Workflow,
		}
		switch kind {
		case KindMarketplace:
			// A marketplace entry skips the workspace targetScope resolution so it
			// does not become an empty-scope "none" workspace plan (§7.5.2).
			plan.Harnesses = entry.Harnesses
			plan.Git = entry.Git
			plan.CommitMessage = entry.CommitMessage
			plan.Plugins = entry.Plugins
			plan.Identity = firstNonEmpty(entry.Identity, cfg.Defaults.Identity)
		default:
			scope, err := targetScope(entry, cfg)
			if err != nil {
				return nil, err
			}
			plan.Harness = firstNonEmpty(entry.Harness, cfg.Defaults.Harness, "none")
			plan.Profile = entry.Profile
			plan.Scope = scope
		}
		plans = append(plans, plan)
	}
	return plans, nil
}

// validateTargetKind enforces the §7.5.2 per-kind field rules: a kind: workspace
// entry rejects the marketplace fields, and a kind: marketplace entry rejects the
// workspace scope fields and the watch mode. A marketplace harness set naming a
// non-publish harness (opencode or none) is rejected via
// adapter.EmitterForHarness. workflow is accepted on both kinds. Every rejection
// maps to config.invalid (§6.10).
//
// The §7.5.2 rejection of an ephemeral override (§7.5.5) on a marketplace entry
// needs no check here: `podium sync override` operates on a single target
// directory and never routes through this path, so no config surface pairs an
// override with a marketplace target.
func validateTargetKind(kind string, entry TargetEntry, in PlanInput) error {
	switch kind {
	case KindWorkspace:
		if len(entry.Harnesses) > 0 || entry.Git != (GitRemote{}) ||
			entry.CommitMessage != "" || entry.Identity != "" || len(entry.Plugins) > 0 {
			return fmt.Errorf("%w: target %q is kind: workspace but sets marketplace fields (harnesses, git, commit_message, identity, or plugins)",
				ErrConfigInvalid, entry.ID)
		}
	case KindMarketplace:
		if entry.Profile != "" || len(entry.Include) > 0 || len(entry.Exclude) > 0 ||
			len(entry.Type) > 0 || entry.Harness != "" {
			return fmt.Errorf("%w: target %q is kind: marketplace but sets workspace scope fields (harness, profile, include, exclude, or type)",
				ErrConfigInvalid, entry.ID)
		}
		if in.Watch {
			return fmt.Errorf("%w: target %q is kind: marketplace and cannot run under --watch (§7.5.4)",
				ErrConfigInvalid, entry.ID)
		}
		for _, h := range entry.Harnesses {
			if _, err := adapter.EmitterForHarness(h); err != nil {
				return fmt.Errorf("%w: target %q harness %q is not a publish target (opencode and none have no git-repo distribution): %w",
					ErrConfigInvalid, entry.ID, h, err)
			}
		}
		if err := ValidatePluginNames(entry.ID, entry.Plugins); err != nil {
			return err
		}
	default:
		return fmt.Errorf("%w: target %q has unknown kind %q (want workspace or marketplace)",
			ErrConfigInvalid, entry.ID, kind)
	}
	return nil
}

// targetScope resolves one TargetEntry's scope: the named profile's lists
// (when entry.Profile is set) with any inline list overriding per field, or
// the inline lists alone.
func targetScope(entry TargetEntry, cfg *SyncConfig) (ScopeFilter, error) {
	var base Profile
	if entry.Profile != "" {
		p, ok := cfg.Profiles[entry.Profile]
		if !ok {
			return ScopeFilter{}, fmt.Errorf("%w: %q (target %q)", ErrProfileNotFound, entry.Profile, entry.ID)
		}
		base = p
	}
	return ScopeFilter{
		Include: pickList(entry.Include, base.Include),
		Exclude: pickList(entry.Exclude, base.Exclude),
		Types:   pickList(entry.Type, base.Type),
	}, nil
}

// firstNonEmpty returns the first non-empty argument, or "".
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// pickList returns primary when it has entries, else fallback. §7.5.2: a CLI
// (or per-target inline) list replaces the profile's list rather than
// appending.
func pickList(primary, fallback []string) []string {
	if len(primary) > 0 {
		return primary
	}
	return fallback
}

// joinScopes renders the collision scopes for the §7.5.2 warning.
func joinScopes(scopes []configFileScope) string {
	parts := make([]string, len(scopes))
	for i, s := range scopes {
		parts[i] = s.String()
	}
	return strings.Join(parts, ", ")
}
