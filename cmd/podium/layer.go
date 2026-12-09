package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"os"
	"strings"
	"time"

	"github.com/lennylabs/podium/pkg/manifest"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/outbound"
	"github.com/lennylabs/podium/pkg/registry/filesystem"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/sync"
)

// layerStdin is the reader `--repo-token-file -` takes the token from. It is
// an indirection so tests can supply a token without a terminal, on the
// pattern of initStdin and interactiveStdin.
var layerStdin io.Reader = os.Stdin

// errEmptyRepoToken refuses a --repo-token-file that holds no token. The
// registry reads an empty repo_token as absent, so sending one would store no
// credential and report success.
var errEmptyRepoToken = errors.New("--repo-token-file names an empty token")

// sleepFor blocks for d. Wrapped so tests can override without
// relying on time.Sleep.
var sleepFor = func(d time.Duration) { time.Sleep(d) }

// layerCmd dispatches `podium layer ...` subcommands per spec §7.3.1.
//
//	podium layer register --id <id> --repo <git-url> --ref <ref> [--root <subpath>] [--repo-username <name>] [--repo-token-file <path|->] [--clear-repo-credential] [<trust flags>]
//	podium layer register --id <id> --local <path> [<trust flags>]
//	podium layer update --id <id> [<trust flags>] [--clear-trust-requirements] [--clear-trust-require-types] [--reset-attestation-mark [--to-commit <sha>]]
//	podium layer update --id <id> --restore-trust-from <file>
//	podium layer list
//	podium layer show <id>
//	podium layer reorder <id> [<id> ...]
//	podium layer unregister <id>
//	podium layer reingest <id>
//	podium layer watch <id> [--interval <duration>]
func layerCmd(args []string) int {
	if len(args) < 1 || isHelpArg(args[0]) {
		printGroupHelp("layer", "Manage layers registered with the registry.", [][2]string{
			{"register", "Register a layer with the registry."},
			{"list", "List registered layers."},
			{"show", "Print one registered layer, with its trust policy."},
			{"reorder", "Re-sequence the layer list."},
			{"unregister", "Remove a layer."},
			{"restore", "Recover a layer unregistered within the recovery window."},
			{"reingest", "Trigger a fresh ingest for a layer."},
			{"update", "Patch a registered layer's mutable fields."},
			{"watch", "Poll a layer's source on an interval."},
		})
		if len(args) < 1 {
			return 2
		}
		return 0
	}
	switch args[0] {
	case "register":
		return layerRegister(args[1:])
	case "list":
		return layerList(args[1:])
	case "show":
		return layerShow(args[1:])
	case "reorder":
		return layerReorder(args[1:])
	case "unregister":
		return layerUnregister(args[1:])
	case "restore":
		return layerRestore(args[1:])
	case "reingest":
		return layerReingest(args[1:])
	case "update":
		return layerUpdate(args[1:])
	case "watch":
		return layerWatch(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown layer subcommand: %s\n", args[0])
		return 2
	}
}

// layerUpdate sends a partial-patch PUT to /v1/layers/update?id=ID.
// Only flags the operator passes are applied; everything else
// keeps its prior value. --clear-groups and --clear-users send an
// empty list on their member, which the repeatable --group and
// --user flags cannot express. --repo-username, --repo-token-file, and
// --clear-repo-credential set, rotate, or remove the git layer's repository
// credential, and the token is read from a file or standard input so it never
// appears on the command line. --reset-attestation-mark, --to-commit, and
// --restore-trust-from send the §4.7.11 mark reset with the update.
func layerUpdate(args []string) int {
	fs := flag.NewFlagSet("layer update", flag.ContinueOnError)
	setUsage(fs, "Patch a registered layer's mutable fields.")
	registry := fs.String("registry", os.Getenv("PODIUM_REGISTRY"), "registry URL")
	id := fs.String("id", "", "layer id (required)")
	ref := fs.String("ref", "", "git ref")
	root := fs.String("root", "", "git subpath")
	local := fs.String("local", "", "filesystem path (requires the administrator role)")
	owner := fs.String("owner", "", "OIDC sub of the user-defined layer's owner")
	public := fs.Bool("public", false, "set visibility to public")
	organization := fs.Bool("organization", false, "set visibility to organization-wide")
	forcePush := fs.String("force-push-policy", "", "git force-push handling: tolerant or strict")
	rotateSecret := fs.Bool("rotate-webhook-secret", false, "regenerate the git layer's HMAC webhook secret and print the new value")
	clearGroups := fs.Bool("clear-groups", false, "empty the layer's group visibility list")
	clearUsers := fs.Bool("clear-users", false, "empty the layer's user visibility list")
	cred := addRepoCredentialFlags(fs)
	trust := addTrustFlags(fs, true)
	reset := addResetFlags(fs)
	var groups, users stringSliceFlag
	fs.Var(&groups, "group", "OIDC group with visibility (repeatable)")
	fs.Var(&users, "user", "OIDC subject or email with visibility (repeatable)")
	fs.SetOutput(os.Stderr)
	if code := parseNoOperands(fs, args); code >= 0 {
		return code
	}
	if *registry == "" || *id == "" {
		fmt.Fprintln(os.Stderr, "error: --registry and --id are required")
		return 2
	}
	// Spec: §7.3.1 — update applies the members the body carries and preserves
	// the ones it omits, so the body is built from the flags the operator set
	// rather than from the flags holding a non-zero value. That is what makes
	// `--public=false` a withdrawal instead of an argument the guard drops.
	set := setFlags(fs)
	if (set["group"] && *clearGroups) || (set["user"] && *clearUsers) {
		fmt.Fprintln(os.Stderr, "error: --group cannot be combined with --clear-groups, and --user cannot be combined with --clear-users")
		return 2
	}
	// Spec: §7.3.1 (Layer CLI) — a misuse of the reset flags exits 2 before
	// any flag reads a file, so a conflicting flag whose file is missing
	// still reports the conflict.
	if err := reset.usage(set); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 2
	}
	body, err := cred.members(set)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 2
	}
	// Spec: §7.3.1 (Layer CLI) — the trust flags patch the trust members by
	// presence, and a requirement built from them replaces the stored ones.
	trustBody, err := trust.body(set)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return trustBodyExit(err)
	}
	for k, v := range trustBody {
		body[k] = v
	}
	// Spec: §7.3.1 (Layer CLI), §4.7.11 (Mark reset) — the reset travels in
	// the update's body, so the registry stores it in the update's one write
	// with the policy.
	resetBody, err := reset.body(set, *id)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return trustBodyExit(err)
	}
	for k, v := range resetBody {
		body[k] = v
	}
	if set["ref"] {
		body["ref"] = *ref
	}
	if set["root"] {
		body["root"] = *root
	}
	if set["local"] {
		body["local_path"] = *local
	}
	if set["force-push-policy"] {
		body["force_push_policy"] = *forcePush
	}
	if set["rotate-webhook-secret"] {
		body["rotate_webhook_secret"] = *rotateSecret
	}
	if set["owner"] {
		body["owner"] = *owner
	}
	if set["public"] {
		body["public"] = *public
	}
	if set["organization"] {
		body["organization"] = *organization
	}
	if set["group"] {
		body["groups"] = []string(groups)
	}
	if set["user"] {
		body["users"] = []string(users)
	}
	if *clearGroups {
		body["groups"] = []string{}
	}
	if *clearUsers {
		body["users"] = []string{}
	}
	if len(body) == 0 {
		fmt.Fprintln(os.Stderr, "error: at least one mutable field must be provided")
		return 2
	}
	expected, err := trust.checkSingleRequirement(*registry, *id)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	if expected != nil {
		body["expected_trust_requirements"] = expected
	}
	out, status := doJSON(*registry+"/v1/layers/update?id="+neturl.QueryEscape(*id), "PUT", body)
	if status >= 400 {
		fmt.Fprintf(os.Stderr, "update failed: HTTP %d\n%s\n", status, out)
		return 1
	}
	fmt.Println(string(out))
	writeResponseWarnings(os.Stderr, out)
	return 0
}

