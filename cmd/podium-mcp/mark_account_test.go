package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/lennylabs/podium/internal/revmark"
)

// jwtFor returns an unsigned JWT of iss and sub whose sid names one login.
func jwtFor(t *testing.T, iss, sub, sid string) string {
	t.Helper()
	return scopeTestToken(t, map[string]any{"iss": iss, "sub": sub, "sid": sid, "exp": 4102444800})
}

// Spec: §6.5 (Revision marks) — a JWT that names the same issuer and subject
// keeps the end user's marks and session references when the token rotates,
// here to a new login with another sid, in the same process and in a new
// process over the same cache directory. A replayed older record for the
// first `latest` after the rotation is refused against the revision the user
// was served before. Before the fix the account was the digest of every
// stable claim, so the new sid was a new scope and the replay was delivered.
func TestFreshness_JWTRotationKeepsTheEndUsersMarks(t *testing.T) {
	t.Setenv("PODIUM_SESSION_TOKEN", "")
	t.Setenv("PODIUM_SESSION_TOKEN_ENV", "")
	stub, ts := newSubjectStub(t)
	dir := t.TempDir()
	tokenFile := filepath.Join(t.TempDir(), "token")
	s := tokenFileBridge(t, ts.URL, dir, tokenFile)

	writeToken(t, tokenFile, jwtFor(t, "https://idp.acme.com", "alice", "login-1"))
	stub.set("alice", revRecord("team/x", "2.0.0", 200))
	wantServed(t, s.loadArtifact(loadArgs("team/x", "host-session")), "body 2.0.0\n")

	writeToken(t, tokenFile, jwtFor(t, "https://idp.acme.com", "alice", "login-2"))
	stub.set("alice", revRecord("team/x", "1.0.0", 100))
	wantStale(t, s.loadArtifact(loadArgs("team/x", "host-session")), 200)
	wantStale(t, s.loadArtifact(loadArgs("team/x", "other-session")), 200)
	_ = s.resolutions.Close()

	s2 := tokenFileBridge(t, ts.URL, dir, tokenFile)
	writeToken(t, tokenFile, jwtFor(t, "https://idp.acme.com", "alice", "login-3"))
	wantStale(t, s2.loadArtifact(loadArgs("team/x", "")), 200)
}

// Spec: §6.5 (Revision marks) — the same subject under another issuer is
// another end user, so its own older `latest` is delivered.
func TestFreshness_SameSubjectOtherIssuerIsAnotherAccount(t *testing.T) {
	t.Setenv("PODIUM_SESSION_TOKEN", "")
	t.Setenv("PODIUM_SESSION_TOKEN_ENV", "")
	stub, ts := newSubjectStub(t)
	tokenFile := filepath.Join(t.TempDir(), "token")
	s := tokenFileBridge(t, ts.URL, t.TempDir(), tokenFile)

	writeToken(t, tokenFile, jwtFor(t, "https://idp.acme.com", "alice", "l"))
	stub.set("alice", revRecord("team/x", "2.0.0", 200))
	wantServed(t, s.loadArtifact(loadArgs("team/x", "")), "body 2.0.0\n")

	writeToken(t, tokenFile, jwtFor(t, "https://idp.globex.com", "alice", "l"))
	stub.set("alice", revRecord("team/x", "1.0.0", 100))
	wantServed(t, s.loadArtifact(loadArgs("team/x", "")), "body 1.0.0\n")
}

// Spec: §6.5 (Revision marks) — an opaque credential has no account the MCP
// server can read, so every value is a new scope: after a rotation the first
// `latest` answer is accepted without comparison, and the rotated value's own
// later answers are compared with it.
func TestFreshness_OpaqueRotationStartsANewScope(t *testing.T) {
	t.Setenv("PODIUM_SESSION_TOKEN", "")
	t.Setenv("PODIUM_SESSION_TOKEN_ENV", "")
	stub, ts := newSubjectStub(t)
	tokenFile := filepath.Join(t.TempDir(), "token")
	s := tokenFileBridge(t, ts.URL, t.TempDir(), tokenFile)

	writeToken(t, tokenFile, "opaque-token-1")
	stub.set("", revRecord("team/x", "2.0.0", 200))
	wantServed(t, s.loadArtifact(loadArgs("team/x", "")), "body 2.0.0\n")

	writeToken(t, tokenFile, "opaque-token-2")
	stub.set("", revRecord("team/x", "1.0.0", 100))
	wantServed(t, s.loadArtifact(loadArgs("team/x", "")), "body 1.0.0\n")
	stub.set("", revRecord("team/x", "0.9.0", 90))
	wantStale(t, s.loadArtifact(loadArgs("team/x", "")), 100)
}

