package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/lennylabs/podium/pkg/attest/ghactions"
	"github.com/lennylabs/podium/pkg/store"
)

// presetRequest is what --trust-preset reads from `podium layer register`.
type presetRequest struct {
	name  string
	repo  string
	ref   string
	trust *trustFlags
	set   map[string]bool
}

// presetEnv is what resolving the preset reads besides the flags: the
// environment, the API base URL, and the transport of the one request.
type presetEnv struct {
	getenv    func(string) string
	apiBase   string
	transport http.RoundTripper
	stderr    io.Writer
}

// presetExclusiveFlags are the trust flags the preset sets itself or that
// state another policy. Beside the preset each is a usage error, because the
// preset would otherwise either drop the value or combine it with bindings
// it was not written for. --trust-requirements-file sends trust_requirements,
// which the preset resolves.
//
// Spec: §7.3.1 (Trust preset)
var presetExclusiveFlags = []string{
	"trust-layer-root", "trust-requirements-file", "trust-public-key", "trust-source-repository", "trust-source-owner", "trust-source-repository-id",
	"trust-source-owner-id", "trust-source-repository-ref", "trust-instance", "trust-any-source", "trust-any-ref",
}

// resolveTrustPreset resolves --trust-preset github-actions into the ref,
// trust_mode, and trust_requirements members of the registration, with the
// trust_require_types of --trust-require-type. It returns code -1 with the
// members when the registration proceeds, and the exit code otherwise,
// having written the reason: 2 for a usage error, and 1 for a refusal,
// which registers nothing and names the explicit flags. A --repo outside
// github.com sends no request.
//
// Spec: §7.3.1 (Trust preset)
func resolveTrustPreset(ctx context.Context, req presetRequest, env presetEnv) (map[string]any, int) {
	if code := checkPresetUsage(req, env.stderr); code >= 0 {
		return nil, code
	}
	// Spec: §7.3.1 (Trust preset) — --trust-require-type sets
	// trust_require_types as it does without the preset; the registry applies
	// the §4.7.11 rules to the types.
	members := map[string]any{}
	if err := req.trust.typesMember(req.set, members); err != nil {
		// Unreachable from `podium layer register`: typesMember fails only
		// beside --clear-trust-require-types, which only the update flags
		// define. The guard keeps a future caller with those flags honest.
		_, _ = fmt.Fprintf(env.stderr, "error: %v\n", err)
		return nil, 2
	}
	timeout, err := ghactions.TimeoutFromEnv(env.getenv)
	if err != nil {
		_, _ = fmt.Fprintf(env.stderr, "error: %v\n", err)
		return nil, 2
	}
	rec, code := presetRecord(ctx, req, env, timeout)
	if code >= 0 {
		return nil, code
	}
	p, err := ghactions.Resolve(rec, req.overrides())
	if err != nil {
		// Unreachable: Resolve fails only for a malformed --trust-signer,
		// which checkPresetUsage refused before the request.
		_, _ = fmt.Fprintf(env.stderr, "error: %v\n", err)
		return nil, 2
	}
	members["ref"] = p.Ref
	members["trust_mode"] = p.Mode
	members["trust_requirements"] = []store.TrustRequirement{p.Requirement}
	writeResolvedPreset(env.stderr, rec.FullName, members)
	return members, -1
}

// overrides returns the explicit flags beside the preset that replace part
// of its policy: --trust, --ref, and each --trust-signer. The resolved
// policy and the explicit flags of a refusal both read them from here, so a
// refusal states the policy the registration would have resolved.
//
// Spec: §7.3.1 (Trust preset)
func (req presetRequest) overrides() ghactions.Overrides {
	return ghactions.Overrides{Mode: *req.trust.mode, Ref: req.ref, Signers: req.trust.signers}
}

