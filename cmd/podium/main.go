// Command podium is the unified Podium CLI. The `sync` subcommand
// materializes the caller's effective view through a HarnessAdapter
// (spec §13.11); `init`, `login`, `layer`, `lint`, `search`,
// `domain`, `artifact`, `admin`, `status`, and `profile` cover the
// rest of the read + author surface. Run `podium help` for the
// full list.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/lennylabs/podium/internal/buildinfo"
	"github.com/lennylabs/podium/pkg/adapter"
	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/identity"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/lint"
	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/materialize"
	overlaypkg "github.com/lennylabs/podium/pkg/overlay"
	"github.com/lennylabs/podium/pkg/registry/filesystem"
	"github.com/lennylabs/podium/pkg/sync"
	"github.com/lennylabs/podium/pkg/version"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	installClientFloorFor(os.Args[1])
	// Spec: §13.12 (Cryptography profile) — an invalid profile refuses
	// every command but version and help before it reads another setting.
	if err := checkCryptoProfile(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	switch os.Args[1] {
	case "serve":
		os.Exit(serveCmd(os.Args[2:]))
	case "config":
		os.Exit(configCmd(os.Args[2:]))
	case "cache":
		os.Exit(cacheCmd(os.Args[2:]))
	case "import":
		os.Exit(importCmd(os.Args[2:]))
	case "sync":
		os.Exit(syncCmd(os.Args[2:]))
	case "lint":
		os.Exit(lintCmd(os.Args[2:]))
	case "search":
		os.Exit(searchCmd(os.Args[2:]))
	case "overlap":
		os.Exit(overlapCmd(os.Args[2:]))
	case "usage":
		os.Exit(usageCmd(os.Args[2:]))
	case "domain":
		os.Exit(domainCmd(os.Args[2:]))
	case "artifact":
		os.Exit(artifactCmd(os.Args[2:]))
	case "init":
		os.Exit(initCmd(os.Args[2:]))
	case "profile":
		os.Exit(profileCmd(os.Args[2:]))
	case "layer":
		os.Exit(layerCmd(os.Args[2:]))
	case "impact":
		os.Exit(impactCmd(os.Args[2:]))
	case "admin":
		os.Exit(adminCmd(os.Args[2:]))
	case "login":
		os.Exit(loginCmd(os.Args[2:]))
	case "logout":
		os.Exit(logoutCmd(os.Args[2:]))
	case "status":
		os.Exit(statusCmd(os.Args[2:]))
	case "attest":
		os.Exit(attestCmd(os.Args[2:]))
	case "sign":
		os.Exit(signCmd(os.Args[2:]))
	case "output":
		os.Exit(outputCmd(os.Args[2:]))
	case "verify":
		os.Exit(verifyCmd(os.Args[2:]))
	case "quota":
		os.Exit(quotaCmd(os.Args[2:]))
	case "version", "-v", "--version":
		for _, line := range versionLines() {
			fmt.Println(line)
		}
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n%s", os.Args[1], usage)
		os.Exit(2)
	}
}

// setUsage attaches a description to the FlagSet's --help output. The
// FlagSet's Name() supplies the subcommand path; description is the one-
// line summary mirrored from the top-level help block.
func setUsage(fs *flag.FlagSet, description string) {
	fs.Usage = func() {
		out := fs.Output()
		_, _ = fmt.Fprintf(out, "podium %s - %s\n\nFlags:\n", fs.Name(), description)
		fs.PrintDefaults()
	}
}

// printGroupHelp writes a help block for a dispatcher group to stdout.
func printGroupHelp(group, description string, items [][2]string) {
	fprintGroupHelp(os.Stdout, group, description, items)
}

// fprintGroupHelp is the testable form: writes the group help block to w.
func fprintGroupHelp(w io.Writer, group, description string, items [][2]string) {
	_, _ = fmt.Fprintf(w, "podium %s - %s\n\nSubcommands:\n", group, description)
	width := 0
	for _, it := range items {
		if l := len(it[0]); l > width {
			width = l
		}
	}
	for _, it := range items {
		_, _ = fmt.Fprintf(w, "  %-*s  %s\n", width, it[0], it[1])
	}
}

// isHelpArg returns true when s is one of the recognized help tokens.
func isHelpArg(s string) bool {
	return s == "help" || s == "-h" || s == "--help"
}

// parseExit translates a non-nil fs.Parse error into an exit code:
// 0 when --help was requested (flag.ErrHelp), 2 for any other parse
// failure. The flag package already printed the usage or error message
// to fs.Output().
func parseExit(err error) int {
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	return 2
}