// layerWatch periodically POSTs to /v1/layers/reingest?id=ID until
// the user interrupts. Useful as a manual replacement for the
// per-layer webhook callback when the source isn't reachable from
// the registry.
func layerWatch(args []string) int {
	fs := flag.NewFlagSet("layer watch", flag.ContinueOnError)
	setUsage(fs, "Poll a layer's source on an interval.")
	registry := fs.String("registry", os.Getenv("PODIUM_REGISTRY"), "registry URL")
	idFlag := fs.String("id", "", "layer id (alternative to the positional <id>)")
	// spec §7.3.1 / §14.10: `podium layer watch <id> [--interval <duration>]`.
	// The interval is a Go-style duration (e.g. 30s, 1h) so the §14.10 example
	// `--interval 1h` parses; a bare integer is rejected by flag parsing.
	interval := fs.Duration("interval", time.Minute, "duration between reingest pokes (e.g. 30s, 1h)")
	fs.SetOutput(os.Stderr)
	pos, nargs, err := parsePositional(fs, args)
	if err != nil {
		return parseExit(err)
	}
	if nargs > 1 {
		fmt.Fprintln(os.Stderr, "usage: podium layer watch <id> [--interval <duration>]")
		return 2
	}
	id, err := watchLayerID(pos, *idFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 2
	}
	*registry = resolveLayerRegistry(*registry)
	if *registry == "" || id == "" {
		fmt.Fprintln(os.Stderr, "error: --registry and a layer id are required")
		return 2
	}
	if *interval <= 0 {
		fmt.Fprintln(os.Stderr, "error: --interval must be positive")
		return 2
	}
	url := *registry + "/v1/layers/reingest?id=" + neturl.QueryEscape(id)
	for {
		out, status := doJSON(url, "POST", nil)
		if status >= 400 {
			fmt.Fprintf(os.Stderr, "reingest failed: HTTP %d\n%s\n", status, out)
		} else {
			fmt.Printf("[reingest %s] %s\n", id, out)
		}
		sleepFor(*interval)
	}
}

// watchLayerID picks the layer a watch loop polls from the positional operand
// and the --id flag. The spec writes the positional form; --id stays accepted
// because the documentation has shown it. Naming two different layers is
// refused rather than resolved by precedence, because either choice would poll
// a layer the caller may not have meant.
//
// Spec: §7.3.1 — `podium layer watch <id> [--interval <duration>]`.
func watchLayerID(positional, flagID string) (string, error) {
	if positional != "" && flagID != "" && positional != flagID {
		return "", fmt.Errorf("layer id %q conflicts with --id %q", positional, flagID)
	}
	if positional != "" {
		return positional, nil
	}
	return flagID, nil
}

