package store

import (
	"database/sql"
	"errors"
	"testing"
)

// Spec: §7.3.1 (Declared layers) — the start compares a repo with the URL
// userinfo and the '@' that ends it removed, byte for byte, where the value
// parses as a URL with a non-empty scheme and userinfo, and as a whole value
// otherwise. An http value with '@' after its authority still parses with
// userinfo, so its userinfo is removed although repourl.Split refuses it.
// Every expected value is a literal.
func TestRepoComparisonForm(t *testing.T) {
	t.Parallel()
	cases := []struct{ in, want string }{
		{"https://alice:s3cr3t@git.acme.com/acme/a.git", "https://git.acme.com/acme/a.git"},
		{"HTTPS://t0k3n@git.acme.com/acme/a.git", "HTTPS://git.acme.com/acme/a.git"},
		{"https://@git.acme.com/acme/a.git", "https://git.acme.com/acme/a.git"},
		{"https://a@b:c@git.acme.com/x.git", "https://git.acme.com/x.git"},
		{"https://t0k3n@git.acme.com/acme/a@b.git", "https://git.acme.com/acme/a@b.git"},
		{"ssh://git@git.acme.com/acme/a.git", "ssh://git.acme.com/acme/a.git"},
		{"https://t0k3n@git.acme.com?x", "https://git.acme.com?x"},
		{"https://git.acme.com/acme/a.git", "https://git.acme.com/acme/a.git"},
		{"git@git.acme.com:acme/a.git", "git@git.acme.com:acme/a.git"},
		{"/srv/git/acme.git", "/srv/git/acme.git"},
		{"//t0k3n@git.acme.com/x", "//t0k3n@git.acme.com/x"},
		{"https://alice:s3cr3t\x7f@git.acme.com/x", "https://alice:s3cr3t\x7f@git.acme.com/x"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := repoComparisonForm(tc.in); got != tc.want {
			t.Errorf("repoComparisonForm(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// Spec: §7.3.1 (Patch semantics on the update body, Declared layers,
// Repository credentials) — a SQL store compares the stored row in the form it
// reads back as: a row whose credential sits in repo_userinfo and a row an
// earlier release stored with the credential in the repo column compare as
// the same registration, and a config the write rule refuses is refused.
func TestLiveWriteClears(t *testing.T) {
	t.Parallel()
	held := LayerConfig{SourceType: "git", Repo: "https://git.acme.com/acme/a.git", Ref: "main"}
	split := sql.NullString{String: "old", Valid: true}
	next := LayerConfig{SourceType: "git", Repo: "https://new@git.acme.com/acme/a.git", Ref: "main"}
	legacy := LayerConfig{SourceType: "git", Repo: "https://old@git.acme.com/acme/a.git", Ref: "main"}
	moved := next
	moved.Repo = "https://new@git.acme.com/acme/b.git"
	refused := LayerConfig{Repo: "https://git.acme.com/acme/b.git", RegisteredRepo: "https://t@git.acme.com/acme/a.git"}
	got := []bool{}
	for _, c := range []struct {
		held     LayerConfig
		userinfo sql.NullString
		next     LayerConfig
	}{{held, split, next}, {legacy, sql.NullString{}, next}, {held, split, moved}} {
		clears, err := liveWriteClears(c.held, c.userinfo, c.next, sourceRuleStart)
		got = append(got, clears, err == nil)
	}
	_, err := liveWriteClears(held, split, refused, sourceRuleStart)
	got = append(got, errors.Is(err, ErrRepoCredentialMismatch))
	want := []bool{false, true, false, true, true, true, true}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("liveWriteClears = %v, want %v", got, want)
		}
	}
}