// parseOperands parses args into fs and returns every positional, in the order
// given, while tolerating flags written among them. It is the list form of
// parsePositional.
//
// Without it, `podium layer reorder a b --registry URL` stops parsing at "a",
// so --registry keeps its environment default and the flag and its value are
// carried into fs.Args(). A command that forwards fs.Args() as data then sends
// them as operands: the reorder request named "--registry" and the URL as two
// of the layers to sequence.
func parseOperands(fs *flag.FlagSet, args []string) ([]string, error) {
	var operands []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return operands, nil
		}
		operands = append(operands, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

// parsePositional parses args into fs while tolerating the command's positional
// argument anywhere among the flags, and reports how many positionals were
// given. The count matters: a command may take an empty operand as meaningful,
// as `podium search --type rule ""` does to browse a type, and a sentinel
// empty string cannot tell that apart from an operand nobody supplied.
//
// It returns the first positional and the total count. A command taking exactly
// one argument rejects n != 1; one taking an optional argument checks n == 0.
func parsePositional(fs *flag.FlagSet, args []string) (pos string, n int, err error) {
	ops, err := parseOperands(fs, args)
	if err != nil {
		return "", 0, err
	}
	if len(ops) == 0 {
		return "", 0, nil
	}
	return ops[0], len(ops), nil
}

// parseNoOperands parses args into fs for a command that takes no
// positional argument, and returns the exit code of a parse failure or of a
// leftover argument, having written the reason, or -1 when the parse
// succeeds. flag.Parse stops at the first argument that is neither a flag
// nor a flag's value, so without the check a pasted value that a shell
// split in two would drop every flag after the split without an error.
//
// Spec: §7.3.1 (Layer CLI)
func parseNoOperands(fs *flag.FlagSet, args []string) int {
	if err := fs.Parse(args); err != nil {
		return parseExit(err)
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(fs.Output(), "error: unexpected argument %q; %s takes no positional argument, so the flags after it were not read\n", fs.Arg(0), fs.Name())
		return 2
	}
	return -1
}

const usage = `usage: podium <command> [flags]

Commands:
  serve               Run the standalone registry server in-process.
  config show         Print the resolved server configuration with sources.
  cache prune         Remove content-cache buckets older than N days.
  cache reset-revisions
                      Delete the revision marks podium-mcp keeps for latest loads.
  import              Normalize a directory of skills into a layer of plain skill directories.
  sync                Materialize the caller's effective view through a HarnessAdapter.
  sync override       Add or remove ephemeral artifact toggles.
  sync save-as        Capture the current target state as a sync.yaml profile.
  lint                Validate manifests in a filesystem-source registry.
  attest              Write the subjects an author attestation of a layer signs.
  attest init         Write the GitHub Actions workflow that signs this repository's layers.
  attest import       Copy signed bundles into a layer's attestation directory and prune it.
  attest check        Compare a layer's attestation directory with its packages.
  search              Hybrid search over artifacts (registry HTTP API).
  overlap             Report description overlap across every layer you can see (registry HTTP API).
  usage               Report artifact loads, syncs, and search hits per artifact, per layer, and for the catalog (registry HTTP API).
  domain show         Show a domain map.
  domain search       Hybrid search over domains.
  domain analyze      Print domain-discovery metrics and split/fold candidates for a subtree.
  artifact show       Print an artifact's manifest body and frontmatter.
  artifact scaffold   Write a new artifact directory at a path on disk.
  init                Write ~/.podium/sync.yaml or ./.podium/sync.yaml.
  profile edit        Add or remove patterns on a sync.yaml profile.
  layer register      Register a layer with the registry.
  layer list          List registered layers.
  layer reorder       Re-sequence the layer list.
  layer unregister    Remove a layer.
  layer reingest      Trigger a fresh ingest for a layer.
  layer update        Patch a registered layer's mutable fields.
  layer watch         Poll a layer's source on an interval.
  impact              List artifacts that depend on a given artifact.
  admin erase         GDPR right-to-be-forgotten on the local audit log.
  admin retention     Apply audit retention policies to the local audit log.
  admin reembed       Re-run vector embeddings against the configured registry.
  admin rebuild-overlap  Recompute the semantic overlap records of every served artifact.
  admin grant         Grant tenant admin role to a user.
  admin revoke        Revoke tenant admin role from a user.
  admin show-effective  Print the per-layer visibility for a user identity.
  admin runtime register  Write a trusted runtime signing key into the registry's keys file.
  admin migrate-to-standard  Pump standalone state (SQLite + filesystem) into a standard deployment (Postgres + S3).
  login               Run the OAuth Device Code flow and persist the token to the keychain.
  logout              Remove the cached token for the configured registry.
  status              Print a diagnostic summary of the current Podium client setup.
  sign                Sign a content hash via the configured signature provider.
  output              Manage the output record of a destination (release).
  verify              Verify a signature envelope against a content hash.
  quota               Print the tenant's quotas and current usage.
  version             Print the podium version.
  help                Print this message.
`

// syncLockStaleAfter is the PODIUM_LOCK_STALE_AFTER that syncCmd read at
// the start of the process.
var syncLockStaleAfter time.Duration

func syncCmd(args []string) int {
	// Spec: §6.6.2 (Locking), §13.12 — PODIUM_LOCK_STALE_AFTER is checked
	// at the start of the process, whatever the policy.
	d, err := materialize.ReadLockStaleAfter(os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 2
	}
	syncLockStaleAfter = d
	if len(args) > 0 {
		switch args[0] {
		case "override":
			return syncOverrideCmd(args[1:])
		case "save-as":
			return syncSaveAsCmd(args[1:])
		}
	}
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	setUsage(fs, "Materialize the caller's effective view through a HarnessAdapter.")
	registry := fs.String("registry", "", "registry URL (server source) or filesystem path (required)")
	target := fs.String("target", "", "destination directory (default: current directory)")
	// §7.5.2: an unset --harness falls through to PODIUM_HARNESS, then the
	// sync.yaml harness, then the built-in "none" adapter. The default is
	// empty so an omitted flag does not pin "none" over the configured value.
	harness := fs.String("harness", "", "harness adapter (default: PODIUM_HARNESS, sync.yaml, then none)")
	dryRun := fs.Bool("dry-run", false, "resolve and report; write nothing")
	preview := fs.Bool("preview", false, "print the scope-preview aggregate counts and exit; write nothing")
	asJSON := fs.Bool("json", false, "emit a structured JSON envelope on stdout")
	watch := fs.Bool("watch", false, "rerun sync whenever the registry changes")
	check := fs.Bool("check", false, "validate the merged sync.yaml and report warnings")
	overlay := fs.String("overlay", "", "workspace overlay path watched alongside the registry")
	profile := fs.String("profile", "", "load a named scope from sync.yaml profiles")
	configPath := fs.String("config", "", "run one sync per entry in a sync.yaml targets: list")
	typeStr := fs.String("type", "", "restrict to a comma-separated artifact type list")
	onUnparseable := fs.String("on-unparseable", "", onUnparseableUsage)
	var include, exclude stringSliceFlag
	fs.Var(&include, "include", "glob over canonical IDs to include (repeatable)")
	fs.Var(&exclude, "exclude", "glob over canonical IDs to exclude (repeatable)")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return parseExit(err)
	}

	// §7.5.2 validation: a single-scope --check (no --config) loads the merged
	// config and reports warnings (unresolved profiles, malformed globs,
	// target/profile collisions). A --check that carries --config validates the
	// named file through the multi-target path instead, so a kind: marketplace
	// target's hard rejections (a non-publish harness, the marketplace fields on
	// a workspace target) surface and neither the target tree nor its sync.lock
	// is written.
	if *check && *configPath == "" {
		return runSyncCheck()
	}

	// §7.5.2 multi-target: --config iterates a targets: list, one sync each. A
	// --check --config run validates every target and materializes none. --watch
	// is threaded through so PlanMultiTarget rejects a kind: marketplace target
	// under watch mode (§7.5.4).
	if *configPath != "" {
		return runMultiTargetSync(*configPath, *registry, *onUnparseable, *dryRun, *check, *watch, *asJSON)
	}

	// §7.5.2 resolution: merge the three sync.yaml scopes by per-key
	// precedence, then overlay CLI flags and PODIUM_* env. The merged
	// config also resolves the active profile's scope.
	ws, _ := os.Getwd()
	home, _ := os.UserHomeDir()
	merged, workspace, merrr := sync.LoadMergedConfig(ws, home)
	if merrr != nil {
		return syncConfigLoadExit(merrr)
	}
	if workspace == "" {
		workspace = ws
	}
	resolved, rerr := sync.Resolve(sync.ResolveInput{
		Registry: *registry,
		Target:   *target,
		Harness:  *harness,
		Profile:  *profile,
		Include:  []string(include),
		Exclude:  []string(exclude),
		Types:    splitCSV(*typeStr),
	}, merged, os.Getenv)
	if rerr != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", rerr)
		return 2
	}
	if resolved.CollisionWarning != "" {
		fmt.Fprintln(os.Stderr, resolved.CollisionWarning)
	}
	// spec: §6.7 "Versioning" — refuse to run when the merged defaults or the
	// active profile pin a min_server_version above this binary. podium sync
	// runs the same versioned adapters as the MCP server, so an older binary
	// must not materialize with stale adapter behavior.
	if verr := merged.CheckServerVersion(buildinfo.Version, resolved.Profile); verr != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", verr)
		return 2
	}
	// Spec: §7.5.2 — an invalid listing_budgets entry for the run's harness
	// exits 2 before the view resolves, --preview included, so the check sits
	// ahead of the config.no_registry guard and the --preview branch. It takes
	// the resolved harness rather than the raw flag, so an entry for `none`
	// fails a sync that sets no harness.
	budget, berr := merged.ListingBudgetFor(resolved.Harness, adapter.DefaultRegistry())
	if berr != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", berr)
		return 2
	}
	onUnparseablePolicy, ok := resolveOnUnparseable(*onUnparseable, merged)
	if !ok {
		return 2
	}

	registryPath := resolved.Registry
	if registryPath != "" {
		// Relative defaults.registry resolves against the workspace; URLs
		// and absolute paths pass through (§13.11.2).
		registryPath = sync.ResolveRegistryPath(workspace, registryPath)
	}
	if registryPath == "" {
		// spec: §13.11.2 — "If defaults.registry is unset across all scopes,
		// the client errors with config.no_registry and points the user at
		// podium init." Registry resolution above already applies the §7.5.2
		// precedence chain (CLI flag, PODIUM_REGISTRY, then the merged
		// user-global/project-shared/project-local scopes), so reaching here
		// means no scope set defaults.registry.
		fmt.Fprintln(os.Stderr, "error: config.no_registry: no registry configured — run `podium init` to set defaults.registry, or pass --registry")
		return 2
	}

	// §3.5: `podium sync --preview` is a transparency affordance. It prints
	// the caller's effective-view aggregate counts and writes nothing. The
	// preview is served by GET /v1/scope/preview, so it requires a
	// server-source registry; a filesystem source has no such endpoint.
	if *preview {
		if !sync.IsServerSource(registryPath) {
			fmt.Fprintln(os.Stderr, "error: --preview requires a server registry URL (the scope preview is served by GET /v1/scope/preview)")
			return 2
		}
		// Spec: §7.2.2 — the preview is the one podium sync request
		// pkg/sync does not send, so it carries the sync client value with
		// the resolved harness rather than the CLI value.
		return runScopePreview(registryPath, *asJSON, sync.ClientHeaderValue(resolved.Harness))
	}

	targetDir := resolved.Target
	if targetDir == "" {
		targetDir = "."
	}
	abs, err := filepath.Abs(targetDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: cannot resolve target: %v\n", err)
		return 2
	}
	// §7.4: podium sync applies the same cache modes as the MCP server. The
	// mode is read once from PODIUM_CACHE_MODE and threaded into the run; it
	// governs the server source (offline-only never contacts the registry,
	// offline-first tolerates an unreachable server) and is a no-op for a
	// filesystem source.
	cacheMode, cmErr := resolveCacheMode(os.Getenv("PODIUM_CACHE_MODE"))
	if cmErr != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", cmErr)
		return 2
	}
	// §6.4 overlay resolution: an explicit --overlay wins; otherwise honor the
	// PODIUM_OVERLAY_PATH env var and the <CWD>/.podium/overlay/ fallback. A
	// disabled overlay (the directory is absent) leaves OverlayPath empty.
	overlayPath := *overlay
	if overlayPath == "" {
		if ovl, oerr := overlaypkg.ResolveWorkspaceOverlay(ws, os.Getenv("PODIUM_OVERLAY_PATH")); oerr == nil {
			overlayPath = ovl
		}
	}
	// §6.3.2 / §14.11: attach the caller credential (injected session token,
	// then a keychain oauth-device-code token) so a server-source sync reaches
	// an authenticated registry with the same identity the read CLI uses. A
	// filesystem source ignores it.
	token := ""
	if sync.IsServerSource(registryPath) {
		token = readCLIToken(registryPath)
	}
	syncOpts := sync.Options{
		LockStaleAfter: syncLockStaleAfter,
		RegistryPath:   registryPath,
		Target:         abs,
		AdapterID:      resolved.Harness,
		DryRun:         *dryRun,
		OverlayPath:    overlayPath,
		Profile:        resolved.Profile,
		Scope:          resolved.Scope,
		CacheMode:      cacheMode,
		Token:          token,
		Delivery:       newSyncDeliveryCheck(ws),
		// The setting has no effect on a server source, which reports no
		// drop (§13.11.3).
		OnUnparseable: onUnparseablePolicy,
		Attestation:   newSyncAttestation(ws),
	}
	if *watch {
		return runWatchLoop(syncOpts, overlayPath, budget, *asJSON)
	}
	res, err := sync.Run(syncOpts)
	if err != nil {
		// Spec: §7.5 — a delivery check or a consumer trust policy that
		// cannot be resolved is a configuration error and exits 2; every
		// other load failure exits 1.
		if reportDeliveryConfigError(err, "") || reportAttestationConfigError(err, "") {
			return 2
		}
		fmt.Fprintf(os.Stderr, "sync failed: %v\n", err)
		return 1
	}
	listing := sync.Listing(res, budget)
	if *asJSON {
		printJSON(res, listing)
	} else {
		printHuman(res, *dryRun)
	}
	reportLayerChanges(os.Stderr, res.LayerChanges)
	// Spec: §13.11.3, §7.5.8 — a drop and a listing report are written on
	// standard error, so the --json envelope on standard output stays valid. A
	// drop fails the sync, and so does a listing report under `check: error`.
	// Spec: §7.5, §7.5.3 — a record a §4.7.11 check refused is a drop, and a
	// warning and a signer change are written on standard error too.
	reportAttestationNotes(os.Stderr, res.Warnings, res.SignerChanges)
	reportShadowed(os.Stderr, res.Shadowed)
	dropped := reportDropped(os.Stderr, res.Dropped, *dryRun)
	overBudget := reportListing(os.Stderr, listing)
	if dropped || overBudget {
		return 1
	}
	return 0
}

// resolveCacheMode validates PODIUM_CACHE_MODE for the sync path (§7.4). An
// empty value defaults to always-revalidate, matching the MCP server (§6.2);
// an unrecognized value is rejected so a typo cannot silently change the
// degraded-network behavior.
func resolveCacheMode(v string) (string, error) {
	switch v {
	case "":
		return "always-revalidate", nil
	case "always-revalidate", "offline-first", "offline-only":
		return v, nil
	default:
		return "", fmt.Errorf("PODIUM_CACHE_MODE must be always-revalidate | offline-first | offline-only, got %q", v)
	}
}