func layerRegister(args []string) int {
	fs := flag.NewFlagSet("layer register", flag.ContinueOnError)
	setUsage(fs, "Register a layer with the registry.")
	registry := fs.String("registry", os.Getenv("PODIUM_REGISTRY"), "registry URL")
	id := fs.String("id", "", "layer id (required)")
	repo := fs.String("repo", "", "git repo URL (for git source)")
	ref := fs.String("ref", "", "git ref (for git source)")
	root := fs.String("root", "", "subpath under the repo")
	local := fs.String("local", "", "filesystem path (for local source; requires the administrator role)")
	userDefined := fs.Bool("user-defined", false, "register a personal layer")
	owner := fs.String("owner", "", "OIDC sub of the user-defined layer's owner")
	public := fs.Bool("public", false, "visibility: public (requires the administrator role)")
	organization := fs.Bool("organization", false, "visibility: organization-wide (requires the administrator role)")
	forcePush := fs.String("force-push-policy", "", "git force-push handling: tolerant (default) or strict")
	cred := addRepoCredentialFlags(fs)
	trust := addTrustFlags(fs, false)
	preset := fs.String("trust-preset", "", "resolve the trust policy of a GitHub repository: github-actions")
	testAPI := addGitHubAPITestFlag(fs)
	var groups, users stringSliceFlag
	fs.Var(&groups, "group", "OIDC group with visibility (repeatable; requires the administrator role)")
	fs.Var(&users, "user", "OIDC subject or email with visibility (repeatable; requires the administrator role)")
	fs.SetOutput(os.Stderr)
	if code := parseNoOperands(fs, args); code >= 0 {
		return code
	}
	*registry = resolveLayerRegistry(*registry)
	if *registry == "" {
		fmt.Fprintln(os.Stderr, "error: --registry is required (set --registry, PODIUM_REGISTRY, or defaults.registry in ~/.podium/sync.yaml)")
		return 2
	}
	if *id == "" {
		fmt.Fprintln(os.Stderr, "error: --id is required")
		return 2
	}
	set := setFlags(fs)
	// Spec: §7.3.1 (Setting, replacing, and removing a repository credential)
	// — the credential members apply to a git source only, and only the --repo
	// arm sends source_type git. The test reads --repo alone and ignores
	// --local, because the git arm wins when both are set. Whether the repo
	// itself takes a credential is left to the registry's refusal.
	if *repo == "" && cred.anySet(set) {
		fmt.Fprintln(os.Stderr, "error: --repo-username, --repo-token-file, and --clear-repo-credential apply to a --repo registration")
		return 2
	}
	credMembers, err := cred.members(set)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 2
	}
	// Spec: §7.3.1 (Layer CLI) — the trust flags set the layer's policy, or
	// the preset resolves it from the repository's record.
	var body map[string]any
	if set["trust-preset"] {
		var code int
		body, code = resolveTrustPreset(context.Background(),
			presetRequest{name: *preset, repo: *repo, ref: *ref, trust: trust, set: set},
			presetEnv{getenv: os.Getenv, apiBase: githubAPIBase("", testAPI), stderr: os.Stderr})
		if code >= 0 {
			return code
		}
		*ref = body["ref"].(string)
		delete(body, "ref")
	} else if body, err = trust.body(set); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return trustBodyExit(err)
	}
	body["id"] = *id
	if *repo != "" {
		body["source_type"] = "git"
		body["repo"] = *repo
		body["ref"] = *ref
		if *root != "" {
			body["root"] = *root
		}
		for k, v := range credMembers {
			body[k] = v
		}
	} else if *local != "" {
		body["source_type"] = "local"
		body["local_path"] = *local
	} else {
		fmt.Fprintln(os.Stderr, "error: --repo (with --ref) or --local is required")
		return 2
	}
	if *userDefined {
		body["user_defined"] = true
		body["owner"] = *owner
	}
	if *forcePush != "" {
		body["force_push_policy"] = *forcePush
	}
	if *public {
		body["public"] = true
	}
	if *organization {
		body["organization"] = true
	}
	if len(groups) > 0 {
		body["groups"] = []string(groups)
	}
	if len(users) > 0 {
		body["users"] = []string(users)
	}

	out, status := doJSON(*registry+"/v1/layers", "POST", body)
	if status >= 400 {
		fmt.Fprintf(os.Stderr, "register failed: HTTP %d\n%s\n", status, out)
		return 1
	}
	fmt.Println(string(out))
	// spec §14.10 step 3: "The CLI prints the webhook URL it would expect."
	// Surface the server's absolute webhook URL on its own labeled line so a
	// developer can paste it into a Git host's webhook configuration without
	// digging it out of the raw JSON. Write it to stderr so stdout stays a
	// single JSON object that callers can decode directly.
	var reg struct {
		WebhookURL string `json:"webhook_url"`
	}
	if err := json.Unmarshal(out, &reg); err == nil && reg.WebhookURL != "" {
		fmt.Fprintf(os.Stderr, "webhook URL: %s\n", reg.WebhookURL)
	}
	writeResponseWarnings(os.Stderr, out)
	return 0
}

// writeResponseWarnings writes each entry of a layer write response's
// warnings member to w on its own line prefixed "warning: ". It writes to
// standard error so standard output keeps the response body a caller decodes.
// A body that is not a JSON object, or that carries no warnings, writes
// nothing.
//
// Spec: §7.3.1 (Unapplied-visibility warning)
func writeResponseWarnings(w io.Writer, body []byte) {
	var resp struct {
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return
	}
	for _, msg := range resp.Warnings {
		_, _ = fmt.Fprintf(w, "warning: %s\n", msg)
	}
}