// presetRecord reads the record of the public repository --repo names. It
// returns code -1 with the record, and 1 otherwise, having written the
// refusal with the explicit flags of the policy the registration requested.
//
// Spec: §7.3.1 (Trust preset)
func presetRecord(ctx context.Context, req presetRequest, env presetEnv, timeout time.Duration) (ghactions.Record, int) {
	types, o := req.trust.types, req.overrides()
	repo, err := ghactions.ParseRepoURL(req.repo)
	if err != nil {
		presetRefusal(env.stderr, fmt.Sprintf("--trust-preset %s covers a --repo on github.com, and %s is not one, so no request was sent", ghactions.PresetName, ghactions.ShellQuote(req.repo)),
			ghactions.GenericFlags(o), types)
		return ghactions.Record{}, 1
	}
	f := ghactions.Fetcher{Base: env.apiBase, Token: ghactions.TokenFromEnv(env.getenv), Timeout: timeout, Transport: env.transport}
	rec, err := f.Fetch(ctx, repo)
	if err != nil {
		presetRefusal(env.stderr, presetFetchReason(repo, err), ghactions.ExplicitFlags(repo, ghactions.Record{}, o, ""), types)
		return ghactions.Record{}, 1
	}
	if rec.FullName != repo.FullName() {
		_, _ = fmt.Fprintf(env.stderr, "error: the GitHub API answers for %s with the record of %s: the repository was renamed, or the letter case of its name differs. An identity built from %s matches no certificate; nothing was registered. Register with --repo %s.\n",
			repo.FullName(), rec.FullName, repo.FullName(), ghactions.ShellQuote(rec.Repo().URL()))
		return ghactions.Record{}, 1
	}
	if !rec.Public() {
		presetRefusal(env.stderr, fmt.Sprintf("the GitHub API reports %s as %s, and --trust-preset %s covers public repositories. GitHub signs for a private or internal repository with its own Sigstore instance, which needs GitHub Enterprise Cloud and the github instance on the registry",
			rec.FullName, visibilityName(rec), ghactions.PresetName),
			ghactions.ExplicitFlags(repo, rec, o, ghactions.PrivateInstance), types)
		return ghactions.Record{}, 1
	}
	return rec, -1
}

// checkPresetUsage returns 2, having written the reason, for a preset
// request that no record can make valid, and -1 otherwise.
func checkPresetUsage(req presetRequest, stderr io.Writer) int {
	if req.name != ghactions.PresetName {
		_, _ = fmt.Fprintf(stderr, "error: --trust-preset %q is no preset; the preset is %s\n", req.name, ghactions.PresetName)
		return 2
	}
	if req.repo == "" {
		_, _ = fmt.Fprintf(stderr, "error: --trust-preset %s applies to a --repo registration\n", ghactions.PresetName)
		return 2
	}
	var conflicts []string
	for _, name := range presetExclusiveFlags {
		if req.set[name] {
			conflicts = append(conflicts, "--"+name)
		}
	}
	if len(conflicts) > 0 {
		_, _ = fmt.Fprintf(stderr, "error: --trust-preset %s sets %s; register with the explicit trust flags in place of the preset to set them\n",
			ghactions.PresetName, strings.Join(conflicts, ", "))
		return 2
	}
	// Spec: §7.3.1 (Trust preset) — a malformed --trust-signer is a usage
	// error that sends no request. Checked after the fetch, it would exit 2
	// for a public repository only after the request, and a refusal would
	// print it among flags that a rerun refuses.
	for _, s := range req.trust.signers {
		if _, _, err := ghactions.SplitSigner(s); err != nil {
			_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
			return 2
		}
	}
	return -1
}

// presetFetchReason states why the record could not be read.
func presetFetchReason(repo ghactions.Repo, err error) string {
	var status *ghactions.StatusError
	if errors.As(err, &status) && status.Code == http.StatusNotFound {
		return fmt.Sprintf("the GitHub API answered HTTP 404 for %s. The repository does not exist, or it is private and GH_TOKEN or GITHUB_TOKEN holds no token that reads it", repo.FullName())
	}
	return fmt.Sprintf("the record of %s could not be read from the GitHub API: %v", repo.FullName(), err)
}

// presetRefusal writes a refusal of the preset with the explicit flags that
// register the layer without it, which carry the --trust, --ref, and
// --trust-signer the registration was given. The flags end with a
// --trust-require-type for each of types, so a registration with them sends
// the trust_require_types the preset would have sent.
//
// Spec: §7.3.1 (Trust preset)
func presetRefusal(w io.Writer, reason, flags string, types []string) {
	for _, t := range types {
		flags += " \\\n    --trust-require-type " + ghactions.ShellQuote(t)
	}
	_, _ = fmt.Fprintf(w, "error: %s. Nothing was registered. Register the layer with the explicit trust flags:\n    %s\n", reason, flags)
}

// visibilityName names the record's visibility for a message. The API
// supplies the value, so it is shell-quoted as every value a refusal
// interpolates.
//
// Spec: §7.3.1 (Trust preset)
func visibilityName(rec ghactions.Record) string {
	if rec.Visibility == "" {
		return "not public"
	}
	return ghactions.ShellQuote(rec.Visibility)
}

// writeResolvedPreset writes the policy the preset resolved, so the operator
// reads what the registration sends.
func writeResolvedPreset(w io.Writer, fullName string, members map[string]any) {
	b, err := json.MarshalIndent(members, "", "  ")
	if err != nil {
		// The members are strings and plain structs, which always marshal.
		return
	}
	_, _ = fmt.Fprintf(w, "trust preset %s resolved for %s:\n%s\n", ghactions.PresetName, fullName, b)
}