// runWatchLoop drives sync.Watch until the user interrupts (SIGINT
// / SIGTERM). Each WatchEvent is printed in the same shape as a
// one-shot sync run so existing tooling can consume the stream.
func runWatchLoop(opts sync.Options, overlay string, budget sync.EffectiveListingBudget, asJSON bool) int {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	events, err := sync.Watch(ctx, sync.WatchOptions{
		Sync:        opts,
		OverlayPath: overlay,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "watch failed: %v\n", err)
		return 1
	}
	failures := 0
	configErr := false
	for ev := range events {
		if ev.Err != nil {
			// Spec: §7.5 — the watcher stops before it subscribes when the
			// delivery check cannot be resolved, so the channel closes and the
			// loop exits 2.
			if reportDeliveryConfigError(ev.Err, "") || reportAttestationConfigError(ev.Err, "") {
				configErr = true
				continue
			}
			fmt.Fprintf(os.Stderr, "sync failed: %v\n", ev.Err)
			failures++
			continue
		}
		listing := sync.Listing(ev.Result, budget)
		if asJSON {
			printJSON(ev.Result, listing)
		} else {
			printHuman(ev.Result, opts.DryRun)
		}
		reportLayerChanges(os.Stderr, ev.Result.LayerChanges)
		// Spec: §13.11.4, §7.5.8 — each reported cycle that dropped an artifact
		// or failed its listing under `check: error` counts toward the exit
		// status on interrupt. A cycle whose event the watcher discarded on
		// cancellation is reported by the next podium sync.
		reportAttestationNotes(os.Stderr, ev.Result.Warnings, ev.Result.SignerChanges)
		reportShadowed(os.Stderr, ev.Result.Shadowed)
		if reportDropped(os.Stderr, ev.Result.Dropped, opts.DryRun) {
			failures++
		}
		if reportListing(os.Stderr, listing) {
			failures++
		}
	}
	if configErr {
		return 2
	}
	if failures > 0 {
		return 1
	}
	return 0
}

// runMultiTargetSync implements `podium sync --config <path>` (§7.5.2): it reads
// the config file's targets: list, resolves each entry into a plan, and renders
// one target per plan. A kind: workspace plan materializes the project-files
// layout through sync.Run; a kind: marketplace plan renders the git-repo
// distribution layout (§7.8) through sync.RunMarketplace. Either kind may carry a
// workflow of operator prepare/publish commands. Each target writes its own lock.
//
// The registry source is registryOverride (the --registry flag) when it is set,
// else the PODIUM_REGISTRY environment variable, else the config file's
// defaults.registry, which PlanMultiTarget applies.
//
// check routes every plan through its no-side-effect path: a workspace plan runs
// sync.Run with DryRun set (resolving the artifact set and returning before any
// file or lock write), and a marketplace plan runs sync.RunMarketplace with Check
// set (validating the resolved output and returning before the prepare clone or
// the render). Neither runs its workflow under check, so a --check --config run
// validates every target and writes neither the target tree nor its sync.lock.
//
// watch is threaded into PlanInput so a kind: marketplace target under --watch is
// rejected with config.invalid before any target renders (§7.5.2, §7.5.4). The
// multi-target path itself runs one sync per target rather than a watch loop, so
// a watch over a workspace-only config is a single pass.
//
// onUnparseableFlag is the --on-unparseable value. It resolves against
// PODIUM_SYNC_ON_UNPARSEABLE and the three file scopes at the configuration
// file's workspace, and an invalid value exits 2 before the first target runs.
func runMultiTargetSync(configPath, registryOverride, onUnparseableFlag string, dryRun, check, watch, asJSON bool) int {
	cfg, err := sync.ReadConfigFile(configPath)
	if err != nil {
		return syncConfigLoadExit(err)
	}
	if cfg == nil {
		fmt.Fprintf(os.Stderr, "error: config not found: %s\n", configPath)
		return 2
	}
	workspace := filepath.Dir(filepath.Dir(configPath))
	// Spec: §7.5.2: the precedence list ranks PODIUM_* env vars between CLI
	// flags and the config file, so the env var fills an empty --registry flag.
	if registryOverride == "" {
		registryOverride = os.Getenv("PODIUM_REGISTRY")
	}
	plans, err := sync.PlanMultiTarget(cfg, sync.PlanInput{
		RegistryOverride: registryOverride,
		Workspace:        workspace,
		Watch:            watch,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 2
	}
	// Spec: §7.5.2 — --config reads one file, so listing_budgets come from the
	// three file scopes at the configuration file's workspace, and an invalid
	// entry for any kind: workspace target exits 2 before the first target
	// runs, with or without --check.
	home, _ := os.UserHomeDir()
	merged, _, err := sync.LoadMergedConfig(workspace, home)
	if err != nil {
		return syncConfigLoadExit(err)
	}
	budgets, code := resolveTargetBudgets(merged, plans)
	if code != 0 {
		return code
	}
	onUnparseable, ok := resolveOnUnparseable(onUnparseableFlag, merged)
	if !ok {
		return 2
	}
	cacheMode, cmErr := resolveCacheMode(os.Getenv("PODIUM_CACHE_MODE"))
	if cmErr != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", cmErr)
		return 2
	}
	// Interrupting sync (SIGINT / SIGTERM) cancels the in-flight workflow command
	// so a long-running clone or push stops cleanly.
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	if check {
		_, _ = fmt.Fprintln(os.Stdout, "sync.yaml: ok")
	}
	// Spec: §7.5.2 — the delivery-check policy is discovered from the config
	// file's workspace, the same workspace PlanMultiTarget receives.
	delivery := newSyncDeliveryCheck(workspace)
	// Spec: §7.5 (Author attestation) — so is the consumer trust policy,
	// which --check loads as a sync start does.
	attestation := newSyncAttestation(workspace)
	if check {
		if _, err := attestation(); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 2
		}
	}
	failures := 0
	for i, p := range plans {
		fmt.Printf("== target %s ==\n", p.ID)
		var rerr error
		switch p.Kind {
		case sync.KindMarketplace:
			rerr = runMarketplaceTarget(ctx, p, targetChecks{delivery, attestation}, dryRun, check, asJSON)
		default:
			rerr = runWorkspaceTarget(ctx, p, targetChecks{delivery, attestation}, budgets[i], cacheMode, onUnparseable, dryRun, check, asJSON)
		}
		// Spec: §7.5 — a resolution refusal is the same for every later
		// target, so the run stops at the refused target and exits 2.
		if reportDeliveryConfigError(rerr, "target "+p.ID+": ") || reportAttestationConfigError(rerr, "target "+p.ID+": ") {
			return 2
		}
		if rerr != nil {
			fmt.Fprintf(os.Stderr, "target %s: %v\n", p.ID, rerr)
			failures++
		}
	}
	if failures > 0 {
		return 1
	}
	return 0
}

// errDropped marks a --config target whose composition dropped at least one
// artifact under the §4.6 collision rule or the §4.6 rule that manifests do
// not inherit.
// runMultiTargetSync prints it as the target's failure and counts the target
// as failed (§13.11.3). It names no code, because the per-artifact rejected
// line on standard error already carries each drop's code.
var errDropped = errors.New("dropped at least one artifact")

// runWorkspaceTarget materializes a kind: workspace plan through sync.Run,
// wrapped by the operator prepare/publish workflow phases when the plan carries
// one (§7.5.2). Under check it runs sync.Run with DryRun set so no tree or
// lock is written, and skips the workflow phases. Under dryRun it resolves and
// reports without writing, and skips the workflow phases.
//
// budget is the target's resolved §7.5.8 listing budget. A listing report that
// fails under `check: error` fails the target after its publish phase, as a
// drop does (§13.11.3).
func runWorkspaceTarget(ctx context.Context, p sync.MultiTargetPlan, checks targetChecks, budget sync.EffectiveListingBudget, cacheMode string, onUnparseable sync.OnUnparseable, dryRun, check, asJSON bool) error {
	abs, err := filepath.Abs(p.Target)
	if err != nil {
		return err
	}
	runner := sync.WorkflowRunner{Label: "sync target " + p.ID, Stdout: os.Stdout, Stderr: os.Stderr}
	runWorkflow := !check && !dryRun && !p.Workflow.IsZero()
	vars := map[string]string{
		"PODIUM_WORKDIR":   abs,
		"PODIUM_TARGET_ID": p.ID,
		"PODIUM_REGISTRY":  p.Registry,
	}
	if runWorkflow {
		if err := runner.Phase(ctx, "prepare", p.Workflow.Prepare, vars, p.Workflow.PrepareOnError); err != nil {
			return err
		}
	}
	res, err := sync.Run(sync.Options{
		LockStaleAfter: syncLockStaleAfter,
		RegistryPath:   p.Registry,
		Target:         abs,
		AdapterID:      p.Harness,
		DryRun:         dryRun || check,
		Profile:        p.Profile,
		Scope:          p.Scope,
		CacheMode:      cacheMode,
		Delivery:       checks.delivery,
		OnUnparseable:  onUnparseable,
		Attestation:    checks.attestation,
	})
	if err != nil {
		return err
	}
	// Spec: §13.11.3, §7.5.8 — report the drops and the listing before the
	// --check return, because a --check run of a kind: workspace target
	// composes the layers and estimates its listing too.
	listing := sync.Listing(res, budget)
	reportAttestationNotes(os.Stderr, res.Warnings, res.SignerChanges)
	reportShadowed(os.Stderr, res.Shadowed)
	dropped := reportDropped(os.Stderr, res.Dropped, dryRun || check)
	overBudget := reportListing(os.Stderr, listing)
	if check {
		// A --check run resolves the artifact set without materializing; do not
		// print the per-artifact materialization summary.
		return errors.Join(droppedErr(dropped), listingErr(overBudget))
	}
	if asJSON {
		printJSON(res, listing)
	} else {
		printHuman(res, dryRun)
	}
	reportLayerChanges(os.Stderr, res.LayerChanges)
	if runWorkflow {
		// Spec: §7.5.2 — $PODIUM_CHANGED reports whether the sync altered the bytes
		// on disk of a compared path (a materialized path or a prior-lock
		// materialized path; the lock file is excluded), the same meaning a
		// marketplace target's render reports, so a skip_if_no_changes publish
		// command is skipped when no compared path changed.
		vars["PODIUM_CHANGED"] = strconv.FormatBool(res.Changed)
		if err := runner.Phase(ctx, "publish", p.Workflow.Publish, vars, p.Workflow.PublishOnError); err != nil {
			return err
		}
	}
	// The publish phase has already pushed the output without the dropped
	// artifact, or with the listing over its budget; the target still counts
	// as failed (§13.11.3, §7.5.8).
	return errors.Join(droppedErr(dropped), listingErr(overBudget))
}

// resolveTargetBudgets resolves the §7.5.8 listing budget of every kind:
// workspace plan, indexed like plans; a kind: marketplace plan keeps the zero
// value, because no listing is computed for it. An invalid entry for a
// workspace target's harness prints `error: target <id>: <err>` and returns
// exit code 2.
//
// Spec: §7.5.2, §7.5.8
func resolveTargetBudgets(merged *sync.MergedConfig, plans []sync.MultiTargetPlan) ([]sync.EffectiveListingBudget, int) {
	budgets := make([]sync.EffectiveListingBudget, len(plans))
	for i, p := range plans {
		if p.Kind == sync.KindMarketplace {
			continue
		}
		b, err := merged.ListingBudgetFor(p.Harness, adapter.DefaultRegistry())
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: target %s: %v\n", p.ID, err)
			return nil, 2
		}
		budgets[i] = b
	}
	return budgets, 0
}