func layerList(args []string) int {
	fs := flag.NewFlagSet("layer list", flag.ContinueOnError)
	setUsage(fs, "List registered layers.")
	registry := fs.String("registry", os.Getenv("PODIUM_REGISTRY"), "registry URL")
	deleted := fs.Bool("deleted", false, "list soft-deleted layers recoverable within the recovery window")
	fs.SetOutput(os.Stderr)
	if code := parseNoOperands(fs, args); code >= 0 {
		return code
	}
	if *registry == "" {
		fmt.Fprintln(os.Stderr, "error: --registry is required")
		return 2
	}
	url := *registry + "/v1/layers"
	if *deleted {
		url += "?deleted=true"
	}
	out, status := doJSON(url, "GET", nil)
	if status >= 400 {
		fmt.Fprintf(os.Stderr, "list failed: HTTP %d\n%s\n", status, out)
		return 1
	}
	// Spec: §4.7.11 (Reported strings) — a control character a layer object
	// carries is written as a \u escape.
	fmt.Println(string(escapeControls(out)))
	return 0
}

func layerReorder(args []string) int {
	fs := flag.NewFlagSet("layer reorder", flag.ContinueOnError)
	setUsage(fs, "Re-sequence the layer list.")
	registry := fs.String("registry", os.Getenv("PODIUM_REGISTRY"), "registry URL")
	fs.SetOutput(os.Stderr)
	order, err := parseOperands(fs, args)
	if err != nil {
		return parseExit(err)
	}
	if len(order) == 0 {
		fmt.Fprintln(os.Stderr, "usage: podium layer reorder <id> [<id> ...]")
		return 2
	}
	if *registry == "" {
		fmt.Fprintln(os.Stderr, "error: --registry is required")
		return 2
	}
	body := map[string]any{"order": order}
	out, status := doJSON(*registry+"/v1/layers/reorder", "POST", body)
	if status >= 400 {
		fmt.Fprintf(os.Stderr, "reorder failed: HTTP %d\n%s\n", status, out)
		return 1
	}
	fmt.Println(string(out))
	return 0
}

func layerUnregister(args []string) int {
	fs := flag.NewFlagSet("layer unregister", flag.ContinueOnError)
	setUsage(fs, "Remove a layer.")
	registry := fs.String("registry", os.Getenv("PODIUM_REGISTRY"), "registry URL")
	fs.SetOutput(os.Stderr)
	id, nargs, err := parsePositional(fs, args)
	if err != nil {
		return parseExit(err)
	}
	if nargs != 1 {
		fmt.Fprintln(os.Stderr, "usage: podium layer unregister <id>")
		return 2
	}
	if *registry == "" {
		fmt.Fprintln(os.Stderr, "error: --registry is required")
		return 2
	}
	out, status := doJSON(*registry+"/v1/layers?id="+neturl.QueryEscape(id), "DELETE", nil)
	if status >= 400 {
		fmt.Fprintf(os.Stderr, "unregister failed: HTTP %d\n%s\n", status, out)
		return 1
	}
	fmt.Println(string(out))
	return 0
}

// layerRestore recovers a layer (and its artifacts) that was
// unregistered within the §8.4 30-day recovery window.
func layerRestore(args []string) int {
	fs := flag.NewFlagSet("layer restore", flag.ContinueOnError)
	setUsage(fs, "Recover a layer unregistered within the recovery window.")
	registry := fs.String("registry", os.Getenv("PODIUM_REGISTRY"), "registry URL")
	fs.SetOutput(os.Stderr)
	id, nargs, err := parsePositional(fs, args)
	if err != nil {
		return parseExit(err)
	}
	if nargs != 1 {
		fmt.Fprintln(os.Stderr, "usage: podium layer restore <id>")
		return 2
	}
	if *registry == "" {
		fmt.Fprintln(os.Stderr, "error: --registry is required")
		return 2
	}
	out, status := doJSON(*registry+"/v1/layers/restore?id="+neturl.QueryEscape(id), "POST", nil)
	if status >= 400 {
		fmt.Fprintf(os.Stderr, "restore failed: HTTP %d\n%s\n", status, out)
		return 1
	}
	fmt.Println(string(out))
	writeResponseWarnings(os.Stderr, out)
	return 0
}

