package store

import (
	"context"
	"slices"
	"sort"
	"sync"
	"time"
)

// memSCIM holds the in-memory store's SCIM directories. Each tenant's
// directory has its own lock, so one tenant's write never waits for another
// tenant's, which matches the per-tenant rows of the SQL backends.
type memSCIM struct {
	// mu guards dirs, the tenant map alone; it is never held across an
	// operation on a directory.
	mu   sync.RWMutex
	dirs map[string]*memSCIMDir
}

// memSCIMDir is one tenant's SCIM directory.
type memSCIMDir struct {
	// mu guards users and groups.
	mu     sync.RWMutex
	users  map[string]SCIMUser
	groups map[string]SCIMGroup
}

// dir returns tenantID's directory, creating it when create is set, or nil.
func (s *memSCIM) dir(tenantID string, create bool) *memSCIMDir {
	s.mu.RLock()
	d := s.dirs[tenantID]
	s.mu.RUnlock()
	if d != nil || !create {
		return d
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if d = s.dirs[tenantID]; d == nil {
		d = &memSCIMDir{users: map[string]SCIMUser{}, groups: map[string]SCIMGroup{}}
		s.dirs[tenantID] = d
	}
	return d
}

func (d *memSCIMDir) nameTaken(fold, exceptID string) bool {
	for id, u := range d.users {
		if id != exceptID && u.UserNameKey == fold {
			return true
		}
	}
	return false
}

func (d *memSCIMDir) displayTaken(name, exceptID string) bool {
	for id, g := range d.groups {
		if id != exceptID && g.DisplayName == name {
			return true
		}
	}
	return false
}

func cloneGroup(g SCIMGroup) SCIMGroup {
	g.MemberIDs = slices.Clone(g.MemberIDs)
	return g
}

// CreateSCIMUser implements SCIMDirectoryStore.
func (m *Memory) CreateSCIMUser(_ context.Context, u SCIMUser) (SCIMUser, error) {
	d := m.scim.dir(u.TenantID, true)
	d.mu.Lock()
	defer d.mu.Unlock()
	if u.UserNameKey == "" {
		return SCIMUser{}, ErrSCIMKeyRequired
	}
	if _, ok := d.users[u.ID]; ok || d.nameTaken(u.UserNameKey, "") {
		return SCIMUser{}, ErrSCIMConflict
	}
	if u.CreatedAt.IsZero() {
		u.CreatedAt = time.Now().UTC()
	}
	if u.UpdatedAt.IsZero() {
		u.UpdatedAt = u.CreatedAt
	}
	u.CreatedAt, u.UpdatedAt = normalizeMark(u.CreatedAt), normalizeMark(u.UpdatedAt)
	u.Version = 1
	d.users[u.ID] = u
	return u, nil
}

// GetSCIMUser implements SCIMDirectoryStore.
func (m *Memory) GetSCIMUser(_ context.Context, tenantID, id string) (SCIMUser, error) {
	d := m.scim.dir(tenantID, false)
	if d == nil {
		return SCIMUser{}, ErrNotFound
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	u, ok := d.users[id]
	if !ok {
		return SCIMUser{}, ErrNotFound
	}
	return u, nil
}

// ListSCIMUsers implements SCIMDirectoryStore.
func (m *Memory) ListSCIMUsers(_ context.Context, tenantID string) ([]SCIMUser, error) {
	d := m.scim.dir(tenantID, false)
	if d == nil {
		return nil, nil
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	out := make([]SCIMUser, 0, len(d.users))
	for _, u := range d.users {
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// UpdateSCIMUser implements SCIMDirectoryStore.
func (m *Memory) UpdateSCIMUser(_ context.Context, u SCIMUser) (SCIMUser, error) {
	d := m.scim.dir(u.TenantID, false)
	if d == nil {
		return SCIMUser{}, ErrNotFound
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	cur, ok := d.users[u.ID]
	if !ok {
		return SCIMUser{}, ErrNotFound
	}
	if cur.Version != u.Version {
		return SCIMUser{}, ErrSCIMStale
	}
	if u.UserNameKey == "" {
		return SCIMUser{}, ErrSCIMKeyRequired
	}
	if d.nameTaken(u.UserNameKey, u.ID) {
		return SCIMUser{}, ErrSCIMConflict
	}
	u.CreatedAt = cur.CreatedAt
	u.UpdatedAt = normalizeMark(time.Now())
	u.Version = cur.Version + 1
	d.users[u.ID] = u
	return u, nil
}

// DeleteSCIMUser implements SCIMDirectoryStore.
func (m *Memory) DeleteSCIMUser(_ context.Context, tenantID, id string) error {
	d := m.scim.dir(tenantID, false)
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.users, id)
	for gid, g := range d.groups {
		if !slices.Contains(g.MemberIDs, id) {
			continue
		}
		g.MemberIDs = slices.DeleteFunc(slices.Clone(g.MemberIDs), func(mid string) bool { return mid == id })
		g.Version++
		d.groups[gid] = g
	}
	return nil
}

// CreateSCIMGroup implements SCIMDirectoryStore.
func (m *Memory) CreateSCIMGroup(_ context.Context, g SCIMGroup) (SCIMGroup, error) {
	d := m.scim.dir(g.TenantID, true)
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.groups[g.ID]; ok || d.displayTaken(g.DisplayName, "") {
		return SCIMGroup{}, ErrSCIMConflict
	}
	if g.CreatedAt.IsZero() {
		g.CreatedAt = time.Now().UTC()
	}
	if g.UpdatedAt.IsZero() {
		g.UpdatedAt = g.CreatedAt
	}
	g.CreatedAt, g.UpdatedAt = normalizeMark(g.CreatedAt), normalizeMark(g.UpdatedAt)
	g.MemberIDs = dedupeIDs(g.MemberIDs)
	g.Version = 1
	d.groups[g.ID] = g
	return cloneGroup(g), nil
}

// GetSCIMGroup implements SCIMDirectoryStore.
func (m *Memory) GetSCIMGroup(_ context.Context, tenantID, id string) (SCIMGroup, error) {
	d := m.scim.dir(tenantID, false)
	if d == nil {
		return SCIMGroup{}, ErrNotFound
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	g, ok := d.groups[id]
	if !ok {
		return SCIMGroup{}, ErrNotFound
	}
	return cloneGroup(g), nil
}

// ListSCIMGroups implements SCIMDirectoryStore.
func (m *Memory) ListSCIMGroups(_ context.Context, tenantID string) ([]SCIMGroup, error) {
	d := m.scim.dir(tenantID, false)
	if d == nil {
		return nil, nil
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	out := make([]SCIMGroup, 0, len(d.groups))
	for _, g := range d.groups {
		out = append(out, cloneGroup(g))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// UpdateSCIMGroup implements SCIMDirectoryStore.
func (m *Memory) UpdateSCIMGroup(_ context.Context, g SCIMGroup) (SCIMGroup, error) {
	d := m.scim.dir(g.TenantID, false)
	if d == nil {
		return SCIMGroup{}, ErrNotFound
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	cur, ok := d.groups[g.ID]
	if !ok {
		return SCIMGroup{}, ErrNotFound
	}
	if cur.Version != g.Version {
		return SCIMGroup{}, ErrSCIMStale
	}
	if d.displayTaken(g.DisplayName, g.ID) {
		return SCIMGroup{}, ErrSCIMConflict
	}
	g.CreatedAt = cur.CreatedAt
	g.UpdatedAt = normalizeMark(time.Now())
	g.MemberIDs = dedupeIDs(g.MemberIDs)
	g.Version = cur.Version + 1
	d.groups[g.ID] = g
	return cloneGroup(g), nil
}

// DeleteSCIMGroup implements SCIMDirectoryStore.
func (m *Memory) DeleteSCIMGroup(_ context.Context, tenantID, id string) error {
	if d := m.scim.dir(tenantID, false); d != nil {
		d.mu.Lock()
		defer d.mu.Unlock()
		delete(d.groups, id)
	}
	return nil
}

// SCIMGroupMembers implements SCIMDirectoryStore.
func (m *Memory) SCIMGroupMembers(_ context.Context, tenantID, displayName string) ([]string, error) {
	d := m.scim.dir(tenantID, false)
	if d == nil {
		return nil, nil
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	for _, g := range d.groups {
		if g.DisplayName != displayName {
			continue
		}
		out := []string{}
		for _, id := range g.MemberIDs {
			if u, ok := d.users[id]; ok && u.Active {
				out = append(out, u.UserName)
			}
		}
		return out, nil
	}
	return nil, nil
}