// droppedErr returns errDropped when the target reported a drop.
func droppedErr(dropped bool) error {
	if dropped {
		return errDropped
	}
	return nil
}

// runMarketplaceTarget renders a kind: marketplace plan through the §7.8
// prepare->render->publish pipeline. The render fetches the publishing identity's
// effective view (§4.6) under the resolved registry credential, so the branch
// resolves that credential (readPublishToken, gated on a server-source registry)
// and passes it as RunOptions.Token. A resolved credential yields that
// principal's restricted effective view; an unresolved credential against a
// server source renders the anonymous public view. Under check the runner
// validates the resolved output and returns before the prepare clone or the
// render, so no tree is written.
func runMarketplaceTarget(ctx context.Context, p sync.MultiTargetPlan, checks targetChecks, dryRun, check, asJSON bool) error {
	out := sync.ResolvedOutput{
		ID:            p.ID,
		Registry:      p.Registry,
		Identity:      p.Identity,
		Git:           p.Git,
		Harnesses:     p.Harnesses,
		CommitMessage: p.CommitMessage,
		Plugins:       p.Plugins,
		Workflow:      p.Workflow,
	}
	// Decision 4 / §7.5.2: the target: directory is the working directory the
	// prepare phase checks out into and the publish phase pushes from, so a live
	// render and its workflow operate there rather than in an allocated temp
	// directory. A --dry-run still renders into a temp directory (resolveWorkdir
	// ignores Workdir when DryRun is set) so the preview never touches it.
	workdir, err := filepath.Abs(p.Target)
	if err != nil {
		return err
	}
	// §7.8: a live render fetches the publishing identity's effective view from a
	// server-source registry, so it carries that identity's registry credential.
	// --check renders nothing, so it needs no token.
	token := ""
	if !check && sync.IsServerSource(out.Registry) {
		token = readPublishToken(out.Registry)
	}
	res, err := sync.RunMarketplace(ctx, sync.RunOptions{
		Output:      out,
		Token:       token,
		Workdir:     workdir,
		DryRun:      dryRun,
		Check:       check,
		Stdout:      marketplaceStdout(asJSON),
		Stderr:      os.Stderr,
		Delivery:    checks.delivery,
		Attestation: checks.attestation,
	})
	if err != nil {
		return err
	}
	if res.Render != nil {
		reportAttestationNotes(os.Stderr, res.Render.Warnings, nil)
	}
	if asJSON {
		printMarketplaceJSON(res)
	} else {
		printMarketplaceHuman(res, dryRun)
	}
	// Spec: §13.11.3 — a --check run renders nothing, so Render is nil and no
	// drop is reported. Otherwise the publish phase has already run inside
	// RunMarketplace, and the target counts as failed after it.
	if res.Render == nil {
		return nil
	}
	reportShadowed(os.Stderr, res.Render.Shadowed)
	return droppedErr(reportDropped(os.Stderr, res.Render.Dropped, dryRun))
}

// marketplaceStdout selects the stream the marketplace pipeline's diagnostic
// output (the dry-run command preview, the streamed workflow command output) goes
// to. Under --json the structured envelope is the stdout contract, so the
// diagnostic output goes to stderr to keep stdout valid; otherwise it goes to
// stdout.
func marketplaceStdout(asJSON bool) *os.File {
	if asJSON {
		return os.Stderr
	}
	return os.Stdout
}

// printMarketplaceHuman reports one marketplace target's outcome: whether the
// render changed and the changed artifacts, and whether the publish phase ran. A
// --check run renders nothing, so it prints nothing.
func printMarketplaceHuman(r *sync.RunResult, dryRun bool) {
	if r.Render == nil {
		return
	}
	if dryRun {
		_, _ = fmt.Fprintln(os.Stdout, "(dry-run; nothing pushed)")
	}
	_, _ = fmt.Fprintf(os.Stdout, "workdir:  %s\n", r.Workdir)
	_, _ = fmt.Fprintf(os.Stdout, "changed:  %t\n", r.Render.Changed)
	if len(r.Render.ChangedArtifacts) > 0 {
		_, _ = fmt.Fprintln(os.Stdout, "artifacts:")
		for _, id := range r.Render.ChangedArtifacts {
			_, _ = fmt.Fprintf(os.Stdout, "  - %s\n", manifest.QuoteForLine(id))
		}
	}
	_, _ = fmt.Fprintf(os.Stdout, "published: %t\n", r.Published)
}

// printMarketplaceJSON emits the structured envelope for one marketplace target:
// {target, workdir, changed, changed_artifacts, published}. A jq consumer reads
// .changed or .changed_artifacts directly. A --check run renders nothing, so the
// render-derived fields stay at their zero values.
func printMarketplaceJSON(r *sync.RunResult) {
	env := struct {
		Target           string   `json:"target"`
		Workdir          string   `json:"workdir"`
		Changed          bool     `json:"changed"`
		ChangedArtifacts []string `json:"changed_artifacts"`
		Published        bool     `json:"published"`
	}{Target: r.OutputID, Workdir: r.Workdir, ChangedArtifacts: []string{}}
	if r.Render != nil {
		env.Changed = r.Render.Changed
		env.Published = r.Published
		env.ChangedArtifacts = emptyIfNil(r.Render.ChangedArtifacts)
	}
	b, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: encode json: %v\n", err)
		return
	}
	_, _ = fmt.Fprintln(os.Stdout, string(b))
}

// runSyncCheck implements `podium sync --check` (§7.5.2): it loads the merged
// config and prints validation warnings. Warnings are not errors, so a config
// with warnings still exits 0; only a config-load failure exits non-zero.
func runSyncCheck() int {
	ws, _ := os.Getwd()
	home, _ := os.UserHomeDir()
	merged, _, err := sync.LoadMergedConfig(ws, home)
	if err != nil {
		return syncConfigLoadExit(err)
	}
	// Spec: §7.5 (Author attestation) — --check loads the consumer trust
	// policy and refuses as a sync start does.
	if _, err := newSyncAttestation(ws)(); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 2
	}
	warns := sync.Check(merged, adapter.DefaultRegistry())
	if len(warns) == 0 {
		fmt.Println("sync.yaml: ok (no warnings)")
		return 0
	}
	for _, w := range warns {
		fmt.Fprintf(os.Stderr, "warning: %s\n", w)
	}
	return 0
}

// stringSliceFlag is a flag.Value implementation for repeatable
// string flags such as --add and --remove.
type stringSliceFlag []string

func (s *stringSliceFlag) String() string     { return fmt.Sprint([]string(*s)) }
func (s *stringSliceFlag) Set(v string) error { *s = append(*s, v); return nil }

func syncOverrideCmd(args []string) int {
	fs := flag.NewFlagSet("sync override", flag.ContinueOnError)
	setUsage(fs, "Add or remove ephemeral artifact toggles.")
	target := fs.String("target", ".", "target directory")
	registry := fs.String("registry", "", "registry URL or filesystem path (default: sync.yaml)")
	harness := fs.String("harness", "", "harness adapter (default: PODIUM_HARNESS, lock, sync.yaml, then none)")
	var add, remove stringSliceFlag
	fs.Var(&add, "add", "artifact id, or <id>@layer:<layer-ref> for one layer's copy, to materialize on top of the profile (repeatable)")
	fs.Var(&remove, "remove", "bare artifact id to drop from the profile (repeatable)")
	reset := fs.Bool("reset", false, "clear all toggles")
	dryRun := fs.Bool("dry-run", false, "resolve and report; write nothing")
	onUnparseableFlag := fs.String("on-unparseable", "", onUnparseableUsage)
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return parseExit(err)
	}
	abs, err := filepath.Abs(*target)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 2
	}
	// §7.5.5: override writes/deletes files through the active adapter. Resolve
	// the registry the same way sync does so --add materializes and --remove
	// deletes. A missing registry leaves materialization off; the toggles are
	// still recorded. An invalid --on-unparseable exits 2 before either mode
	// records a toggle (§13.11.3).
	merged, workspace, loadErr := loadOverrideConfig()
	onUnparseable, ok := resolveOnUnparseable(*onUnparseableFlag, merged)
	if !ok {
		return 2
	}
	// §7.5.5 TUI mode: no batch flags launches the interactive checklist over
	// the caller's effective view. The resulting toggles are applied through the
	// same Override path the --add/--remove flags use.
	if len(add) == 0 && len(remove) == 0 && !*reset {
		return runSyncOverrideInteractive(abs, *registry, *harness, *dryRun, onUnparseable)
	}
	registryPath := resolveOverrideRegistry(merged, workspace, *registry)
	harnessID := resolveOverrideHarness(merged, *harness, abs)
	// Spec: §7.5.2, §7.5.8 — with a registry and without --dry-run, Override
	// re-materializes, so a sync.yaml that does not load for the policy and an
	// invalid listing_budgets entry exit 2 here, before Override records a
	// toggle.
	var budget sync.EffectiveListingBudget
	if registryPath != "" && !*dryRun {
		if refuseOverrideConfig(loadErr) {
			return 2
		}
		var ok bool
		if budget, ok = overrideListingBudget(merged, harnessID); !ok {
			return 2
		}
	}
	res, err := sync.Override(sync.OverrideOptions{
		LockStaleAfter: syncLockStaleAfter,
		Target:         abs,
		Add:            []string(add), Remove: []string(remove),
		Reset: *reset, DryRun: *dryRun,
		RegistryPath:  registryPath,
		AdapterID:     harnessID,
		Delivery:      newSyncDeliveryCheck(workingDir()),
		OnUnparseable: onUnparseable,
		Attestation:   newSyncAttestation(workingDir()),
		Token:         overrideToken(registryPath, *dryRun),
	})
	if err != nil {
		// Spec: §7.5 — the resolution refusal arrives wrapped as
		// override: materialize:, after the toggle change is written.
		if reportDeliveryConfigError(err, "") || reportAttestationConfigError(err, "") {
			return 2
		}
		fmt.Fprintf(os.Stderr, "override failed: %v\n", err)
		return 1
	}
	// spec: §7.5.5 — a redundant --add on an already-materialized artifact is a
	// no-op with a warning.
	for _, w := range res.Warnings {
		fmt.Fprintf(os.Stderr, "warning: %s\n", w)
	}
	if *dryRun {
		fmt.Println("(dry-run; nothing written)")
	}
	fmt.Printf("toggles.add:    %s\n", formatToggles(res.Lock.Toggles.Add))
	fmt.Printf("toggles.remove: %s\n", formatToggles(res.Lock.Toggles.Remove))
	if !res.Changed {
		fmt.Println("(no change)")
	}
	// Spec: §13.11.3, §7.5.8 — the re-materialization's drops and listing
	// report are written and exit 1 (the listing under `check: error`); the
	// toggles stay recorded.
	return overrideExit(res, budget)
}