func layerReingest(args []string) int {
	fs := flag.NewFlagSet("layer reingest", flag.ContinueOnError)
	setUsage(fs, "Trigger a fresh ingest for a layer.")
	registry := fs.String("registry", os.Getenv("PODIUM_REGISTRY"), "registry URL")
	// spec §7.3.1 / §4.7.2: break-glass overrides an active freeze window on
	// the manual reingest path. It requires a justification and (per the
	// dual-signoff rule) two distinct approvers, both supplied by the
	// repeatable --approver flag.
	breakGlass := fs.Bool("break-glass", false, "override an active freeze window (requires --justification)")
	// Spec: §4.7.11 (Mark reset) — clear the attestation mark, and with
	// --to-commit record the commit the next accepted layer subject must
	// equal or descend from.
	resetMark := fs.Bool("reset-attestation-mark", false, "clear the layer's attestation mark and recorded attested commit")
	toCommit := fs.String("to-commit", "", "with --reset-attestation-mark, the commit to record as the attested commit")
	justification := fs.String("justification", "", "reason for the break-glass override")
	var approvers stringSliceFlag
	fs.Var(&approvers, "approver", "break-glass approver identity (repeatable, for dual-signoff)")
	fs.SetOutput(os.Stderr)
	id, nargs, err := parsePositional(fs, args)
	if err != nil {
		return parseExit(err)
	}
	if nargs != 1 {
		fmt.Fprintln(os.Stderr, "usage: podium layer reingest [--break-glass --justification <text>] [--reset-attestation-mark [--to-commit <sha>]] <id>")
		return 2
	}
	if *toCommit != "" && !*resetMark {
		fmt.Fprintln(os.Stderr, "error: --to-commit is only valid with --reset-attestation-mark")
		return 2
	}
	*registry = resolveLayerRegistry(*registry)
	if *registry == "" {
		fmt.Fprintln(os.Stderr, "error: --registry is required (set --registry, PODIUM_REGISTRY, or defaults.registry in ~/.podium/sync.yaml)")
		return 2
	}
	if *justification != "" && !*breakGlass {
		fmt.Fprintln(os.Stderr, "error: --justification is only valid with --break-glass")
		return 2
	}
	var body any
	req := map[string]any{}
	if *breakGlass {
		if *justification == "" {
			fmt.Fprintln(os.Stderr, "error: --break-glass requires --justification")
			return 2
		}
		req["break_glass"], req["justification"] = true, *justification
		if len(approvers) > 0 {
			req["approvers"] = []string(approvers)
		}
	}
	if *resetMark {
		req["reset_attestation_mark"] = true
		if *toCommit != "" {
			req["to_commit"] = *toCommit
		}
	}
	if len(req) > 0 {
		body = req
	}
	out, status := doJSON(*registry+"/v1/layers/reingest?id="+neturl.QueryEscape(id), "POST", body)
	if status >= 400 {
		writeRefusedRemovals(os.Stdout, out)
		fmt.Fprintf(os.Stderr, "reingest failed: HTTP %d\n%s\n", status, out)
		return 1
	}
	// Spec: §7.3.1 — the ingest outcome decides the exit status. Fall back to
	// printing the raw response body when the registry answered with something
	// other than a cycle report (a queue-only acknowledgement from a server
	// with no ingest runner wired, or a body that does not decode).
	dropped, ok := writeIngestReport(os.Stdout, os.Stderr, id, out)
	if !ok {
		fmt.Println(string(out))
		return 0
	}
	if dropped > 0 {
		return 1
	}
	return 0
}

