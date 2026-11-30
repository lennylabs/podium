package scim

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/lennylabs/podium/pkg/store"
)

// FoldCollisionError reports users of one tenant whose userName values the
// running binary's NameFold gives one key, so the store's uniqueness index
// cannot hold the recomputed keys.
type FoldCollisionError struct {
	Tenant string
	// Users holds every user in a collision, grouped by key and ordered by
	// key and then id.
	Users []store.SCIMUser
}

func (e *FoldCollisionError) Error() string {
	parts := make([]string, 0, len(e.Users))
	for _, u := range e.Users {
		parts = append(parts, fmt.Sprintf("%s (%q)", u.ID, u.UserName))
	}
	return fmt.Sprintf("tenant %s: users %s share a folded userName key", e.Tenant, strings.Join(parts, ", "))
}

// RefoldUserNames recomputes the stored userName key of every user of tenant
// with NameFold, in one store transaction, and returns how many keys
// changed. Keys that would give two users one key change nothing and return
// a *FoldCollisionError naming every user in a collision. A Go release that
// updates the Unicode tables can change NameFold, and a stale key would let
// two users that now fold alike both be stored.
//
// Spec: §6.3.1
func RefoldUserNames(ctx context.Context, db store.SCIMDirectoryStore, tenant string) (int, error) {
	users, err := db.ListSCIMUsers(ctx, tenant)
	if err != nil {
		return 0, storeErr(err)
	}
	byKey := map[string][]store.SCIMUser{}
	keys := map[string]string{}
	for _, u := range users {
		key := NameFold(u.UserName)
		byKey[key] = append(byKey[key], u)
		if key != u.UserNameKey {
			keys[u.ID] = key
		}
	}
	if coll := collisions(byKey); len(coll) > 0 {
		return 0, &FoldCollisionError{Tenant: tenant, Users: coll}
	}
	if len(keys) == 0 {
		return 0, nil
	}
	if err := db.RekeySCIMUsers(ctx, tenant, keys); err != nil {
		return 0, storeErr(err)
	}
	return len(keys), nil
}

// collisions returns the users that share a key with another user, ordered
// by key and then id.
func collisions(byKey map[string][]store.SCIMUser) []store.SCIMUser {
	var keys []string
	for k, us := range byKey {
		if len(us) > 1 {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var out []store.SCIMUser
	for _, k := range keys {
		us := byKey[k]
		sort.Slice(us, func(i, j int) bool { return us[i].ID < us[j].ID })
		out = append(out, us...)
	}
	return out
}