// Spec: §6.5 (Revision marks) — the account of a JWT is its issuer and
// subject when both are non-empty strings, whatever its other claims, and two
// pairs that differ never share it; any other credential falls back to its
// resolution-cache identity.
func TestMarkAccount(t *testing.T) {
	t.Parallel()
	tok := func(claims map[string]any) string { return scopeTestToken(t, claims) }
	base := markAccount(tok(map[string]any{"iss": "i", "sub": "alice", "sid": "1", "groups": []string{"a"}}))
	if got := markAccount(tok(map[string]any{"iss": "i", "sub": "alice", "sid": "2", "groups": []string{"b"}, "scope": "podium:read"})); got != base {
		t.Error("a token of the same issuer and subject has another account")
	}
	seen := map[string]string{base: "i alice"}
	for name, claims := range map[string]map[string]any{
		"i bob":     {"iss": "i", "sub": "bob"},
		"j alice":   {"iss": "j", "sub": "alice"},
		"ia lice":   {"iss": "ia", "sub": "lice"},
		"i\" alice": {"iss": "i\"", "sub": "alice"},
	} {
		got := markAccount(tok(claims))
		if other, ok := seen[got]; ok {
			t.Errorf("%s shares the account of %s", name, other)
		}
		seen[got] = name
	}
	for name, claims := range map[string]map[string]any{
		"no iss":      {"sub": "alice"},
		"empty sub":   {"iss": "i", "sub": ""},
		"numeric sub": {"iss": "i", "sub": 7},
		"email only":  {"email": "alice@acme.com"},
	} {
		raw := tok(claims)
		if got := markAccount(raw); got != credentialScope(raw) {
			t.Errorf("%s: account %q, want the credential identity", name, got)
		}
	}
	if markAccount("opaque") != credentialScope("opaque") || markAccount("") != anonymousScope {
		t.Error("an opaque or absent credential does not fall back to its identity")
	}
}

// markCount returns the persisted marks of team/x under registry.
func markCount(t *testing.T, r *resolutionCache, registry string) int {
	t.Helper()
	prefix := string(revmark.Key{Registry: registry, ArtifactID: "team/x"}.ArtifactPrefix())
	n := 0
	if err := r.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket(revmark.Bucket()).Cursor()
		for k, _ := c.Seek([]byte(prefix)); k != nil && strings.HasPrefix(string(k), prefix); k, _ = c.Next() {
			n++
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

// Spec: §6.5 (Revision marks) — at most 64 marks are kept per registry and
// artifact ID. Recording one under a 65th scope deletes the lowest, the
// highest survive, another artifact and an unscoped mark of an earlier release
// are untouched, and advancing a scope that holds a mark deletes nothing.
func TestResolutionCache_MarksCappedPerArtifact(t *testing.T) {
	t.Parallel()
	r := newResolutionCache(t.TempDir())
	t.Cleanup(func() { _ = r.Close() })
	const reg = "https://r"
	key := func(scope, id string) revmark.Key { return revmark.Key{Scope: scope, Registry: reg, ArtifactID: id} }
	legacy := []byte(reg + "\x00team/x")
	if err := r.db.Update(func(tx *bolt.Tx) error { return tx.Bucket(revmark.Bucket()).Put(legacy, []byte("1")) }); err != nil {
		t.Fatal(err)
	}
	r.PutLatestAdvancingIn("", key("other", "team/y"), "", "team/y", "1.0.0", "sha256:y", 5, time.Now())
	for i := range 70 {
		r.PutLatestAdvancingIn("", key(fmt.Sprint("scope-", i), "team/x"), "", "team/x", "1.0.0", "sha256:x", uint64(1000+i), time.Now())
		if n := markCount(t, r, reg); n > revmark.MaxMarksPerArtifact {
			t.Fatalf("after %d scopes team/x holds %d marks", i+1, n)
		}
	}
	if n := markCount(t, r, reg); n != revmark.MaxMarksPerArtifact {
		t.Errorf("team/x holds %d marks, want %d", n, revmark.MaxMarksPerArtifact)
	}
	for i, want := range map[int]bool{0: false, 5: false, 6: true, 69: true} {
		if _, ok := r.Reference(key(fmt.Sprint("scope-", i), "team/x"), ""); ok != want {
			t.Errorf("scope-%d kept = %v, want %v", i, ok, want)
		}
	}
	r.PutLatestAdvancingIn("", key("scope-69", "team/x"), "", "team/x", "1.0.0", "sha256:x", 5000, time.Now())
	if _, ok := r.Reference(key("scope-6", "team/x"), ""); !ok {
		t.Error("advancing a held scope evicted another mark")
	}
	if _, ok := r.Reference(key("other", "team/y"), ""); !ok {
		t.Error("team/y's mark was evicted")
	}
	if err := r.db.View(func(tx *bolt.Tx) error {
		if tx.Bucket(revmark.Bucket()).Get(legacy) == nil {
			t.Error("the unscoped mark was evicted")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Spec: §6.5 (Revision marks) — a process whose index DB another holds keeps
// its in-memory marks under the same cap.
func TestResolutionCache_InMemoryMarksCappedPerArtifact(t *testing.T) {
	t.Parallel()
	r := lockedCache(t)
	key := func(scope string) revmark.Key {
		return revmark.Key{Scope: scope, Registry: "https://r", ArtifactID: "team/x"}
	}
	for i := range 70 {
		r.PutLatestAdvancingIn("", key(fmt.Sprint("scope-", i)), "", "team/x", "1.0.0", "sha256:x", uint64(1000+i), time.Now())
	}
	if len(r.mem) != revmark.MaxMarksPerArtifact {
		t.Errorf("in-memory marks = %d, want %d", len(r.mem), revmark.MaxMarksPerArtifact)
	}
	if _, ok := r.Reference(key("scope-5"), ""); ok {
		t.Error("a low in-memory mark survived the cap")
	}
	if _, ok := r.Reference(key("scope-69"), ""); !ok {
		t.Error("the newest in-memory mark was evicted")
	}
}