// writeRefusedRemovals prints a `removed: <id>` line for each artifact a
// refused cycle removed. A cycle that read the whole snapshot removes the
// artifacts it no longer holds even when it then fails, and the refusal names
// them in details.removed, so the author learns of the removal from the same
// command. A body that carries no such member prints nothing.
//
// Spec: §7.3.1 (Removed artifacts)
func writeRefusedRemovals(stdout io.Writer, body []byte) {
	var envelope struct {
		Details struct {
			Removed []string `json:"removed"`
		} `json:"details"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		return
	}
	// §4.2: a row an earlier release stored can hold a control character.
	for _, id := range envelope.Details.Removed {
		_, _ = fmt.Fprintf(stdout, "removed: %s\n", manifest.QuoteForLine(id))
	}
}

// ingestArtifact is one accepted or unchanged artifact in a reingest response.
type ingestArtifact struct {
	ID      string `json:"id"`
	Version string `json:"version"`
}

// ingestAdvisory is one non-blocking §3.3 advisory raised by an ingest cycle.
type ingestAdvisory struct {
	ArtifactID string `json:"artifact_id"`
	Code       string `json:"code"`
	Severity   string `json:"severity"`
	Message    string `json:"message"`
}

// ingestConflict is one artifact whose stored content differs at the same
// version.
type ingestConflict struct {
	ArtifactID string `json:"artifact_id"`
	Version    string `json:"version"`
	Code       string `json:"code"`
}

// ingestRejection is one artifact the cycle rejected rather than storing.
type ingestRejection struct {
	ArtifactID string `json:"artifact_id"`
	Code       string `json:"code"`
	Reason     string `json:"reason"`
}

// ingestEmbeddingFailure is one artifact stored despite a failed §4.7 embedding
// call.
type ingestEmbeddingFailure struct {
	ArtifactID string `json:"artifact_id"`
	Version    string `json:"version"`
	Reason     string `json:"reason"`
}

// ingestReport is the reingest response body a completed ingest cycle returns.
// Every nested field carries an explicit JSON tag, because encoding/json
// matches an untagged field by exact or case-insensitive name and `artifact_id`
// does not match `ArtifactID`; without the tags each identifier and reason
// decodes as an empty string.
type ingestReport struct {
	// Accepted discriminates a completed cycle from the acknowledgement a
	// registry with no ingest runner returns. Both bodies carry `queued` and
	// `queued_at`, so the presence of `accepted` is the only key that separates
	// them.
	Accepted *int   `json:"accepted"`
	Layer    string `json:"layer"`
	// LintFailures is the number of lint diagnostics the cycle raised, which is
	// a diagnostic count rather than a count of artifacts: one artifact with two
	// diagnostics reports 2. `podium lint` against the source names the
	// artifacts behind them.
	LintFailures      int                      `json:"lint_failures"`
	Artifacts         []ingestArtifact         `json:"artifacts"`
	Advisories        []ingestAdvisory         `json:"advisories"`
	Conflicts         []ingestConflict         `json:"conflicts"`
	Rejected          []ingestRejection        `json:"rejected"`
	EmbeddingFailures []ingestEmbeddingFailure `json:"embedding_failures"`
	// Removed names the artifacts the cycle soft-deleted (§7.3.1).
	Removed []string `json:"removed"`
	// Superseded reports that a later claim, an unregister, a change of the
	// attestation record or trust policy, or an update, a start, or a
	// registration that changed the layer and cleared the cycle's claim
	// stopped this cycle at a check (§7.3.1).
	Superseded bool `json:"superseded"`
}

// writeIngestReport decodes a reingest response and prints the ingest outcome.
// It returns ok == false, having written nothing to either stream, when body
// does not decode or carries no `accepted` key, which leaves the caller's
// fallback print as the only output on that arm.
//
// On a decoded cycle report it writes the accepted and unchanged artifacts and
// the §3.3 advisories to stdout, and each conflicted artifact, each rejected
// artifact, the lint diagnostic count, and each §4.7 embedding failure to
// stderr. dropped is the gate on the exit status, and it sums the conflicts,
// the rejections, and the lint diagnostic count; because lint_failures counts
// diagnostics rather than artifacts, dropped is not a number of artifacts.
//
// Spec: §7.3.1
func writeIngestReport(stdout, stderr io.Writer, layerID string, body []byte) (dropped int, ok bool) {
	var report ingestReport
	if err := json.Unmarshal(body, &report); err != nil || report.Accepted == nil {
		return 0, false
	}
	layer := report.Layer
	if layer == "" {
		layer = layerID
	}
	// §0 quickstart: one `artifact: <id>@<version>   layer: <layer>` line per
	// accepted or unchanged artifact. §4.2: an accepted ID can hold a format
	// character such as U+202E, so it is quoted when it needs to be.
	for _, a := range report.Artifacts {
		_, _ = fmt.Fprintf(stdout, "artifact: %s@%s   layer: %s\n", manifest.QuoteForLine(a.ID), a.Version, layer)
	}
	// §4.6 / §3.3: a non-blocking advisory (for example a cross-layer license
	// change) is reported without changing the exit status. §4.2: the ID and
	// the message, which can name other IDs, are quoted when they need to be.
	for _, a := range report.Advisories {
		_, _ = fmt.Fprintf(stdout, "advisory: %s [%s] %s (%s)\n", manifest.QuoteForLine(a.ArtifactID), a.Severity, manifest.QuoteForLine(a.Message), a.Code)
	}
	// §7.3.1 (Removed artifacts): a soft-deleted artifact is reported without
	// changing the exit status; restoring its package recovers it.
	// §4.2: the soft-deleted row can be one an earlier release stored with a
	// control character in its ID.
	for _, id := range report.Removed {
		_, _ = fmt.Fprintf(stdout, "removed: %s\n", manifest.QuoteForLine(id))
	}
	// §7.3.1: a same-version content conflict is rejected as
	// ingest.immutable_violation even when sibling artifacts ingested. Name each
	// so the author sees which artifact must have its version bumped. A snapshot
	// with only conflicts surfaces as a 409 through the transport arm.
	for _, c := range report.Conflicts {
		_, _ = fmt.Fprintf(stderr, "conflict: %s@%s rejected (%s); bump the version\n", manifest.QuoteForLine(c.ArtifactID), c.Version, c.Code)
	}
	// §13.10 / §4.6 / §4.7.8: an artifact dropped for a non-conflict reason
	// (sensitivity floor, a declared extends:, quota, or a data-plane
	// resource-store failure).
	for _, rj := range report.Rejected {
		printRejected(stderr, rj.ArtifactID, rj.Code, rj.Reason, "")
	}
	if report.LintFailures > 0 {
		_, _ = fmt.Fprintf(stderr, "lint failures: %d\n", report.LintFailures)
	}
	// §7.3.1 (Removed artifacts): supersession is reported without changing
	// the exit status. A later cycle ingests the source, so this one is not a
	// failure, but an empty report would read as a source with nothing new.
	// Spec: §7.3.1 (Removed artifacts) — a later claim, an unregister, a
	// change of the attestation record or the trust policy, and an update, a
	// start, or a registration that changed the layer and cleared the cycle's
	// claim each supersede a cycle, and the response does not say which one
	// did.
	if report.Superseded {
		_, _ = fmt.Fprintf(stderr, "superseded: a later ingest cycle of layer %s, an unregister of the layer, a change of its attestation record or trust policy, or a write that changed the layer and cleared the claim stopped this cycle before it finished; this cycle stopped there and recorded no reference\n", layer)
	}
	// §4.7: the artifact is stored and served, so a failed embedding call is
	// reported without changing the exit status. §4.2: a row an earlier
	// release stored can hold a control character in its ID, so the ID and
	// the reason are escaped.
	for _, ef := range report.EmbeddingFailures {
		_, _ = fmt.Fprintf(stderr, "embedding failure: %s@%s: %s\n", manifest.QuoteForLine(ef.ArtifactID), ef.Version, manifest.QuoteForLine(ef.Reason))
	}
	return len(report.Conflicts) + len(report.Rejected) + report.LintFailures, true
}

// printRejected writes one rejected-artifact line in the format `podium layer
// reingest` and a filesystem-source `podium sync` share, so a reader matches the
// same line from either command. The ID and the reason are quoted under §4.2,
// because a refused ID can hold a control character and a reason can name a
// path that holds the ID. note is the command's own text after the reason,
// which needs no quoting, so it stays outside the quoted reason.
//
// Spec: §4.2 (Artifact IDs in command output), §7.3.1, §13.11.3
func printRejected(w io.Writer, id, code, reason, note string) {
	_, _ = fmt.Fprintf(w, "rejected: %s (%s): %s%s\n", manifest.QuoteForLine(id), code, manifest.QuoteForLine(reason), note)
}

// reportDropped prints a rejected line for each artifact a filesystem-source
// composition dropped under the §4.6 collision rule, the §4.1
// unparseable-manifest rule, the §4.6 no-inheritance rule, or the §4.1
// removed-type rule, with the code and reason each drop carries, and reports
// whether it printed anything, so the caller can set a non-zero exit status.
// A drop whose previous sync output was kept reports that too, and still
// counts as a drop; dryRun selects the wording for a run that wrote nothing,
// whose drop marks the output a real run would keep. The sync commands and
// podium lint call it.
//
// Spec: §4.1, §4.6, §13.11.3
func reportDropped(w io.Writer, dropped []layer.Drop, dryRun bool) bool {
	note := keptOutputNote
	if dryRun {
		note = keptOutputDryRunNote
	}
	for _, d := range dropped {
		// Spec: §13.11.3 — a sync that kept an unparseable artifact's previous
		// output says so on the artifact's rejected line.
		kept := ""
		if d.PreviousOutputKept {
			kept = note
		}
		printRejected(w, d.ArtifactID, d.Code, d.Reason, kept)
	}
	return len(dropped) > 0
}

// reportShadowed names on w each copy a filesystem-source composition
// overrode: the identifier, the layer of the overridden copy, and the
// higher-precedence layer whose copy the run keeps. An overridden copy is no
// failure, so the line does not change the exit status of the sync, the
// override, or the render.
//
// Spec: §4.6 (Same-ID copies), §13.11.3
func reportShadowed(w io.Writer, shadows []filesystem.Shadow) {
	for _, s := range shadows {
		_, _ = fmt.Fprintf(w, "overridden: %s in layer %q; the copy of layer %q is kept\n", manifest.QuoteForLine(s.ArtifactID), s.Overridden, s.Layer)
	}
}

// keptOutputNote is the suffix of the rejected line of an artifact whose
// previous sync output the sync kept, and keptOutputDryRunNote the suffix
// under --dry-run, which writes nothing.
//
// Spec: §13.11.3
const (
	keptOutputNote       = "; the previous sync output was kept"
	keptOutputDryRunNote = "; the previous sync output would be kept"
)

// resolveLayerRegistry resolves the registry URL for the standalone `podium
// layer` subcommands. flagVal is the --registry flag value (already defaulted
// to PODIUM_REGISTRY). When both are empty it falls back to defaults.registry
// in the merged ~/.podium/sync.yaml, the same precedence `podium sync` uses
// (resolveOverrideRegistry). This lets the §14.10 register / reingest / watch
// commands run against the standalone server that `podium serve --standalone`
// bootstrapped into ~/.podium/sync.yaml, with no explicit --registry.
//
// spec: §14.10 — the standalone bootstrap writes defaults.registry into
// ~/.podium/sync.yaml; the layer commands resolve it.
func resolveLayerRegistry(flagVal string) string {
	if flagVal != "" {
		return flagVal
	}
	ws, _ := os.Getwd()
	home, _ := os.UserHomeDir()
	return mergedRegistry(ws, home)
}

// mergedRegistry returns defaults.registry from the merged sync.yaml resolved
// under workspace + home, or "" when none is configured. It is split out from
// resolveLayerRegistry so a unit test can supply explicit directories without
// mutating the process working directory or HOME.
func mergedRegistry(workspace, home string) string {
	if merged, _, _ := sync.LoadMergedConfig(workspace, home); merged != nil {
		return merged.Defaults.Registry
	}
	return ""
}

// requestBase strips the path and query from a full request URL, recovering
// the registry base (scheme://host[:port]) used as the keychain key by
// `podium login`. On a parse failure it returns the input unchanged.
func requestBase(rawURL string) string {
	u, err := neturl.Parse(rawURL)
	if err != nil || u.Host == "" {
		return rawURL
	}
	return u.Scheme + "://" + u.Host
}

// sendsOperatorToken reports whether url addresses an endpoint a public-mode
// registry admits only with the operator token (§7.3.1, §13.10): the
// re-embed, the overlap rebuild, erasure, and the layer endpoints. The layer
// list is among them because the commands share the path, and the registry
// ignores the header on a read.
func sendsOperatorToken(url string) bool {
	u, err := neturl.Parse(url)
	if err != nil {
		return false
	}
	p := u.Path
	return strings.HasSuffix(p, "/v1/admin/reembed") || strings.HasSuffix(p, "/v1/admin/overlap/rebuild") ||
		strings.HasSuffix(p, "/v1/admin/erase") || strings.HasSuffix(p, "/v1/layers") || strings.Contains(p, "/v1/layers/")
}

// jsonClient returns the client of the doJSON requests. It refuses a redirect that leaves
// the request's host, because Go strips only Authorization and cookie headers
// on such a redirect: the operator token header would follow it, and a 307 or
// 308 would resend a body carrying a repo_token.
//
// Spec: §7.3.1, §13.12
func jsonClient() *http.Client {
	return consumerClient("", outbound.WithCheckRedirect(refuseCrossHostRedirect))
}

// refuseCrossHostRedirect is the CheckRedirect of jsonClient. via[0] is the
// request the command made, so every hop is judged against the host the
// operator named rather than against the previous hop. The limit of 10 hops
// matches the default policy of net/http.
func refuseCrossHostRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if !sameHostRedirect(via[0].URL, req.URL) {
		return fmt.Errorf("refusing redirect from %s to %s: the target is another host or port, or drops https", via[0].URL.Host, req.URL.Redacted())
	}
	return nil
}

// sameHostRedirect reports whether a redirect from orig to next stays on the
// host, compared without regard to case. Within one scheme the effective
// port must match. The one scheme change kept is the upgrade from http on
// port 80 to https on port 443, the default port of each; an upgrade between
// other ports could name a different service on the host, and a move from
// https to http would send the token in clear text.
//
// Spec: §13.12
func sameHostRedirect(orig, next *neturl.URL) bool {
	if !strings.EqualFold(orig.Hostname(), next.Hostname()) {
		return false
	}
	from, to := strings.ToLower(orig.Scheme), strings.ToLower(next.Scheme)
	switch {
	case from == to:
		return effectivePort(orig) == effectivePort(next)
	case from == "http" && to == "https":
		return effectivePort(orig) == "80" && effectivePort(next) == "443"
	}
	return false
}

// effectivePort returns u's port, or the default port of its scheme (80 for
// http, 443 for https) when u names none, so https://h and https://h:443
// compare equal.
func effectivePort(u *neturl.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	switch strings.ToLower(u.Scheme) {
	case "http":
		return "80"
	case "https":
		return "443"
	}
	return ""
}

// doJSON makes an HTTP request with optional JSON body and returns
// the response bytes + status code.
func doJSON(url, method string, body any) ([]byte, int) {
	return doJSONHeaders(url, method, body, nil)
}

// doJSONHeaders is doJSON with further request headers, such as the §7.2
// delivery record version a load asks for.
func doJSONHeaders(url, method string, body any, headers map[string]string) ([]byte, int) {
	var buf io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		buf = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, buf)
	if err != nil {
		return []byte(err.Error()), 500
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// spec: §7.6 / §7.6.1 — layer, admin, and quota commands reach
	// authenticated registry endpoints with the caller's identity. Attach the
	// resolved credential (injected session token, then the keychain access
	// token keyed by the registry URL) so the same omission flagged for the
	// read commands does not recur here.
	if tok := readCLIToken(requestBase(url)); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	req.Header.Set(audit.ClientHeader, cliClientHeader())
	// Spec: §7.3.1, §13.10 — a public-mode registry admits the re-embed and
	// overlap rebuild passes, erasure, and the layer writes only with the
	// operator token, so the commands send it when the environment holds one.
	// Every other request goes without it.
	if tok := os.Getenv("PODIUM_OPERATOR_TOKEN"); tok != "" && sendsOperatorToken(url) {
		req.Header.Set(server.OperatorTokenHeader, tok)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := jsonClient().Do(req)
	if err != nil {
		return []byte(err.Error()), 500
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	return out, resp.StatusCode
}

// repoCredentialFlags are the repository-credential flags `podium layer
// register` and `podium layer update` share. The token is taken from a file or
// standard input rather than from a flag value, so it never appears in argv,
// the shell history, or a process listing.
type repoCredentialFlags struct {
	username  *string
	tokenFile *string
	clear     *bool
}

// addRepoCredentialFlags defines the credential flags on fs.
func addRepoCredentialFlags(fs *flag.FlagSet) repoCredentialFlags {
	return repoCredentialFlags{
		username:  fs.String("repo-username", "", "username of the repository credential"),
		tokenFile: fs.String("repo-token-file", "", "file holding the repository token, or - for standard input"),
		clear:     fs.Bool("clear-repo-credential", false, "store no repository credential"),
	}
}

// anySet reports whether the caller set any credential flag.
func (f repoCredentialFlags) anySet(set map[string]bool) bool {
	return set["repo-username"] || set["repo-token-file"] || set["clear-repo-credential"]
}

// members validates the credential flags and returns the request members they
// map to. A username travels only with a token, because the registry stores a
// credential only when repo_token is present. An empty --repo-username is the
// one username that is not refused without a token: it is sent as "" beside a
// token, and otherwise it sends nothing.
//
// Spec: §7.3.1 (Setting, replacing, and removing a repository credential).
func (f repoCredentialFlags) members(set map[string]bool) (map[string]any, error) {
	out := map[string]any{}
	if *f.username != "" && !set["repo-token-file"] {
		return nil, errors.New("--repo-username requires --repo-token-file")
	}
	if set["repo-token-file"] && *f.clear {
		return nil, errors.New("--repo-token-file cannot be combined with --clear-repo-credential")
	}
	if set["repo-token-file"] {
		token, err := readRepoToken(*f.tokenFile)
		if err != nil {
			return nil, err
		}
		out["repo_token"] = token
		if set["repo-username"] {
			out["repo_username"] = *f.username
		}
	}
	if *f.clear {
		out["clear_repo_credential"] = true
	}
	return out, nil
}

// readRepoToken reads the repository token from the file at path, or from
// layerStdin when path is "-". It removes exactly one trailing "\n" or "\r\n",
// the line ending an editor or `echo` leaves, and keeps every other byte so a
// token is sent as the file holds it. The returned error never carries the
// file's contents.
func readRepoToken(path string) (string, error) {
	var (
		raw []byte
		err error
	)
	if path == "-" {
		raw, err = io.ReadAll(layerStdin)
	} else {
		raw, err = os.ReadFile(path)
	}
	if err != nil {
		return "", fmt.Errorf("layer: read --repo-token-file: %w", err)
	}
	token := string(raw)
	if t, ok := strings.CutSuffix(token, "\r\n"); ok {
		token = t
	} else {
		token = strings.TrimSuffix(token, "\n")
	}
	if token == "" {
		return "", errEmptyRepoToken
	}
	return token, nil
}