// onUnparseableUsage is the --on-unparseable help text of podium sync and
// podium sync override.
const onUnparseableUsage = "keep | remove: what a filesystem-source sync does with the previous output of an artifact whose manifest does not parse (default: PODIUM_SYNC_ON_UNPARSEABLE, sync.yaml, then keep)"

// resolveOnUnparseable resolves the --on-unparseable value against
// PODIUM_SYNC_ON_UNPARSEABLE and defaults.on_unparseable in merged, which may
// be nil. On an invalid value it prints `error: <err>` and returns false, and
// the caller exits 2 as for any usage error.
//
// Spec: §7.5.2, §13.11.3
func resolveOnUnparseable(flagVal string, merged *sync.MergedConfig) (sync.OnUnparseable, bool) {
	o, err := sync.ResolveOnUnparseable(flagVal, os.Getenv, merged)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return "", false
	}
	return o, true
}

// loadOverrideConfig loads the merged sync.yaml for `podium sync override` and
// returns it with the workspace that relative registry paths resolve against.
// On a load error merged is nil, and the override takes its registry and
// harness from the flags, the environment, or the lock, and the §7.5.8
// listing defaults (§7.5.2). The error is returned so an override that
// re-materializes can refuse a file that does not load for the policy
// (refuseOverrideConfig).
func loadOverrideConfig() (*sync.MergedConfig, string, error) {
	ws, _ := os.Getwd()
	home, _ := os.UserHomeDir()
	merged, workspace, err := sync.LoadMergedConfig(ws, home)
	if workspace == "" {
		workspace = ws
	}
	return merged, workspace, err
}

// refuseOverrideConfig reports whether an override that re-materializes must
// stop before it records a toggle because a sync.yaml scope does not load
// for any reader of its defaults.attestation block: it cannot be read, does
// not parse, or holds a YAML anchor or alias. It prints the refusal, and the
// caller exits 2. Any other load error, such as a listing_budgets value of
// the wrong type, leaves the override to run as it does on a file that does
// not load.
//
// Spec: §7.5.2 (defaults.attestation, YAML anchors and aliases), §7.5.5
func refuseOverrideConfig(loadErr error) bool {
	var fe *sync.ConfigFileError
	if !errors.As(loadErr, &fe) {
		return false
	}
	syncConfigLoadExit(loadErr)
	return true
}

// resolveOverrideRegistry resolves the registry source for `podium sync
// override` from the --registry flag, PODIUM_REGISTRY, or the merged
// sync.yaml, returning "" when none is configured (materialization off).
func resolveOverrideRegistry(merged *sync.MergedConfig, workspace, flagVal string) string {
	reg := flagVal
	if reg == "" {
		reg = os.Getenv("PODIUM_REGISTRY")
	}
	if reg == "" && merged != nil {
		reg = merged.Defaults.Registry
	}
	if reg == "" {
		return ""
	}
	return sync.ResolveRegistryPath(workspace, reg)
}

// resolveOverrideHarness resolves the adapter id for `podium sync override`
// per §7.5.2 precedence: the --harness flag, then PODIUM_HARNESS, then the
// harness recorded in the target's lock (the adapter the last sync used), then
// the merged sync.yaml default, then the built-in "none" adapter.
func resolveOverrideHarness(merged *sync.MergedConfig, flagVal, target string) string {
	if flagVal != "" {
		return flagVal
	}
	if h := os.Getenv("PODIUM_HARNESS"); h != "" {
		return h
	}
	if lock, _ := sync.ReadLock(target); lock != nil && lock.Harness != "" {
		return lock.Harness
	}
	if merged != nil && merged.Defaults.Harness != "" {
		return merged.Defaults.Harness
	}
	return "none"
}

func syncSaveAsCmd(args []string) int {
	fs := flag.NewFlagSet("sync save-as", flag.ContinueOnError)
	setUsage(fs, "Capture the current target state as a sync.yaml profile.")
	target := fs.String("target", ".", "target directory")
	profile := fs.String("profile", "", "profile name (required)")
	update := fs.Bool("update", false, "overwrite an existing profile")
	dryRun := fs.Bool("dry-run", false, "print the proposed YAML diff and write nothing")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return parseExit(err)
	}
	if *profile == "" {
		fmt.Fprintln(os.Stderr, "error: --profile is required")
		return 2
	}
	abs, _ := filepath.Abs(*target)
	res, err := sync.SaveAs(sync.SaveAsOptions{
		Target: abs, Profile: *profile, Update: *update, DryRun: *dryRun,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "save-as failed: %v\n", err)
		return 1
	}
	fmt.Printf("profile: %s\n", *profile)
	fmt.Printf("  include: %s\n", formatList(res.Profile.Include))
	fmt.Printf("  exclude: %s\n", formatList(res.Profile.Exclude))
	if res.Profile.Type != nil {
		fmt.Printf("  type:    %s\n", formatList(res.Profile.Type))
	}
	if *dryRun {
		fmt.Println("(dry-run; nothing written)")
	}
	return 0
}

func profileCmd(args []string) int {
	if len(args) < 1 || isHelpArg(args[0]) {
		printGroupHelp("profile", "Manage sync.yaml profiles.", [][2]string{
			{"edit", "Add or remove patterns on a sync.yaml profile."},
		})
		if len(args) < 1 {
			return 2
		}
		return 0
	}
	if args[0] != "edit" {
		fmt.Fprintf(os.Stderr, "unknown profile subcommand: %s\n", args[0])
		return 2
	}
	// §7.5.7: the profile name is positional (`podium profile edit finance-team`).
	// Pull it off before flag parsing; a leading flag means no name was given.
	rest := args[1:]
	var name string
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		name = rest[0]
		rest = rest[1:]
	}
	fs := flag.NewFlagSet("profile edit", flag.ContinueOnError)
	setUsage(fs, "Add or remove patterns on a sync.yaml profile.")
	target := fs.String("target", ".", "target directory")
	var addInc, removeInc, addExc, removeExc stringSliceFlag
	fs.Var(&addInc, "add-include", "include pattern to add (repeatable)")
	fs.Var(&removeInc, "remove-include", "include pattern to remove (repeatable)")
	fs.Var(&addExc, "add-exclude", "exclude pattern to add (repeatable)")
	fs.Var(&removeExc, "remove-exclude", "exclude pattern to remove (repeatable)")
	dryRun := fs.Bool("dry-run", false, "print the proposed YAML diff and write nothing")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(rest); err != nil {
		return parseExit(err)
	}
	if name == "" {
		// §7.5.7: `podium profile edit` with no name errors and asks for one.
		fmt.Fprintln(os.Stderr, "error: profile name required (usage: podium profile edit <name> [--add-include ...])")
		return 2
	}
	abs, _ := filepath.Abs(*target)
	// §7.5.7 TUI mode: no batch flags opens the interactive editor over the
	// profile's include/exclude lists, writing the resulting deltas through the
	// same ProfileEdit path the batch flags use.
	if len(addInc) == 0 && len(removeInc) == 0 && len(addExc) == 0 && len(removeExc) == 0 {
		return runProfileEditInteractive(name, abs, *dryRun)
	}
	res, err := sync.ProfileEdit(sync.ProfileEditOptions{
		Target:        abs,
		Profile:       name,
		AddInclude:    []string(addInc),
		RemoveInclude: []string(removeInc),
		AddExclude:    []string(addExc),
		RemoveExclude: []string(removeExc),
		DryRun:        *dryRun,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "profile edit failed: %v\n", err)
		return 1
	}
	fmt.Printf("profile: %s\n", name)
	fmt.Printf("  include: %s\n", formatList(res.Profile.Include))
	fmt.Printf("  exclude: %s\n", formatList(res.Profile.Exclude))
	if *dryRun {
		fmt.Println("(dry-run; nothing written)")
	}
	return 0
}

func formatToggles(toggles []sync.LockToggle) string {
	if len(toggles) == 0 {
		return "(none)"
	}
	out := []string{}
	for _, t := range toggles {
		// Spec: §7.5.5 — a toggle that records a layer prints its
		// qualified reference.
		// §4.2: the reference begins with the ID, so quoting the whole
		// reference quotes an ID that needs it.
		out = append(out, manifest.QuoteForLine(version.Reference{ID: t.ID, Layer: t.Layer}.String()))
	}
	return strings.Join(out, ", ")
}

func formatList(items []string) string {
	if len(items) == 0 {
		return "(none)"
	}
	return strings.Join(items, ", ")
}

func printHuman(res *sync.Result, dryRun bool) {
	if dryRun {
		_, _ = fmt.Fprintln(os.Stdout, "(dry-run; nothing written)")
	}
	_, _ = fmt.Fprintf(os.Stdout, "adapter: %s\n", res.Adapter)
	_, _ = fmt.Fprintf(os.Stdout, "target:  %s\n", res.Target)
	_, _ = fmt.Fprintf(os.Stdout, "artifacts:\n")
	for _, a := range res.Artifacts {
		_, _ = fmt.Fprintf(os.Stdout, "  - %s  [%s]\n", manifest.QuoteForLine(a.ID), a.Layer)
		// §4.2: a written path holds the ID, so it is quoted under the same
		// rule as the ID it lists.
		for _, f := range a.Files {
			_, _ = fmt.Fprintf(os.Stdout, "      %s\n", manifest.QuoteForLine(f))
		}
	}
}

func lintCmd(args []string) int {
	fs := flag.NewFlagSet("lint", flag.ContinueOnError)
	setUsage(fs, "Validate manifests in a filesystem-source registry.")
	registry := fs.String("registry", "", "filesystem registry path (required)")
	// §4.4: prose URL references are validated by an HTTP HEAD (200/3xx)
	// by default; --offline (or PODIUM_INGEST_OFFLINE=true) skips the
	// network probe and validates only bundled-file references.
	offline := fs.Bool("offline", false, "skip the URL HEAD check (validate bundled files only)")
	asJSON := fs.Bool("json", false, "write one JSON object with the diagnostics, the refused artifacts, and the counts")
	failOnFlag := fs.String("fail-on", string(lint.SeverityError), "lowest severity that fails the run: error or warning")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return parseExit(err)
	}
	if *registry == "" {
		fmt.Fprintln(os.Stderr, "error: --registry is required")
		return 2
	}
	// Spec: §7.3.1 — a --fail-on value other than error or warning is a
	// usage error, reported before the registry is opened.
	failOn := lint.Severity(*failOnFlag)
	if failOn != lint.SeverityError && failOn != lint.SeverityWarning {
		fmt.Fprintln(os.Stderr, "error: --fail-on must be error or warning")
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	offlineMode := *offline || os.Getenv("PODIUM_INGEST_OFFLINE") == "true"
	return runLint(ctx, os.Stdout, os.Stderr, *registry, offlineMode, *asJSON, failOn)
}

