package ghactions

import (
	"fmt"
	"strings"

	"github.com/lennylabs/podium/pkg/store"
)

// PresetName is the one value of --trust-preset.
const PresetName = "github-actions"

// Issuer is the OIDC issuer of a GitHub Actions certificate.
const Issuer = "https://token.actions.githubusercontent.com"

// WorkflowPath is the path of the workflow `podium attest init` writes,
// relative to the top of the repository.
const WorkflowPath = ".github/workflows/podium-attest.yml"

// SignedRef is the ref the workflow pushes signed states to and the preset
// registers the layer at.
const SignedRef = "podium/signed"

// PrivateInstance is the Sigstore instance that signs for a private or
// internal repository.
const PrivateInstance = "github"

// WorkflowIdentity returns the certificate identity of the workflow at
// WorkflowPath in the repository fullName, run from branch: the URI GitHub
// writes into the subject alternative name of the signing certificate.
func WorkflowIdentity(fullName, branch string) string {
	return "https://" + Host + "/" + fullName + "/" + WorkflowPath + "@refs/heads/" + branch
}

// Preset is the trust policy that --trust-preset github-actions resolves.
type Preset struct {
	// Ref is the ref the layer is registered at.
	Ref string
	// Mode is the layer's trust_mode.
	Mode string
	// Requirement is the layer's one trust requirement.
	Requirement store.TrustRequirement
}

// Overrides are the explicit flags that replace part of the preset.
type Overrides struct {
	// Mode replaces the require mode when it is not empty.
	Mode string
	// Ref replaces the podium/signed ref when it is not empty.
	Ref string
	// Signers, as <issuer>=<identity> pairs, replace the preset's issuer
	// and identity. Each signer keeps the preset's source and ref binding.
	Signers []string
}

// Resolve builds the preset's policy from the record of a public
// repository. The signer has the GitHub Actions issuer and the identity of
// the repository's podium-attest workflow on its default branch, and its
// binding names the repository's URL, its identifier, and its owner's
// identifier, with the ref of the default branch. An explicit signer
// replaces the issuer and the identity alone, so a certificate of another
// caller of a shared workflow, or of another branch, is still refused.
//
// Spec: §7.3.1 (Trust preset)
func Resolve(rec Record, o Overrides) (Preset, error) {
	p := Preset{Ref: o.ref(), Mode: o.mode()}
	for _, pair := range o.signers(Issuer + "=" + WorkflowIdentity(rec.FullName, rec.DefaultBranch)) {
		issuer, identity, err := SplitSigner(pair)
		if err != nil {
			return Preset{}, err
		}
		s := bindings(rec)
		s.Issuer, s.Identity = issuer, identity
		p.Requirement.Signers = append(p.Requirement.Signers, s)
	}
	return p, nil
}

// SplitSigner splits a --trust-signer value at its first "=" into the
// issuer and the identity, and returns an error when either is empty, which
// covers a value with no "=". `podium layer register` and `update` read
// every --trust-signer through it, with the preset and without.
//
// Spec: §7.3.1 (Layer CLI, Trust preset)
func SplitSigner(pair string) (issuer, identity string, err error) {
	issuer, identity, ok := strings.Cut(pair, "=")
	if !ok || issuer == "" || identity == "" {
		return "", "", fmt.Errorf("--trust-signer %q is not <issuer>=<identity>", pair)
	}
	return issuer, identity, nil
}

// bindings returns a signer with the source and ref binding of rec.
func bindings(rec Record) store.TrustSigner {
	return store.TrustSigner{
		SourceRepository:        rec.Repo().URL(),
		SourceRepositoryID:      formatID(rec.ID),
		SourceRepositoryOwnerID: formatID(rec.OwnerID),
		SourceRepositoryRef:     "refs/heads/" + rec.DefaultBranch,
	}
}

// GenericFlags returns the explicit trust flags of `podium layer register`
// for a repository the preset does not cover, with a placeholder for each
// value a record would supply. The flags carry the mode and the signers that
// o requests, and --ref only when o names one, because without a record no
// podium/signed branch of the preset's workflow is known to exist.
//
// Spec: §7.3.1 (Trust preset)
func GenericFlags(o Overrides) string {
	var flags []string
	if o.Ref != "" {
		flags = append(flags, "--ref "+ShellQuote(o.Ref))
	}
	flags = append(flags, policyFlags(o, "<issuer>=<identity>")...)
	// The placeholders are quoted like every value, so a paste that keeps
	// one reads it as text rather than as a shell redirection.
	flags = append(flags, "--trust-source-repository "+ShellQuote("<repository-url>"),
		"--trust-source-repository-ref "+ShellQuote("refs/heads/<branch>"))
	return strings.Join(flags, " \\\n    ")
}

// ExplicitFlags returns the trust flags of `podium layer register` that
// state without the preset the policy that a registration the preset
// refuses requested: the preset's policy with the ref, the mode, and the
// signers of o in place of the preset's, so running the flags registers the
// policy that was asked for rather than the preset's defaults. Each signer
// keeps the preset's binding, as in Resolve. A zero record writes
// placeholders for the values the command could not read. instance names
// the Sigstore instance, and an empty one leaves --trust-instance out. Each
// value is shell-quoted.
//
// Spec: §7.3.1 (Trust preset)
func ExplicitFlags(repo Repo, rec Record, o Overrides, instance string) string {
	branch, repoID, ownerID, name := "<default-branch>", "<repository-id>", "<owner-id>", repo.FullName()
	if rec.ID > 0 {
		branch, repoID, ownerID, name = rec.DefaultBranch, formatID(rec.ID), formatID(rec.OwnerID), rec.FullName
	}
	flags := []string{"--ref " + ShellQuote(o.ref())}
	flags = append(flags, policyFlags(o, Issuer+"="+WorkflowIdentity(name, branch))...)
	flags = append(flags,
		"--trust-source-repository "+ShellQuote(repoNamed(name).URL()),
		"--trust-source-repository-id "+ShellQuote(repoID),
		"--trust-source-owner-id "+ShellQuote(ownerID),
		"--trust-source-repository-ref "+ShellQuote("refs/heads/"+branch),
	)
	if instance != "" {
		flags = append(flags, "--trust-instance "+ShellQuote(instance))
	}
	return strings.Join(flags, " \\\n    ")
}

// policyFlags returns the --trust flag of the mode o requests and a
// --trust-signer for each signer it requests, in the order given, with
// preset as the one signer when o names none.
func policyFlags(o Overrides, preset string) []string {
	flags := []string{"--trust " + ShellQuote(o.mode())}
	for _, s := range o.signers(preset) {
		flags = append(flags, "--trust-signer "+ShellQuote(s))
	}
	return flags
}

// mode returns the mode o requests: its Mode, or require.
func (o Overrides) mode() string {
	if o.Mode != "" {
		return o.Mode
	}
	return "require"
}

// ref returns the ref o requests: its Ref, or SignedRef.
func (o Overrides) ref() string {
	if o.Ref != "" {
		return o.Ref
	}
	return SignedRef
}

// signers returns the <issuer>=<identity> pairs o requests: its Signers,
// or preset, the preset's own signer, when it names none.
func (o Overrides) signers(preset string) []string {
	if len(o.Signers) > 0 {
		return o.Signers
	}
	return []string{preset}
}
