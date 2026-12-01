package scim

import (
	"errors"
	"testing"
)

// Spec: §6.3.1 — a generated id that already names a stored resource refuses
// the creation rather than replacing that resource. A random id makes the
// collision improbable, so the test substitutes a generator that repeats.
func TestMemory_GeneratedIDCollisionRefused(t *testing.T) {
	t.Parallel()
	m := NewMemory()
	m.newID = func() string { return "same" }
	ctx := t.Context()
	first, err := m.CreateUser(ctx, "acme", User{UserName: "alice"})
	if err != nil {
		t.Fatalf("create alice: %v", err)
	}
	if _, err := m.CreateUser(ctx, "acme", User{UserName: "bob"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("create bob on a repeated id: err = %v, want ErrConflict", err)
	}
	if u, _ := m.GetUser(ctx, "acme", first.ID); u.UserName != "alice" {
		t.Fatalf("%s = %q after refused create, want alice", first.ID, u.UserName)
	}
	g, err := m.CreateGroup(ctx, "acme", Group{DisplayName: "eng", MemberIDs: []string{first.ID}})
	if err != nil {
		t.Fatalf("create eng: %v", err)
	}
	if _, err := m.CreateGroup(ctx, "acme", Group{DisplayName: "ops"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("create ops on a repeated id: err = %v, want ErrConflict", err)
	}
	if got, _ := m.GetGroup(ctx, "acme", g.ID); got.DisplayName != "eng" {
		t.Fatalf("%s = %q after refused create, want eng", g.ID, got.DisplayName)
	}
}