// runLint walks the filesystem registry at registry, lints every walked
// artifact with the ingest rules and the §7.3.1 catalog advisories, and
// writes the result to stdout and stderr. It returns the exit status.
//
// Spec: §7.3.1, §4.1, §4.6
func runLint(ctx context.Context, stdout, stderr io.Writer, registry string, offline, asJSON bool, failOn lint.Severity) int {
	// Spec: §4.6 (Layer IDs) — lint refuses no directory name, so it runs
	// on the workspace overlay and on a directory that derives no layer ID.
	reg, err := filesystem.OpenForLint(registry)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	// spec: §4.6 (Same-ID copies), §7.3.1 — two layers that contribute one
	// canonical ID do not fail the walk: lint keeps the copy a
	// filesystem-source sync keeps and reports each overridden copy as the
	// warning lint.shadowed_artifact. OnDrop collects every artifact a
	// pre-lint rule refuses (§4.1, §4.6), each is reported as a refused
	// artifact, and the remaining artifacts are linted, as ingest does, so
	// lint names every refused artifact and every diagnostic of the rest. The
	// walk calls OnDrop and OnShadow synchronously, so neither slice needs a
	// lock. OnLayer collects every layer's records, so the catalog
	// advisories also run over each overridden copy (§7.3.1).
	var drops []layer.Drop
	var shadows []filesystem.Shadow
	var walked []filesystem.ArtifactRecord
	records, err := reg.Walk(filesystem.WalkOptions{
		CollisionPolicy: filesystem.CollisionPolicyDefault,
		OnDrop:          func(d layer.Drop) { drops = append(drops, d) },
		OnShadow:        func(s filesystem.Shadow) { shadows = append(shadows, s) },
		OnLayer: func(_ filesystem.Layer, recs []filesystem.ArtifactRecord, _ fs.FS) {
			walked = append(walked, recs...)
		},
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}

	linter := lint.NewIngestLinter(offline)
	linter.IncludeAdvisories = true
	linter.OverriddenCopies = lint.OverriddenCopies(walked, shadows)
	diags := linter.Lint(ctx, reg, records)
	// A rule returns no error, so a cancelled near-duplicate pass returns
	// fewer diagnostics rather than failing. Reporting them would present an
	// interrupted run as a clean catalog, so the interrupt is checked here.
	if ctx.Err() != nil {
		_, _ = fmt.Fprintln(stderr, "error: lint interrupted")
		return 1
	}
	diags = append(diags, lint.ShadowedArtifacts(shadows)...)
	lint.SortDiagnostics(diags)
	exit := lintExitCode(diags, len(drops) > 0, failOn)
	if asJSON {
		if err := writeLintEnvelope(stdout, registry, diags, drops); err != nil {
			_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		return exit
	}
	reportDropped(stderr, drops, false)
	if len(diags) == 0 && len(drops) == 0 {
		_, _ = fmt.Fprintln(stdout, "lint: no issues.")
		return exit
	}
	for _, d := range diags {
		_, _ = fmt.Fprintln(stdout, diagnosticLine(d))
	}
	return exit
}

// ----- Read CLI (§7.6.1) ---------------------------------------------------

func searchCmd(args []string) int {
	fs := flag.NewFlagSet("search", flag.ContinueOnError)
	setUsage(fs, "Hybrid search over artifacts (registry HTTP API).")
	registry := fs.String("registry", os.Getenv("PODIUM_REGISTRY"), "registry URL")
	typeFilter := fs.String("type", "", "filter by artifact type")
	scope := fs.String("scope", "", "constrain results to a path prefix")
	topK := fs.Int("top-k", 10, "max results")
	// spec: §7.6.1 — podium search flag --tags mirrors the SDK arg.
	tagsFlag := fs.String("tags", "", "comma-separated tag filter")
	asJSON := fs.Bool("json", false, "JSON output")
	fs.SetOutput(os.Stderr)
	query, nargs, err := parsePositional(fs, args)
	if err != nil {
		return parseExit(err)
	}
	if nargs == 0 {
		fmt.Fprintln(os.Stderr, "usage: podium search <query> [flags]")
		return 2
	}
	if *registry == "" {
		fmt.Fprintln(os.Stderr, "error: --registry is required")
		return 2
	}
	params := map[string]string{"query": query}
	if *typeFilter != "" {
		params["type"] = *typeFilter
	}
	if *scope != "" {
		params["scope"] = *scope
	}
	if *tagsFlag != "" {
		params["tags"] = *tagsFlag
	}
	if *topK > 0 {
		params["top_k"] = fmt.Sprintf("%d", *topK)
	}
	body := mustGetJSON(*registry, "/v1/search_artifacts", params)
	if *asJSON {
		// spec: §7.6.1 — emit the documented {query, total_matched,
		// results:[{id, type, version, score, frontmatter}]} schema rather than
		// the raw wire descriptor.
		emitSearchJSON(body)
		return 0
	}
	printSearchHuman(os.Stdout, body)
	return 0
}

func domainCmd(args []string) int {
	if len(args) < 1 || isHelpArg(args[0]) {
		printGroupHelp("domain", "Inspect and search the domain hierarchy.", [][2]string{
			{"show", "Show a domain map."},
			{"search", "Hybrid search over domains."},
			{"analyze", "Print domain-discovery metrics and split/fold candidates for a subtree."},
		})
		if len(args) < 1 {
			return 2
		}
		return 0
	}
	switch args[0] {
	case "show":
		return domainShow(args[1:])
	case "search":
		return domainSearch(args[1:])
	case "analyze":
		return domainAnalyze(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown domain subcommand: %s\n", args[0])
		return 2
	}
}

// domainAnalyze hits /v1/domain/analyze and prints the §4.5.5
// report. Useful for ingest-time review of split / fold candidates.
func domainAnalyze(args []string) int {
	fs := flag.NewFlagSet("domain analyze", flag.ContinueOnError)
	setUsage(fs, "Print domain-discovery metrics and split/fold candidates for a subtree.")
	registry := fs.String("registry", os.Getenv("PODIUM_REGISTRY"), "registry URL")
	path := fs.String("path", "", "subtree to analyze (empty = root)")
	fs.SetOutput(os.Stderr)
	positional, _, err := parsePositional(fs, args)
	if err != nil {
		return parseExit(err)
	}
	// Accept a positional <path> (consistent with `domain show` and
	// `domain search`, and the §4.5 CLI form `podium domain analyze [<path>]`).
	// The --path flag stays accepted for back-compat; an explicit flag wins.
	if *path == "" && positional != "" {
		*path = positional
	}
	if *registry == "" {
		fmt.Fprintln(os.Stderr, "error: --registry is required")
		return 2
	}
	endpoint := *registry + "/v1/domain/analyze"
	if *path != "" {
		endpoint += "?path=" + url.QueryEscape(*path)
	}
	out, status := doJSON(endpoint, "GET", nil)
	if status >= 400 {
		fmt.Fprintf(os.Stderr, "analyze failed: HTTP %d\n%s\n", status, out)
		return 1
	}
	fmt.Println(string(out))
	return 0
}

func domainShow(args []string) int {
	fs := flag.NewFlagSet("domain show", flag.ContinueOnError)
	setUsage(fs, "Show a domain map.")
	registry := fs.String("registry", os.Getenv("PODIUM_REGISTRY"), "registry URL")
	asJSON := fs.Bool("json", false, "JSON output")
	fs.SetOutput(os.Stderr)
	path, _, err := parsePositional(fs, args)
	if err != nil {
		return parseExit(err)
	}
	if *registry == "" {
		fmt.Fprintln(os.Stderr, "error: --registry is required")
		return 2
	}
	params := map[string]string{}
	if path != "" {
		params["path"] = path
	}
	body := mustGetJSON(*registry, "/v1/load_domain", params)
	if *asJSON {
		fmt.Println(string(body))
		return 0
	}
	// spec: §7.6.1 Output formats — the default is a human-readable
	// rendering (domain trees are nested bullets); --json is the structured
	// envelope.
	printDomainHuman(body)
	return 0
}

func domainSearch(args []string) int {
	fs := flag.NewFlagSet("domain search", flag.ContinueOnError)
	setUsage(fs, "Hybrid search over domains.")
	registry := fs.String("registry", os.Getenv("PODIUM_REGISTRY"), "registry URL")
	scope := fs.String("scope", "", "constrain results")
	topK := fs.Int("top-k", 10, "max results")
	// spec: §7.6.1 — domain search exposes a --json structured envelope
	// alongside the default human-readable ranked table.
	asJSON := fs.Bool("json", false, "JSON output")
	fs.SetOutput(os.Stderr)
	query, nargs, err := parsePositional(fs, args)
	if err != nil {
		return parseExit(err)
	}
	if nargs == 0 {
		fmt.Fprintln(os.Stderr, "usage: podium domain search <query> [flags]")
		return 2
	}
	if *registry == "" {
		fmt.Fprintln(os.Stderr, "error: --registry is required")
		return 2
	}
	params := map[string]string{"query": query, "top_k": fmt.Sprintf("%d", *topK)}
	if *scope != "" {
		params["scope"] = *scope
	}
	body := mustGetJSON(*registry, "/v1/search_domains", params)
	if *asJSON {
		// spec: §7.6.1 — the documented schema keys the ranked domains under
		// "results" (matching the artifact-search envelope); the wire response
		// keys them "domains". Map before emitting.
		emitDomainSearchJSON(body)
		return 0
	}
	printDomainSearchHuman(body)
	return 0
}

func artifactCmd(args []string) int {
	if len(args) < 1 || isHelpArg(args[0]) {
		printGroupHelp("artifact", "Inspect and scaffold artifacts.", [][2]string{
			{"show", "Print an artifact's manifest body and frontmatter."},
			{"scaffold", "Write a new artifact directory at a path on disk."},
		})
		if len(args) < 1 {
			return 2
		}
		return 0
	}
	switch args[0] {
	case "show":
		return artifactShow(args[1:])
	case "scaffold":
		return artifactScaffold(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown artifact subcommand: %s\n", args[0])
		return 2
	}
}

func artifactShow(args []string) int {
	fs := flag.NewFlagSet("artifact show", flag.ContinueOnError)
	setUsage(fs, "Print an artifact's manifest body and frontmatter.")
	registry := fs.String("registry", os.Getenv("PODIUM_REGISTRY"), "registry URL")
	// spec: §7.6.1 — podium artifact show flags --version and --session-id.
	version := fs.String("version", "", "specific version (default: latest)")
	sessionID := fs.String("session-id", "", "session id for consistent latest resolution")
	// Spec: §7.6.1, §4.6 — --layer loads that layer's copy of the ID.
	layerID := fs.String("layer", "", "layer ID whose copy to load (default: the highest-precedence layer you can see that holds the ID)")
	// spec: §7.6.1 — --json emits the structured {id, version, content_hash,
	// frontmatter, body} envelope; the default prints the markdown body with
	// frontmatter at the top.
	asJSON := fs.Bool("json", false, "JSON output")
	fs.SetOutput(os.Stderr)
	id, nargs, err := parsePositional(fs, args)
	if err != nil {
		return parseExit(err)
	}
	if nargs == 0 {
		fmt.Fprintln(os.Stderr, "usage: podium artifact show <id>")
		return 2
	}
	if *registry == "" {
		fmt.Fprintln(os.Stderr, "error: --registry is required")
		return 2
	}
	params := map[string]string{"id": id}
	if *version != "" {
		// Spec: §4.7.6, §13.12 (Evaluation) — under cnsa2 a sha256: content
		// pin is refused before the request unless content-pin is excepted.
		if err := pinRefusal(*version); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			return 1
		}
		params["version"] = *version
	}
	if *sessionID != "" {
		params["session_id"] = *sessionID
	}
	if *layerID != "" {
		params["layer"] = *layerID
	}
	body := mustGetJSON(*registry, "/v1/load_artifact", params)
	// §6.6: a manifest document above the inline cutoff arrives by URL, so
	// resolve the channel once before either printer reads the inline fields.
	body, err = followManifestBody(context.Background(), *registry, body, readCLIToken(*registry))
	if err != nil {
		fmt.Fprintf(os.Stderr, "artifact show %s: manifest body: %v\n", id, err)
		return 1
	}
	// spec: §7.6.1, §4.7.4 — the deprecation warning goes to standard error
	// in both output modes.
	warnDeprecation(os.Stderr, body)
	if *asJSON {
		// spec: §7.6.1 — emit the documented {id, version, content_hash,
		// frontmatter, body} schema. The wire response keys the manifest text
		// "manifest_body" and delivers frontmatter as a raw string. The
		// envelope carries package_digest, so standard error does not repeat it.
		emitArtifactShowJSON(body)
		return 0
	}
	// spec: §7.6.1, §7.2 — in the default output the registry-asserted
	// package digest goes to standard error, so standard output stays the
	// manifest document.
	printLayer(os.Stderr, body)
	printPackageDigest(os.Stderr, body)
	printAttestations(os.Stderr, body)
	printArtifactHuman(body)
	return 0
}

func initCmd(args []string) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	setUsage(fs, "Write ~/.podium/sync.yaml or ./.podium/sync.yaml.")
	scopeGlobal := fs.Bool("global", false, "write ~/.podium/sync.yaml")
	scopeLocal := fs.Bool("local", false, "write <ws>/.podium/sync.local.yaml (gitignored override)")
	standalone := fs.Bool("standalone", false, "shortcut for --registry http://127.0.0.1:8080")
	registry := fs.String("registry", "", "registry URL or filesystem path")
	harness := fs.String("harness", "", "default harness")
	target := fs.String("target", "", "default target")
	force := fs.Bool("force", false, "overwrite an existing sync.yaml")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return parseExit(err)
	}
	if *scopeGlobal && *scopeLocal {
		fmt.Fprintln(os.Stderr, "error: --global and --local are mutually exclusive")
		return 2
	}
	if *standalone {
		if *registry != "" && *registry != "http://127.0.0.1:8080" {
			fmt.Fprintln(os.Stderr, "error: --standalone conflicts with --registry")
			return 2
		}
		*registry = "http://127.0.0.1:8080"
	}
	// (spec: §7.7) — with no value flags and an interactive
	// stdin, prompt for the registry (and optionally harness/target). A
	// non-terminal stdin (CI, tests, pipes) skips the wizard and falls
	// through to the required-flag error below, so init never blocks.
	if *registry == "" && initIsTerminal() {
		w, err := runInitWizard(initStdin, os.Stderr)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
		*registry = w.registry
		if *harness == "" {
			*harness = w.harness
		}
		if *target == "" {
			*target = w.target
		}
	}
	if *registry == "" {
		fmt.Fprintln(os.Stderr, "error: --registry, --standalone, or interactive wizard required")
		return 2
	}

	// §7.7 scope resolution: --global → ~/.podium; --local →
	// <ws>/.podium/sync.local.yaml (gitignored); default →
	// <ws>/.podium/sync.yaml (committed).
	filename := "sync.yaml"
	// workspace is the directory holding `.podium/` for the workspace and
	// local scopes; it is empty for the user-global scope.
	var workspace string
	var dir string
	if *scopeGlobal {
		home, err := os.UserHomeDir()
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
		dir = filepath.Join(home, ".podium")
	} else {
		// (spec: §7.7 workspace-mode step 1) — walk up from CWD to
		// reuse an existing `.podium/` workspace so init from a subdirectory
		// does not create a second workspace; create one in CWD when none is
		// found. Both the committed default scope and the `--local` override
		// resolve against the discovered workspace.
		cwd, err := os.Getwd()
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
		ws, found := sync.DiscoverWorkspace(cwd)
		if !found {
			ws = cwd
		}
		workspace = ws
		dir = filepath.Join(ws, ".podium")
		if *scopeLocal {
			filename = "sync.local.yaml"
		}
	}
	dest := filepath.Join(dir, filename)
	// §7.5.3: a workspace whose .podium is a symbolic link or not a
	// directory, or whose config name is a directory, fails with the remedy
	// before the existing-file check, because --force cannot write there
	// either.
	if workspace != "" {
		if err := sync.CheckWorkspaceConfig(workspace, filename); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
	}
	if !*force {
		if _, err := os.Stat(dest); err == nil {
			fmt.Fprintf(os.Stderr, "error: %s already exists; pass --force to overwrite\n", dest)
			return 2
		}
	}
	yaml := "defaults:\n  registry: " + *registry + "\n"
	if *harness != "" {
		yaml += "  harness: " + *harness + "\n"
	}
	if *target != "" {
		yaml += "  target: " + *target + "\n"
	}
	if err := writeInitConfig(workspace, dir, filename, []byte(yaml)); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	// §7.7 workspace mode adds the gitignored override file +
	// overlay dir to .gitignore so they don't accidentally land
	// in commits. Best-effort: a read-only workspace does not fail init,
	// and a .gitignore link the step skips is reported as a warning (§7.7).
	if !*scopeGlobal && !*scopeLocal {
		err := sync.EnsureGitignoreEntries(workspace, []string{
			".podium/sync.local.yaml",
			".podium/overlay/",
			// Spec: §6.6.2 (Committed records) — a committed lock of the
			// output record would block each fresh checkout until stale.
			".podium/outputs.json.lock",
		})
		if errors.Is(err, sync.ErrGitignoreLinkSkipped) {
			fmt.Fprintf(os.Stderr, "warning: %v\n", err)
		}
	}
	fmt.Printf("Wrote %s\n", dest)
	// (spec: §7.7 workspace-mode step 4) — print next-step hints.
	// The committed default scope suggests committing the file; every
	// workspace scope suggests running `podium sync` to materialize.
	if !*scopeGlobal {
		fmt.Println("Next steps:")
		if !*scopeLocal {
			fmt.Printf("  - commit %s to share the configuration with your team\n", dest)
		}
		fmt.Println("  - run `podium sync` to materialize artifacts")
	}
	return 0
}

// initWizardResult holds the values gathered from the interactive
// `podium init` wizard. spec: §7.7.
type initWizardResult struct {
	registry string
	harness  string
	target   string
}

// initStdin and initIsTerminal are indirections so tests can drive the
// interactive wizard without a real terminal. By default the wizard reads
// os.Stdin and runs only when stdin is a character device.
var (
	initStdin      io.Reader = os.Stdin
	initIsTerminal           = func() bool {
		fi, err := os.Stdin.Stat()
		if err != nil {
			return false
		}
		return fi.Mode()&os.ModeCharDevice != 0
	}
)

// runInitWizard prompts for the registry (required) and the optional
// harness and target defaults, returning the collected values. Empty
// answers leave the corresponding field unset. spec: §7.7.
func runInitWizard(in io.Reader, out io.Writer) (initWizardResult, error) {
	r := bufio.NewReader(in)
	ask := func(prompt string) (string, error) {
		_, _ = fmt.Fprint(out, prompt)
		line, err := r.ReadString('\n')
		if err != nil && err != io.EOF {
			return "", err
		}
		return strings.TrimSpace(line), nil
	}
	var res initWizardResult
	var err error
	if res.registry, err = ask("Registry URL or filesystem path: "); err != nil {
		return res, err
	}
	if res.harness, err = ask("Default harness (optional): "); err != nil {
		return res, err
	}
	if res.target, err = ask("Default target (optional): "); err != nil {
		return res, err
	}
	return res, nil
}

// writeInitConfig writes the config file init generates. A workspace scope
// goes through sync.WriteWorkspaceConfig, which follows the rules of sync's
// own state (§7.5.3), because a cloned workspace can commit .podium or the
// file's temporary name as a symbolic link. The user-global file lives in the
// operator's home directory, whose links are the operator's own, so it keeps
// a plain write.
func writeInitConfig(workspace, dir, filename string, data []byte) error {
	if workspace != "" {
		return sync.WriteWorkspaceConfig(workspace, filename, data)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, filename), data, 0o644)
}

