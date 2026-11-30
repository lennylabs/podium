package scim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
)

// FileStore persists the SCIM directory to a JSON file. The
// in-memory `Memory` store handles read paths; mutation paths
// delegate to it and then persist the file atomically.
//
// Suitable for §6.3.1 deployments with hundreds of users / groups
// and infrequent IdP pushes. Heavier deployments should use a
// SQL-backed store.
type FileStore struct {
	// path and memory are set at load. Every write holds memory.mu across
	// the change, the save, and the undo of a failed save.
	path   string
	memory *Memory
}

// LoadFileStore returns a SCIM store pre-populated with every record
// in path. It reads the file when present, creates the parent
// directory at load, and creates the file on the first mutation. A
// missing or empty file loads as an empty store. An unreadable file,
// a malformed file, and a parent directory that cannot be created or
// written are errors, prefixed `scim: read`, `scim: parse`,
// `scim: prepare`, and `scim: probe` respectively, so the caller can
// refuse startup rather than lose every record pushed afterwards.
//
// Spec: §6.3.1, §13.12
func LoadFileStore(path string) (*FileStore, error) {
	if path == "" {
		return nil, errors.New("scim: path required")
	}
	out := &FileStore{path: path, memory: NewMemory()}
	if err := out.load(); err != nil {
		return nil, err
	}
	if err := probeWritable(filepath.Dir(path)); err != nil {
		return nil, err
	}
	return out, nil
}

// probeWritable confirms that save() can write the store: it creates the
// parent directory and then a temporary file in it. save() replaces the
// store by renaming <path>.tmp over it, so the directory's writability is
// what matters and the existing file's mode is not checked. The probe does
// not call save(), which would rewrite the operator's file on every start.
// A remove failure leaves a stray probe file and does not make the store
// unusable, so it is logged.
//
// Spec: §6.3.1, §13.12
func probeWritable(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("scim: prepare %s: %w", dir, err)
	}
	f, err := os.CreateTemp(dir, ".scim-probe-*")
	if err != nil {
		return fmt.Errorf("scim: probe %s: %w", dir, err)
	}
	name := f.Name()
	// Close and Remove cannot be made to fail in a unit test once CreateTemp
	// has succeeded on a local filesystem; the branches stay for a network
	// filesystem that reports a deferred write error at close.
	if err := f.Close(); err != nil {
		return fmt.Errorf("scim: probe %s: %w", dir, err)
	}
	if err := os.Remove(name); err != nil {
		log.Printf("scim: remove probe file %s: %v", name, err)
	}
	return nil
}

type fileStoreSnapshot struct {
	Users  []User  `json:"users"`
	Groups []Group `json:"groups"`
}

func (f *FileStore) load() error {
	data, err := os.ReadFile(f.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("scim: read %s: %w", f.path, err)
	}
	if len(data) == 0 {
		return nil
	}
	var snap fileStoreSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return fmt.Errorf("scim: parse %s: %w", f.path, err)
	}
	for _, u := range snap.Users {
		f.memory.users[u.ID] = u
	}
	for _, g := range snap.Groups {
		f.memory.groups[g.ID] = g
	}
	return nil
}

func (f *FileStore) save() error {
	users := make([]User, 0, len(f.memory.users))
	for _, u := range f.memory.users {
		users = append(users, u)
	}
	sort.Slice(users, func(i, j int) bool { return users[i].ID < users[j].ID })
	groups := make([]Group, 0, len(f.memory.groups))
	for _, g := range f.memory.groups {
		groups = append(groups, g)
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i].ID < groups[j].ID })
	body, err := json.MarshalIndent(fileStoreSnapshot{Users: users, Groups: groups}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
		return err
	}
	tmp := f.path + ".tmp"
	if err := os.WriteFile(tmp, body, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, f.path)
}

// write runs apply against the embedded Memory and persists the result, under
// one hold of the Memory lock so no reader sees a change the file does not
// hold. When the save fails, the directory is restored to its state before
// apply and the error wraps ErrPersist, which the handler answers with 500:
// the identity provider retries a server failure, while a 4xx would tell it
// the request was invalid and leave the change applied until the next
// restart dropped it.
//
// Spec: §6.3.1
func (f *FileStore) write(apply func() error) error {
	f.memory.mu.Lock()
	defer f.memory.mu.Unlock()
	snap := f.memory.snapshotLocked()
	if err := apply(); err != nil {
		return err
	}
	if err := f.save(); err != nil {
		f.memory.restoreLocked(snap)
		log.Printf("scim: write %s: %v; the change is undone", f.path, err)
		return fmt.Errorf("%w: %v", ErrPersist, err)
	}
	return nil
}

// CreateUser delegates to the embedded Memory store and persists.
func (f *FileStore) CreateUser(_ context.Context, u User) (User, error) {
	var out User
	err := f.write(func() (err error) { out, err = f.memory.createUserLocked(u); return err })
	return out, err
}

// GetUser delegates to the embedded Memory store.
func (f *FileStore) GetUser(ctx context.Context, id string) (User, error) {
	return f.memory.GetUser(ctx, id)
}

// ListUsers delegates to the embedded Memory store.
func (f *FileStore) ListUsers(ctx context.Context, filter Filter) ([]User, error) {
	return f.memory.ListUsers(ctx, filter)
}

// ReplaceUser delegates and persists.
func (f *FileStore) ReplaceUser(_ context.Context, id string, u User) (User, error) {
	var out User
	err := f.write(func() (err error) { out, err = f.memory.replaceUserLocked(id, u); return err })
	return out, err
}

// PatchUser delegates and persists.
func (f *FileStore) PatchUser(_ context.Context, id string, apply func(User) (User, error)) (User, error) {
	var out User
	err := f.write(func() (err error) { out, err = f.memory.patchUserLocked(id, apply); return err })
	return out, err
}

// DeleteUser delegates and persists.
func (f *FileStore) DeleteUser(_ context.Context, id string) error {
	return f.write(func() error { return f.memory.deleteUserLocked(id) })
}

// CreateGroup delegates and persists.
func (f *FileStore) CreateGroup(_ context.Context, g Group) (Group, error) {
	var out Group
	err := f.write(func() (err error) { out, err = f.memory.createGroupLocked(g); return err })
	return out, err
}

// GetGroup delegates to the embedded Memory store.
func (f *FileStore) GetGroup(ctx context.Context, id string) (Group, error) {
	return f.memory.GetGroup(ctx, id)
}

// ListGroups delegates to the embedded Memory store.
func (f *FileStore) ListGroups(ctx context.Context, filter Filter) ([]Group, error) {
	return f.memory.ListGroups(ctx, filter)
}

// ReplaceGroup delegates and persists.
func (f *FileStore) ReplaceGroup(_ context.Context, id string, g Group) (Group, error) {
	var out Group
	err := f.write(func() (err error) { out, err = f.memory.replaceGroupLocked(id, g); return err })
	return out, err
}

// PatchGroup delegates and persists.
func (f *FileStore) PatchGroup(_ context.Context, id string, apply func(Group) (Group, error)) (Group, error) {
	var out Group
	err := f.write(func() (err error) { out, err = f.memory.patchGroupLocked(id, apply); return err })
	return out, err
}

// DeleteGroup delegates and persists.
func (f *FileStore) DeleteGroup(_ context.Context, id string) error {
	return f.write(func() error { return f.memory.deleteGroupLocked(id) })
}

// MembersOf delegates to the embedded Memory store.
func (f *FileStore) MembersOf(ctx context.Context, groupName string) ([]string, error) {
	return f.memory.MembersOf(ctx, groupName)
}
