package ghactions

import (
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/store"
)

var publicRecord = Record{ID: 123456, OwnerID: 7890, FullName: "acme/finance", DefaultBranch: "trunk", Visibility: "public"}

// Spec: §7.3.1 (Trust preset) — the preset resolves mode require, the ref
// podium/signed, and one signer with the GitHub Actions issuer, the
// identity of the repository's podium-attest workflow on its default
// branch, and a binding by URL, repository identifier, owner identifier,
// and the default branch's ref.
func TestResolve_Defaults(t *testing.T) {
	t.Parallel()
	p, err := Resolve(publicRecord, Overrides{})
	if err != nil {
		t.Fatal(err)
	}
	want := store.TrustSigner{
		Issuer:                  "https://token.actions.githubusercontent.com",
		Identity:                "https://github.com/acme/finance/.github/workflows/podium-attest.yml@refs/heads/trunk",
		SourceRepository:        "https://github.com/acme/finance",
		SourceRepositoryID:      "123456",
		SourceRepositoryOwnerID: "7890",
		SourceRepositoryRef:     "refs/heads/trunk",
	}
	if p.Mode != "require" || p.Ref != "podium/signed" || len(p.Requirement.Signers) != 1 || p.Requirement.Signers[0] != want {
		t.Errorf("preset = %+v", p)
	}
}

// Spec: §7.3.1 (Trust preset) — an explicit --trust or --ref replaces the
// mode or the ref, and each explicit --trust-signer replaces the issuer and
// the identity and keeps the binding.
func TestResolve_Overrides(t *testing.T) {
	t.Parallel()
	shared := Issuer + "=" + SharedIdentity(Repo{"acme", ".github"})
	p, err := Resolve(publicRecord, Overrides{Mode: "warn", Ref: "signed", Signers: []string{shared, "https://accounts.google.com=alice@acme.com"}})
	if err != nil {
		t.Fatal(err)
	}
	if p.Mode != "warn" || p.Ref != "signed" || len(p.Requirement.Signers) != 2 {
		t.Fatalf("preset = %+v", p)
	}
	s := p.Requirement.Signers[0]
	if s.Identity != "https://github.com/acme/.github/.github/workflows/podium-attest.yml@refs/heads/main" ||
		s.SourceRepositoryID != "123456" || s.SourceRepositoryRef != "refs/heads/trunk" {
		t.Errorf("shared signer = %+v", s)
	}
	if s := p.Requirement.Signers[1]; s.Issuer != "https://accounts.google.com" || s.Identity != "alice@acme.com" || s.SourceRepositoryOwnerID != "7890" {
		t.Errorf("second signer = %+v", s)
	}
	for _, bad := range []string{"no-equals", "=x", "x="} {
		if _, err := Resolve(publicRecord, Overrides{Signers: []string{bad}}); err == nil {
			t.Errorf("signer %q accepted", bad)
		}
	}
}