// readCLIToken resolves the read CLI's caller credential so its requests
// reach the registry with the same identity the MCP path uses (spec: §7.6,
// §7.6.1 — "uses the same identity ... server-side"). Resolution mirrors the
// MCP bridge: the §6.3.2 injected session token (file, then env) wins, then a
// §6.3.1 oauth-device-code access token cached in the OS keychain keyed by the
// registry URL (matching `podium login`). Returns "" when none is configured,
// in which case the caller reaches the registry anonymously.
func readCLIToken(registry string) string {
	if f := os.Getenv("PODIUM_SESSION_TOKEN_FILE"); f != "" {
		if data, err := os.ReadFile(f); err == nil {
			return strings.TrimSpace(string(data))
		}
	}
	src := os.Getenv("PODIUM_SESSION_TOKEN_ENV")
	if src == "" {
		src = "PODIUM_SESSION_TOKEN"
	}
	if v := os.Getenv(src); v != "" {
		return strings.TrimSpace(v)
	}
	if registry != "" {
		store := identity.KeychainStore{Service: envDefault("PODIUM_TOKEN_KEYCHAIN_NAME", "podium")}
		if tok, err := store.Load(registry); err == nil {
			return strings.TrimSpace(tok)
		}
	}
	return ""
}

// readPublishToken resolves the registry credential a `kind: marketplace` target
// renders under (§4.6, §7.8). PODIUM_TOKEN is the documented credential: the
// §7.8 GitHub Actions example exports it as "the publishing identity's registry
// credential", and the rendering-identity rule states the registry credential
// PODIUM_TOKEN carries the publishing identity. It takes precedence over the
// shared read-CLI sources so a CI run following the documented pattern resolves
// the publishing identity's restricted effective view. When PODIUM_TOKEN is unset
// it falls back to the read-CLI resolution (the §6.3.2 session token, then the
// `podium login` keychain token), so an interactive operator who ran `podium
// login` need not also export it. When neither resolves, the marketplace render
// reaches a server source anonymously and renders the public effective view.
func readPublishToken(registry string) string {
	if tok := strings.TrimSpace(os.Getenv("PODIUM_TOKEN")); tok != "" {
		return tok
	}
	return readCLIToken(registry)
}

