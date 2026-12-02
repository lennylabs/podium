package main

import (
	"errors"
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

// Spec: §6.5 (Revision marks) — the account of a JWT is the digest of its
// claims without the refresh and login claims: two tokens that differ only in
// those share it, two that differ in any other claim, such as the subject the
// registry reads from a claim other than sub, or the groups, do not, and an
// opaque or absent credential keeps its own identity.
func TestMarkAccount(t *testing.T) {
	t.Parallel()
	tok := func(claims map[string]any) string { return scopeTestToken(t, claims) }
	base := markAccount(tok(map[string]any{"iss": "i", "sub": "alice", "groups": []string{"a"}, "sid": "1", "exp": 1, "iat": 1}))
	if got := markAccount(tok(map[string]any{"iss": "i", "sub": "alice", "groups": []string{"a"}, "sid": "2", "session_state": "s", "acr": "1", "amr": []string{"pwd"}, "exp": 2, "iat": 2, "jti": "j"})); got != base {
		t.Error("a token that differs only in refresh and login claims has another account")
	}
	// Per-sign-in and per-request claims of Cognito, Entra ID, and AD FS.
	for claim, value := range map[string]any{
		"event_id": "e-2", "origin_jti": "o-2", "signin_state": []string{"kmsi"},
		"ipaddr": "203.0.113.7", "authmethod": "urn:oasis:names:tc:SAML:2.0:ac:classes:Password",
	} {
		claims := map[string]any{"iss": "i", "sub": "alice", "groups": []string{"a"}}
		claims[claim] = value
		if got := markAccount(tok(claims)); got != base {
			t.Errorf("a token that differs only in %s has another account", claim)
		}
	}
	seen := map[string]string{base: "base"}
	for name, claims := range map[string]map[string]any{
		"i bob":         {"iss": "i", "sub": "bob", "groups": []string{"a"}},
		"j alice":       {"iss": "j", "sub": "alice", "groups": []string{"a"}},
		"other groups":  {"iss": "i", "sub": "alice", "groups": []string{"b"}},
		"uid alice":     {"iss": "i", "sub": "svc-agent-runtime", "uid": "alice"},
		"uid bob":       {"iss": "i", "sub": "svc-agent-runtime", "uid": "bob"},
		"no subject":    {"iss": "i"},
		"email only":    {"email": "alice@acme.com"},
		"numeric sub 7": {"iss": "i", "sub": 7},
	} {
		got := markAccount(tok(claims))
		if other, ok := seen[got]; ok {
			t.Errorf("%s shares the account of %s", name, other)
		}
		seen[got] = name
	}
	if markAccount("opaque") != credentialScope("opaque") || markAccount("") != anonymousScope {
		t.Error("an opaque or absent credential does not fall back to its identity")
	}
}

// Spec: §6.5 (Revision marks) — a registry that reads the subject from a
// claim other than sub, as PODIUM_OAUTH_SUBJECT_CLAIM=uid configures, tells
// apart two callers whose tokens share sub. Their marks stay apart over one
// cache directory: alice is accepted at revision 200, and bob's own `latest`
// at revision 100 is delivered. Before the fix the account was iss and sub,
// so bob was refused against alice's revision.
func TestFreshness_SubjectClaimOtherThanSubKeepsCallersApart(t *testing.T) {
	t.Setenv("PODIUM_SESSION_TOKEN", "")
	t.Setenv("PODIUM_SESSION_TOKEN_ENV", "")
	stub, ts := newClaimStub(t, "uid")
	dir := t.TempDir()
	tokens := t.TempDir()
	claims := func(uid string) map[string]any {
		return map[string]any{"iss": "https://idp.acme.com", "sub": "svc-agent-runtime", "uid": uid, "exp": 4102444800}
	}
	aliceFile, bobFile := filepath.Join(tokens, "alice"), filepath.Join(tokens, "bob")
	writeToken(t, aliceFile, scopeTestToken(t, claims("alice")))
	writeToken(t, bobFile, scopeTestToken(t, claims("bob")))

	a := tokenFileBridge(t, ts.URL, dir, aliceFile)
	stub.set("alice", revRecord("team/x", "2.0.0", 200))
	wantServed(t, a.loadArtifact(loadArgs("team/x", "")), "body 2.0.0\n")
	_ = a.resolutions.Close()

	b := tokenFileBridge(t, ts.URL, dir, bobFile)
	stub.set("bob", revRecord("team/x", "1.0.0", 100))
	wantServed(t, b.loadArtifact(loadArgs("team/x", "")), "body 1.0.0\n")
}

// Spec: §6.5 (Revision marks) — the cap deletes the marks of opaque
// credentials before an account's. alice's JWT account is accepted at
// revision 100; another process over the same cache directory then rotates an
// opaque token 64 times, each loading team/x at revision 200; a replay of
// revision 50 to alice is still refused against her mark. Before the fix the
// cap deleted the lowest revision, alice's, and the replay was delivered.
func TestFreshness_CapKeepsALiveAccountAcrossOpaqueChurn(t *testing.T) {
	t.Setenv("PODIUM_SESSION_TOKEN", "")
	t.Setenv("PODIUM_SESSION_TOKEN_ENV", "")
	stub, ts := newSubjectStub(t)
	dir := t.TempDir()
	tokens := t.TempDir()
	aliceFile, churnFile := filepath.Join(tokens, "alice"), filepath.Join(tokens, "churn")
	writeToken(t, aliceFile, jwtFor(t, "https://idp.acme.com", "alice", "l"))

	a := tokenFileBridge(t, ts.URL, dir, aliceFile)
	stub.set("alice", revRecord("team/x", "1.0.0", 100))
	wantServed(t, a.loadArtifact(loadArgs("team/x", "")), "body 1.0.0\n")
	_ = a.resolutions.Close()

	c := tokenFileBridge(t, ts.URL, dir, churnFile)
	stub.set("", revRecord("team/x", "2.0.0", 200))
	for i := range revmark.MaxMarksPerArtifact {
		writeToken(t, churnFile, fmt.Sprint("opaque-token-", i))
		wantServed(t, c.loadArtifact(loadArgs("team/x", "")), "body 2.0.0\n")
	}
	_ = c.resolutions.Close()

	a2 := tokenFileBridge(t, ts.URL, dir, aliceFile)
	stub.set("alice", revRecord("team/x", "0.5.0", 50))
	wantStale(t, a2.loadArtifact(loadArgs("team/x", "")), 100)
}

// secs returns the time n seconds after the epoch.
func secs(n int) time.Time { return time.Unix(int64(n), 0) }

// Spec: §6.5 (Revision marks) — an accepted answer that keeps the mark's
// revision and a revalidated delivery record a use, so an account used after
// the others were written keeps its mark when a new scope needs room, and a
// use of a mark that does not exist creates none. Before the fix the order was
// by last write alone. The uses here come at least 60 seconds after the
// recorded ones, so each is recorded.
func TestResolutionCache_UsesOrderEvictionByLastUse(t *testing.T) {
	t.Parallel()
	for _, via := range []string{"revalidated delivery", "lower answer admitted"} {
		for name, r := range map[string]*resolutionCache{"index DB": newResolutionCache(t.TempDir()), "in memory": lockedCache(t)} {
			t.Cleanup(func() { _ = r.Close() })
			key := func(scope string) revmark.Key {
				return revmark.Key{Scope: scope, Registry: "https://r", ArtifactID: "team/x", Layer: revmark.ReservedLayer}
			}
			r.PutLatestAdvancingIn("", key("a-alice"), "", "team/x", "1.0.0", "sha256:x", 100, secs(0))
			for i := 1; i < revmark.MaxMarksPerArtifact; i++ {
				r.PutLatestAdvancingIn("", key(fmt.Sprint("a-", i)), "", "team/x", "1.0.0", "sha256:x", 200, secs(i))
			}
			if via == "revalidated delivery" {
				r.refreshLatestAndTouch("", "team/x", key("a-alice"), secs(120))
			} else {
				r.PutLatestAdvancingIn("", key("a-alice"), "", "team/x", "0.9.0", "sha256:w", 90, secs(120))
			}
			r.refreshLatestAndTouch("", "team/x", key("a-absent"), secs(120))
			r.PutLatestAdvancingIn("", key("a-new"), "", "team/x", "1.0.0", "sha256:x", 200, secs(121))
			if ref, ok := r.Reference(key("a-alice"), ""); !ok || ref != 100 {
				t.Errorf("%s, %s: alice's used mark = (%d, %v), want 100 kept", via, name, ref, ok)
			}
			if _, ok := r.Reference(key("a-1"), ""); ok {
				t.Errorf("%s, %s: the least recently used mark a-1 survived", via, name)
			}
			if _, ok := r.Reference(key("a-absent"), ""); ok {
				t.Errorf("%s, %s: a use created a mark", via, name)
			}
		}
	}
}

// storedUse returns the recorded last use of the mark k names, in seconds.
func storedUse(t *testing.T, r *resolutionCache, k revmark.Key) int64 {
	t.Helper()
	if r.db == nil {
		return int64(r.mem[string(k.Encode())].written) / 1e6
	}
	var m storedMark
	if err := r.db.View(func(tx *bolt.Tx) error {
		m, _ = peekMark(tx.Bucket(revmark.Bucket()), k.Encode())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return int64(m.written) / 1e6
}

// Spec: §6.5 (Revision marks) — a use is recorded only when the recorded one
// is at least 60 seconds old, so a mark in use costs at most one write a
// minute beyond the writes that advance it. Within that interval the
// recorded use stays put, so an account whose last recorded use is older than
// every other mark's write loses its mark to the cap, as the spec's
// granularity states.
func TestResolutionCache_UseRecordedAtMostOncePerInterval(t *testing.T) {
	t.Parallel()
	for name, r := range map[string]*resolutionCache{"index DB": newResolutionCache(t.TempDir()), "in memory": lockedCache(t)} {
		t.Cleanup(func() { _ = r.Close() })
		key := func(scope string) revmark.Key {
			return revmark.Key{Scope: scope, Registry: "https://r", ArtifactID: "team/x", Layer: revmark.ReservedLayer}
		}
		alice := key("a-alice")
		r.PutLatestAdvancingIn("", alice, "", "team/x", "1.0.0", "sha256:x", 100, secs(0))
		r.refreshLatestAndTouch("", "team/x", alice, secs(59))
		r.PutLatestAdvancingIn("", alice, "", "team/x", "0.9.0", "sha256:w", 90, secs(59))
		if got := storedUse(t, r, alice); got != 0 {
			t.Errorf("%s: a use 59 s after the last was recorded at %d", name, got)
		}
		r.refreshLatestAndTouch("", "team/x", alice, secs(60))
		if got := storedUse(t, r, alice); got != 60 {
			t.Errorf("%s: a use 60 s after the last was not recorded (%d)", name, got)
		}
		r.refreshLatestAndTouch("", "team/x", alice, secs(30))
		if got := storedUse(t, r, alice); got != 60 {
			t.Errorf("%s: a use that reads before the recorded one moved it to %d", name, got)
		}
		// Granularity: 63 other marks written after alice's recorded use and
		// within 60 s of a use that was skipped evict alice's mark.
		for i := 1; i < revmark.MaxMarksPerArtifact; i++ {
			r.PutLatestAdvancingIn("", key(fmt.Sprint("a-", i)), "", "team/x", "1.0.0", "sha256:x", 200, secs(60+i))
		}
		r.refreshLatestAndTouch("", "team/x", alice, secs(100))
		r.PutLatestAdvancingIn("", key("a-new"), "", "team/x", "1.0.0", "sha256:x", 200, secs(101))
		if _, ok := r.Reference(alice, ""); ok {
			t.Errorf("%s: alice's mark survived although her recorded use was the oldest", name)
		}
	}
}

// Spec: §6.5 (Revision marks) — a revalidated delivery restarts the latest
// entry's time to live and records the use in one transaction, and leaves an
// entry or a bucket that is not there alone.
func TestResolutionCache_RefreshLatestAndTouch(t *testing.T) {
	t.Parallel()
	r := newResolutionCache(t.TempDir())
	t.Cleanup(func() { _ = r.Close() })
	k := revmark.Key{Scope: "a-x", Registry: "https://r", ArtifactID: "team/x", Layer: revmark.ReservedLayer}
	r.PutLatestAdvancingIn("", k, "", "team/x", "1.0.0", "sha256:x", 100, secs(0))
	r.refreshLatestAndTouch("", "team/x", k, secs(90))
	if e, ok := r.getEntry(resolutionKey("", "team/x", "")); !ok || !e.FetchedAt.Equal(secs(90)) {
		t.Errorf("latest entry fetched at %v, want %v", e.FetchedAt, secs(90))
	}
	if got := storedUse(t, r, k); got != 90 {
		t.Errorf("use = %d, want 90", got)
	}
	r.refreshLatestAndTouch("", "team/none", k, secs(200))
	if _, ok := r.getEntry(resolutionKey("", "team/none", "")); ok {
		t.Error("a refresh created a latest entry")
	}
	if err := r.db.Update(func(tx *bolt.Tx) error { return tx.DeleteBucket(resolutionBucket) }); err != nil {
		t.Fatal(err)
	}
	r.refreshLatestAndTouch("", "team/x", k, secs(300))
	if got := storedUse(t, r, k); got != 300 {
		t.Errorf("use without a resolution bucket = %d, want 300", got)
	}
	var nilCache *resolutionCache
	nilCache.refreshLatestAndTouch("", "team/x", k, secs(1))
	if _, ok := peekMark(nil, k.Encode()); ok {
		t.Error("a nil bucket holds a mark")
	}
}

// Spec: §6.5 (Revision marks) — an account that keeps loading through HEAD
// revalidation keeps its mark while other accounts come and go. alice loads
// team/x at revision 100, 63 other accounts each load revision 200 over the
// same cache directory, alice loads again through a HEAD match, and one more
// account loads; a replay of revision 50 to alice is then refused. Before the
// fix the revalidated load did not count as a use, the cap evicted alice's
// mark, and the replay was delivered.
func TestFreshness_RevalidatedLoadsKeepAnActiveAccount(t *testing.T) {
	t.Setenv("PODIUM_SESSION_TOKEN", "")
	t.Setenv("PODIUM_SESSION_TOKEN_ENV", "")
	stub, ts := newSubjectStub(t)
	dir := t.TempDir()
	tokens := t.TempDir()
	aliceFile, churnFile := filepath.Join(tokens, "alice"), filepath.Join(tokens, "churn")
	writeToken(t, aliceFile, jwtFor(t, "https://idp.acme.com", "alice", "l"))
	churn := func(i int) {
		t.Helper()
		writeToken(t, churnFile, scopeTestToken(t, map[string]any{"iss": "https://idp.acme.com", "sub": "bob", "groups": []string{fmt.Sprint("g", i)}}))
	}
	stub.set("alice", revRecord("team/x", "1.0.0", 100))
	stub.set("bob", revRecord("team/x", "2.0.0", 200))

	a := tokenFileBridge(t, ts.URL, dir, aliceFile)
	wantServed(t, a.loadArtifact(loadArgs("team/x", "")), "body 1.0.0\n")
	_ = a.resolutions.Close()

	b := tokenFileBridge(t, ts.URL, dir, churnFile)
	for i := 1; i < revmark.MaxMarksPerArtifact; i++ {
		churn(i)
		wantServed(t, b.loadArtifact(loadArgs("team/x", "")), "body 2.0.0\n")
	}
	_ = b.resolutions.Close()

	heads := stub.headCount()
	a2 := tokenFileBridge(t, ts.URL, dir, aliceFile)
	// The loads of this test come within a second; record every use so the
	// 60-second interval does not hide the revalidated one.
	a2.resolutions.touchGap = 0
	wantServed(t, a2.loadArtifact(loadArgs("team/x", "")), "body 1.0.0\n")
	if stub.headCount() != heads+1 {
		t.Fatalf("alice's second load was not a HEAD revalidation")
	}
	_ = a2.resolutions.Close()

	b2 := tokenFileBridge(t, ts.URL, dir, churnFile)
	churn(revmark.MaxMarksPerArtifact)
	wantServed(t, b2.loadArtifact(loadArgs("team/x", "")), "body 2.0.0\n")
	_ = b2.resolutions.Close()

	a3 := tokenFileBridge(t, ts.URL, dir, aliceFile)
	stub.set("alice", revRecord("team/x", "0.5.0", 50))
	wantStale(t, a3.loadArtifact(loadArgs("team/x", "")), 100)
}

// Spec: §6.5 (Revision marks) — the cap deletes the least recently written
// mark: an account written again survives older ones, and among accounts
// alone the oldest write goes first.
func TestEvictionVictim(t *testing.T) {
	t.Parallel()
	const prefix = "r\x00team/x\x00@\x00"
	held := []heldMark{
		{key: prefix + "a1", written: 1},
		{key: prefix + "o1", written: 9},
		{key: prefix + "o2", written: 5},
		{key: prefix + "a2", written: 0},
	}
	if got := held[evictionVictim(held)].key; got != prefix+"o2" {
		t.Errorf("victim = %q, want the older opaque mark o2", got)
	}
	accounts := []heldMark{{key: prefix + "a1", written: 3}, {key: prefix + "a3", written: 2}, {key: prefix + "a2", written: 2}}
	if got := accounts[evictionVictim(accounts)].key; got != prefix+"a2" {
		t.Errorf("victim = %q, want a2 (oldest write, lower key on a tie)", got)
	}
}

// Spec: §6.5 (Revision marks) — when the cap cannot delete a mark, the index
// transaction fails as a whole: no new mark is recorded and the latest entry
// is unchanged.
func TestResolutionCache_CapFailureRecordsNothing(t *testing.T) {
	t.Parallel()
	r := newResolutionCache(t.TempDir())
	t.Cleanup(func() { _ = r.Close() })
	key := func(scope string) revmark.Key {
		return revmark.Key{Scope: scope, Registry: "https://r", ArtifactID: "team/x", Layer: revmark.ReservedLayer}
	}
	for i := range revmark.MaxMarksPerArtifact {
		r.PutLatestAdvancingIn("", key(fmt.Sprint("a", i)), "", "team/x", "1.0.0", "sha256:x", 100, time.UnixMicro(int64(i)))
	}
	r.deleteMark = func(*bolt.Bucket, []byte) error { return errors.New("injected delete failure") }
	r.PutLatestAdvancingIn("", key("a-new"), "", "team/x", "9.9.9", "sha256:y", 900, time.UnixMicro(1000))
	if _, ok := r.Reference(key("a-new"), ""); ok {
		t.Error("a mark was recorded although the cap failed")
	}
	if got := latestVersion(t, r, "team/x"); got != "1.0.0" {
		t.Errorf("latest entry = %q after a failed cap, want 1.0.0", got)
	}
	if n := markCount(t, r, "https://r"); n != revmark.MaxMarksPerArtifact {
		t.Errorf("marks = %d, want %d", n, revmark.MaxMarksPerArtifact)
	}
}

// Spec: §6.5 (Revision marks) — a stored mark holds the revision and the
// write time; a value with the revision alone reads with write time 0, and a
// value whose write time does not parse is unreadable.
func TestParseMark(t *testing.T) {
	t.Parallel()
	if m, err := parseMark(storedMark{revision: 7, written: 9}.encode()); err != nil || m != (storedMark{revision: 7, written: 9}) {
		t.Errorf("round trip = %+v, %v", m, err)
	}
	if m, err := parseMark([]byte("7")); err != nil || m != (storedMark{revision: 7}) {
		t.Errorf("revision alone = %+v, %v", m, err)
	}
	for _, bad := range []string{"x", "7 x", "-1 2"} {
		if _, err := parseMark([]byte(bad)); err == nil {
			t.Errorf("parseMark(%q) accepted", bad)
		}
	}
}

// markCount returns the persisted marks of team/x under registry.
func markCount(t *testing.T, r *resolutionCache, registry string) int {
	t.Helper()
	prefix := string(revmark.Key{Registry: registry, ArtifactID: "team/x", Layer: revmark.ReservedLayer}.ArtifactPrefix())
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
	key := func(scope, id string) revmark.Key {
		return revmark.Key{Scope: scope, Registry: reg, ArtifactID: id, Layer: revmark.ReservedLayer}
	}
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
		return revmark.Key{Scope: scope, Registry: "https://r", ArtifactID: "team/x", Layer: revmark.ReservedLayer}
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