// Spec: §7.3.1 (Trust preset) — a refusal names the explicit flags: with
// the record's values when it was read, with placeholders when it was not,
// and with the github instance for a private repository.
func TestExplicitFlags(t *testing.T) {
	t.Parallel()
	got := ExplicitFlags(Repo{"acme", "finance"}, publicRecord, Overrides{}, PrivateInstance)
	for _, want := range []string{
		"--ref podium/signed", "--trust require",
		"--trust-signer https://token.actions.githubusercontent.com=https://github.com/acme/finance/.github/workflows/podium-attest.yml@refs/heads/trunk",
		"--trust-source-repository https://github.com/acme/finance", "--trust-source-repository-id 123456",
		"--trust-source-owner-id 7890", "--trust-source-repository-ref refs/heads/trunk", "--trust-instance github",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("flags lack %q:\n%s", want, got)
		}
	}
	got = ExplicitFlags(Repo{"acme", "finance"}, Record{}, Overrides{Signers: []string{"i=x"}}, "")
	for _, want := range []string{"'<repository-id>'", "'<owner-id>'", "'refs/heads/<default-branch>'", "--trust-signer i=x", "https://github.com/acme/finance"} {
		if !strings.Contains(got, want) {
			t.Errorf("placeholder flags lack %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "--trust-instance") {
		t.Errorf("flags name an instance:\n%s", got)
	}
	// A value with a shell metacharacter is quoted, with an embedded quote
	// escaped, so pasting the flags runs nothing the value holds.
	got = ExplicitFlags(Repo{"acme", "finance"}, publicRecord, Overrides{Signers: []string{"https://i.example=it's $(x)"}}, "")
	if !strings.Contains(got, `--trust-signer 'https://i.example=it'\''s $(x)'`) {
		t.Errorf("signer not quoted:\n%s", got)
	}
	if got := GenericFlags(Overrides{}); got != "--trust require \\\n    --trust-signer '<issuer>=<identity>' \\\n    --trust-source-repository '<repository-url>' \\\n    --trust-source-repository-ref 'refs/heads/<branch>'" {
		t.Errorf("generic flags = %s", got)
	}
}

// Spec: §7.3.1 (Trust preset) — the explicit flags of a refusal state the
// policy the registration requested: the ref of --ref, the mode of --trust,
// and a --trust-signer for each one given, in the order given, in place of
// the preset's values, each shell-quoted, with the preset's binding after
// them. The flags for a repository the preset does not cover carry the same
// mode and signers, and --ref only when one was given.
func TestExplicitFlags_CarryTheOverrides(t *testing.T) {
	t.Parallel()
	o := Overrides{Mode: "warn", Ref: "release/1 x", Signers: []string{"https://i.example=b", "https://i.example=a'b"}}
	sep := " \\\n    "
	want := strings.Join([]string{
		"--ref 'release/1 x'",
		"--trust warn",
		"--trust-signer https://i.example=b",
		`--trust-signer 'https://i.example=a'\''b'`,
		"--trust-source-repository https://github.com/acme/finance",
		"--trust-source-repository-id 123456",
		"--trust-source-owner-id 7890",
		"--trust-source-repository-ref refs/heads/trunk",
		"--trust-instance github",
	}, sep)
	if got := ExplicitFlags(Repo{"acme", "finance"}, publicRecord, o, PrivateInstance); got != want {
		t.Errorf("explicit flags =\n%s\nwant\n%s", got, want)
	}
	// A mode that holds a shell metacharacter is quoted like every value.
	if got := ExplicitFlags(Repo{"acme", "finance"}, Record{}, Overrides{Mode: "warn;id"}, ""); !strings.Contains(got, "--ref podium/signed"+sep+"--trust 'warn;id'"+sep) {
		t.Errorf("quoted mode:\n%s", got)
	}
	want = strings.Join([]string{
		"--ref 'release/1 x'",
		"--trust warn",
		"--trust-signer https://i.example=b",
		`--trust-signer 'https://i.example=a'\''b'`,
		"--trust-source-repository '<repository-url>'",
		"--trust-source-repository-ref 'refs/heads/<branch>'",
	}, sep)
	if got := GenericFlags(o); got != want {
		t.Errorf("generic flags =\n%s\nwant\n%s", got, want)
	}
}

// Spec: §7.3.1 (Layer CLI, Trust preset) — a --trust-signer splits at its
// first "=", and one whose issuer or identity is empty is refused.
func TestSplitSigner(t *testing.T) {
	t.Parallel()
	issuer, identity, err := SplitSigner("https://i.example=a=b")
	if err != nil || issuer != "https://i.example" || identity != "a=b" {
		t.Errorf("SplitSigner = %q, %q, %v", issuer, identity, err)
	}
	for _, bad := range []string{"nonsense", "", "=x", "i="} {
		if _, _, err := SplitSigner(bad); err == nil || !strings.Contains(err.Error(), "is not <issuer>=<identity>") {
			t.Errorf("SplitSigner(%q) = %v, want a refusal", bad, err)
		}
	}
}