// cliClientHeader is the §7.2.2 value the podium CLI sends on a
// control-plane request.
//
// Spec: §7.2.2
func cliClientHeader() string {
	return audit.CallerClient{Name: audit.ClientNameCLI, Version: buildinfo.Version}.Header()
}

func mustGetJSON(base, path string, params map[string]string) []byte {
	u, err := url.Parse(base + path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	q := u.Query()
	for k, v := range params {
		q.Set(k, v)
	}
	u.RawQuery = q.Encode()
	req, err := http.NewRequest(http.MethodGet, u.String(), nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	// §7.6 / §7.6.1 — attach the resolved caller credential so visibility
	// filtering, layer composition, and audit apply to this identity
	// server-side, matching the MCP path.
	if tok := readCLIToken(base); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	req.Header.Set(audit.ClientHeader, cliClientHeader())
	resp, err := consumerClient(base).Do(req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	if resp.StatusCode >= 400 {
		fmt.Fprintf(os.Stderr, "error: HTTP %d: %s\n", resp.StatusCode, body)
		os.Exit(1)
	}
	return body
}

// printSearchHuman renders the search response in a human-friendly format on
// w. Each result's ID is quoted under §4.2, because a row an earlier release
// stored can hold a control character in its ID.
//
// Spec: §4.2 (Artifact IDs in command output)
func printSearchHuman(w io.Writer, body []byte) {
	var resp struct {
		TotalMatched int `json:"total_matched"`
		Results      []struct {
			ID          string `json:"id"`
			Type        string `json:"type"`
			Version     string `json:"version"`
			Description string `json:"description"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		_, _ = fmt.Fprintln(w, string(body))
		return
	}
	_, _ = fmt.Fprintf(w, "Showing %d of %d results\n\n", len(resp.Results), resp.TotalMatched)
	for _, r := range resp.Results {
		_, _ = fmt.Fprintf(w, "  %s  [%s]\n", manifest.QuoteForLine(r.ID), r.Type)
		if r.Description != "" {
			_, _ = fmt.Fprintf(w, "      %s\n", r.Description)
		}
	}
}

// printArtifactHuman renders artifact show output as the markdown body with
// frontmatter at the top (spec: §7.6.1 Output formats). On a decode failure
// it falls back to the raw JSON body so output is never lost.
func printArtifactHuman(body []byte) {
	var a struct {
		Frontmatter  string `json:"frontmatter"`
		ManifestBody string `json:"manifest_body"`
	}
	if err := json.Unmarshal(body, &a); err != nil {
		fmt.Println(string(body))
		return
	}
	if fm := frontmatterHeader(a.Frontmatter); fm != "" {
		fmt.Print(fm)
		if !strings.HasSuffix(fm, "\n") {
			fmt.Println()
		}
	}
	if a.ManifestBody != "" {
		fmt.Println(a.ManifestBody)
	}
}

// frontmatterHeader returns the ---fenced--- frontmatter block of the wire
// frontmatter field. The field carries the whole ARTIFACT.md, prose included,
// so the registry can deliver the canonical document byte-for-byte (§6.6);
// printing it whole would print a non-skill's body a second time beside
// manifest_body. A field with no parseable frontmatter is returned unchanged.
func frontmatterHeader(doc string) string {
	fm, _, err := manifest.SplitFrontmatter([]byte(doc))
	if err != nil {
		return doc
	}
	return "---\n" + string(fm) + "\n---\n"
}

// domainNode is one node in the load_domain subdomain tree, used by
// printDomainHuman to render the nested-bullet view.
type domainNode struct {
	Path        string       `json:"path"`
	Name        string       `json:"name"`
	Description string       `json:"description"`
	Subdomains  []domainNode `json:"subdomains"`
}

// printDomainHuman renders a domain map as nested bullets (spec: §7.6.1
// Output formats). On a decode failure it falls back to the raw JSON body.
func printDomainHuman(body []byte) {
	var d struct {
		Path        string       `json:"path"`
		Description string       `json:"description"`
		Keywords    []string     `json:"keywords"`
		Subdomains  []domainNode `json:"subdomains"`
		Notable     []struct {
			ID      string `json:"id"`
			Type    string `json:"type"`
			Summary string `json:"summary"`
		} `json:"notable"`
	}
	if err := json.Unmarshal(body, &d); err != nil {
		fmt.Println(string(body))
		return
	}
	title := d.Path
	if title == "" {
		title = "(root)"
	}
	fmt.Println(title)
	if d.Description != "" {
		fmt.Printf("  %s\n", d.Description)
	}
	// spec: §4.5.5 — the requested domain's author-curated keywords are
	// returned verbatim in load_domain output; surface them in the human view.
	if len(d.Keywords) > 0 {
		fmt.Printf("  keywords: %s\n", strings.Join(d.Keywords, ", "))
	}
	var walk func(nodes []domainNode, depth int)
	walk = func(nodes []domainNode, depth int) {
		indent := strings.Repeat("  ", depth)
		for _, n := range nodes {
			// Show the full subdomain path so the user can drill in with
			// `podium domain show <path>`; the display name follows when set.
			label := n.Path
			if label == "" {
				label = n.Name
			} else if n.Name != "" {
				label = n.Path + "  " + n.Name
			}
			fmt.Printf("%s- %s\n", indent, label)
			if n.Description != "" {
				fmt.Printf("%s    %s\n", indent, n.Description)
			}
			walk(n.Subdomains, depth+1)
		}
	}
	if len(d.Subdomains) > 0 {
		fmt.Println("subdomains:")
		walk(d.Subdomains, 1)
	}
	if len(d.Notable) > 0 {
		fmt.Println("notable:")
		for _, a := range d.Notable {
			fmt.Printf("  - %s  [%s]\n", a.ID, a.Type)
			if a.Summary != "" {
				fmt.Printf("      %s\n", a.Summary)
			}
		}
	}
}

// printDomainSearchHuman renders a domain search result set as a ranked list
// (spec: §7.6.1 Output formats). On a decode failure it falls back to raw JSON.
func printDomainSearchHuman(body []byte) {
	var resp struct {
		TotalMatched int `json:"total_matched"`
		Domains      []struct {
			Path        string `json:"path"`
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"domains"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		fmt.Println(string(body))
		return
	}
	fmt.Printf("Showing %d of %d results\n\n", len(resp.Domains), resp.TotalMatched)
	for _, d := range resp.Domains {
		label := d.Name
		if label == "" {
			label = d.Path
		}
		fmt.Printf("  %s  (%s)\n", label, d.Path)
		if d.Description != "" {
			fmt.Printf("      %s\n", d.Description)
		}
	}
}

// printJSON emits the §7.5 dry-run envelope:
// {profile, target, harness, scope, artifacts: [{id, version, content_hash,
// type, layer}]}. A jq consumer reads .harness, .scope.include, or
// .artifacts[].version directly. The per-artifact content_hash lets a pre-flight
// check verify the full §14.11 (artifact_id, version, content_hash) triple
// before the lock file is committed (spec: §7.5, §14.11). The envelope also
// carries `listing`, the §7.5.8 listing report, which is null when rep is nil.
func printJSON(res *sync.Result, rep *sync.ListingReport) {
	// Spec: §7.5 — overrides is the entry's overridden layers in the form
	// of the §7.2 member, absent when the entry overrides no layer.
	type artOut struct {
		ID          string   `json:"id"`
		Version     string   `json:"version"`
		ContentHash string   `json:"content_hash"`
		Type        string   `json:"type"`
		Layer       string   `json:"layer"`
		Overrides   []string `json:"overrides,omitempty"`
	}
	type scopeOut struct {
		Include []string `json:"include"`
		Exclude []string `json:"exclude"`
		Type    []string `json:"type"`
	}
	env := struct {
		Profile   string       `json:"profile"`
		Target    string       `json:"target"`
		Harness   string       `json:"harness"`
		Scope     scopeOut     `json:"scope"`
		Artifacts []artOut     `json:"artifacts"`
		Listing   *listingJSON `json:"listing"`
	}{
		Profile: res.Profile,
		Target:  res.Target,
		Harness: res.Adapter,
		Scope: scopeOut{
			Include: emptyIfNil(res.Scope.Include),
			Exclude: emptyIfNil(res.Scope.Exclude),
			Type:    emptyIfNil(res.Scope.Types),
		},
		Artifacts: []artOut{},
		Listing:   listingOut(rep),
	}
	for _, a := range res.Artifacts {
		env.Artifacts = append(env.Artifacts, artOut{ID: a.ID, Version: a.Version, ContentHash: a.ContentHash, Type: a.Type, Layer: a.Layer, Overrides: a.Overrides})
	}
	b, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: encode json: %v\n", err)
		return
	}
	_, _ = fmt.Fprintln(os.Stdout, string(b))
}

// emptyIfNil normalizes a nil slice to a non-nil empty slice so the JSON
// envelope renders [] rather than null for an unset scope field.
func emptyIfNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
