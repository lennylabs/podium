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
	"sync"
)

// FileStore persists every tenant's SCIM directory to one JSON file, in
// which each record names its tenant. The in-memory `Memory` store handles
// read paths; mutation paths delegate to it and then persist the file
// atomically.
//
// Suitable for §6.3.1 deployments with hundreds of users / groups
// and infrequent IdP pushes. Heavier deployments should use a
// SQL-backed store.
type FileStore struct {
	// mu serializes writers, because every save rewrites the one file that
	// holds all tenants. A writer also holds its tenant's directory lock
	// across the change, the save, and the undo of a failed save, so no
	// reader of that tenant sees a change the file does not hold. Readers
	// take only their tenant's directory lock and never wait on mu.
	mu     sync.Mutex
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
// A record that names no tenant was written by a release without per-tenant
// directories. It loads into legacyTenant, which a single-tenant registry
// sets to its sole tenant. A multi-tenant registry passes "", because it
// cannot tell which tenant's identity provider pushed the record, and such a
// record is then an error prefixed `scim: tenant`.
//
// Spec: §4.7.1, §6.3.1, §13.12
func LoadFileStore(path, legacyTenant string) (*FileStore, error) {
	if path == "" {
		return nil, errors.New("scim: path required")
	}
	out := &FileStore{path: path, memory: NewMemory()}
	if err := out.load(legacyTenant); err != nil {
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

func (f *FileStore) load(legacyTenant string) error {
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
		d, err := f.loadDir(u.TenantID, legacyTenant, "user", u.ID)
		if err != nil {
			return err
		}
		u.TenantID = d.tenant
		d.users[u.ID] = u
	}
	for _, g := range snap.Groups {
		d, err := f.loadDir(g.TenantID, legacyTenant, "group", g.ID)
		if err != nil {
			return err
		}
		g.TenantID = d.tenant
		d.groups[g.ID] = g
	}
	return nil
}

// loadedDir is the directory a loaded record goes into and the tenant it
// belongs to.
type loadedDir struct {
	*directory
	tenant string
}

// loadDir returns the directory a loaded record joins: the tenant the record
// names, or legacyTenant for a record that names none.
func (f *FileStore) loadDir(tenant, legacyTenant, kind, id string) (loadedDir, error) {
	if tenant == "" {
		tenant = legacyTenant
	}
	if tenant == "" {
		return loadedDir{}, fmt.Errorf("scim: tenant %s: %s %q names no tenant, and a multi-tenant registry cannot assign one", f.path, kind, id)
	}
	d, ok := f.memory.dirs[tenant]
	if !ok {
		d = newDirectory()
		f.memory.dirs[tenant] = d
	}
	return loadedDir{directory: d, tenant: tenant}, nil
}

// save writes every tenant's directory to the file. The caller holds f.mu
// and the write lock of held, the directory it changed. Every other
// directory is read under its read lock; no writer holds one of those write
// locks, because every writer holds f.mu first.
func (f *FileStore) save(held *directory) error {
	f.memory.mu.RLock()
	dirs := make([]*directory, 0, len(f.memory.dirs))
	for _, d := range f.memory.dirs {
		dirs = append(dirs, d)
	}
	f.memory.mu.RUnlock()
	var users []User
	var groups []Group
	for _, d := range dirs {
		if d != held {
			d.mu.RLock()
		}
		for _, u := range d.users {
			users = append(users, u)
		}
		for _, g := range d.groups {
			groups = append(groups, g)
		}
		if d != held {
			d.mu.RUnlock()
		}
	}
	sort.Slice(users, func(i, j int) bool {
		return users[i].TenantID+"\x00"+users[i].ID < users[j].TenantID+"\x00"+users[j].ID
	})
	sort.Slice(groups, func(i, j int) bool {
		return groups[i].TenantID+"\x00"+groups[i].ID < groups[j].TenantID+"\x00"+groups[j].ID
	})
	if users == nil {
		users = []User{}
	}
	if groups == nil {
		groups = []Group{}
	}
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

// write runs fn on tenant's directory and persists the result. When the
// save fails, the directory is restored to its state before fn (and a
// directory the write created is removed), and the error wraps ErrPersist,
// which the handler answers with 500: the identity provider retries a server
// failure, while a 4xx would tell it the request was invalid and leave the
// change applied until the next restart dropped it.
//
// Spec: §4.7.1, §6.3.1
func (f *FileStore) write(tenant string, create bool, fn func(d *directory) error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, created, err := f.memory.dirFor(tenant, create)
	if err != nil {
		return err
	}
	if d == nil {
		return fn(newDirectory())
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	snap := d.snapshot()
	if err := fn(d); err != nil {
		return err
	}
	if err := f.save(d); err != nil {
		d.restore(snap)
		if created {
			f.memory.drop(tenant, d)
		}
		log.Printf("scim: write %s: %v; the change is undone", f.path, err)
		return fmt.Errorf("%w: %v", ErrPersist, err)
	}
	return nil
}

// CreateUser delegates to the embedded Memory store and persists.
func (f *FileStore) CreateUser(_ context.Context, tenant string, u User) (User, error) {
	var out User
	err := f.write(tenant, true, func(d *directory) (err error) {
		out, err = d.createUser(tenant, u, f.memory.newID)
		return err
	})
	return out, err
}

// GetUser delegates to the embedded Memory store.
func (f *FileStore) GetUser(ctx context.Context, tenant, id string) (User, error) {
	return f.memory.GetUser(ctx, tenant, id)
}

// ListUsers delegates to the embedded Memory store.
func (f *FileStore) ListUsers(ctx context.Context, tenant string, filter Filter) ([]User, error) {
	return f.memory.ListUsers(ctx, tenant, filter)
}

// ReplaceUser delegates and persists.
func (f *FileStore) ReplaceUser(_ context.Context, tenant, id string, u User) (User, error) {
	var out User
	err := f.write(tenant, false, func(d *directory) (err error) {
		out, err = d.replaceUser(id, u)
		return err
	})
	return out, err
}

// PatchUser delegates and persists.
func (f *FileStore) PatchUser(_ context.Context, tenant, id string, apply func(User) (User, error)) (User, error) {
	var out User
	err := f.write(tenant, false, func(d *directory) (err error) {
		out, err = d.patchUser(id, apply)
		return err
	})
	return out, err
}

// DeleteUser delegates and persists.
func (f *FileStore) DeleteUser(_ context.Context, tenant, id string) error {
	return f.write(tenant, false, func(d *directory) error {
		d.deleteUser(id)
		return nil
	})
}

// CreateGroup delegates and persists.
func (f *FileStore) CreateGroup(_ context.Context, tenant string, g Group) (Group, error) {
	var out Group
	err := f.write(tenant, true, func(d *directory) (err error) {
		out, err = d.createGroup(tenant, g, f.memory.newID)
		return err
	})
	return out, err
}

// GetGroup delegates to the embedded Memory store.
func (f *FileStore) GetGroup(ctx context.Context, tenant, id string) (Group, error) {
	return f.memory.GetGroup(ctx, tenant, id)
}

// ListGroups delegates to the embedded Memory store.
func (f *FileStore) ListGroups(ctx context.Context, tenant string, filter Filter) ([]Group, error) {
	return f.memory.ListGroups(ctx, tenant, filter)
}

// ReplaceGroup delegates and persists.
func (f *FileStore) ReplaceGroup(_ context.Context, tenant, id string, g Group) (Group, error) {
	var out Group
	err := f.write(tenant, false, func(d *directory) (err error) {
		out, err = d.replaceGroup(id, g)
		return err
	})
	return out, err
}

// PatchGroup delegates and persists.
func (f *FileStore) PatchGroup(_ context.Context, tenant, id string, apply func(Group) (Group, error)) (Group, error) {
	var out Group
	err := f.write(tenant, false, func(d *directory) (err error) {
		out, err = d.patchGroup(id, apply)
		return err
	})
	return out, err
}

// DeleteGroup delegates and persists.
func (f *FileStore) DeleteGroup(_ context.Context, tenant, id string) error {
	return f.write(tenant, false, func(d *directory) error {
		delete(d.groups, id)
		return nil
	})
}

// MembersOf delegates to the embedded Memory store.
func (f *FileStore) MembersOf(ctx context.Context, tenant, groupName string) ([]string, error) {
	return f.memory.MembersOf(ctx, tenant, groupName)
}
