package scim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// LegacyFile is the directory document that a release before 0.8.0 wrote to
// PODIUM_SCIM_STORE_PATH: every user and group of the registry, with no
// tenant.
//
// Spec: §6.3.1, §13.12
type LegacyFile struct {
	Users []struct {
		ID         string
		ExternalID string
		UserName   string
		Email      string
		Active     bool
		CreatedAt  time.Time
		UpdatedAt  time.Time
	} `json:"users"`
	Groups []struct {
		ID          string
		DisplayName string
		MemberIDs   []string
		CreatedAt   time.Time
		UpdatedAt   time.Time
	} `json:"groups"`
}

// ReadLegacyFile reads and parses a legacy directory file. An empty file is
// an empty directory.
func ReadLegacyFile(path string) (LegacyFile, error) {
	var f LegacyFile
	data, err := os.ReadFile(path)
	if err != nil {
		return f, fmt.Errorf("scim: read %s: %w", path, err)
	}
	if len(data) == 0 {
		return f, nil
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return f, fmt.Errorf("scim: parse %s: %w", path, err)
	}
	return f, nil
}

// ImportResult counts what an import stored and what it skipped.
type ImportResult struct {
	Users, Groups               int
	SkippedUsers, SkippedGroups int
}

// ImportLegacy stores f's users and groups in tenant's directory, keeping
// each record's id, names, external id, email, active state, members, and
// times. A record whose id, userName, or displayName the tenant already
// holds is skipped and counted, so an import into a directory an identity
// provider has started repopulating keeps the provider's records. A record
// without the attribute RFC 7643 requires is skipped as well.
//
// Spec: §6.3.1
func ImportLegacy(ctx context.Context, db store.SCIMDirectoryStore, tenant string, f LegacyFile) (ImportResult, error) {
	var res ImportResult
	if tenant == "" {
		return res, errTenantRequired
	}
	for _, u := range f.Users {
		if u.ID == "" || u.UserName == "" {
			res.SkippedUsers++
			continue
		}
		_, err := db.CreateSCIMUser(ctx, store.SCIMUser{TenantID: tenant, ID: u.ID, ExternalID: u.ExternalID,
			UserName: u.UserName, UserNameKey: NameFold(u.UserName), Email: u.Email, Active: u.Active, CreatedAt: u.CreatedAt, UpdatedAt: u.UpdatedAt})
		switch {
		case errors.Is(err, store.ErrSCIMConflict):
			res.SkippedUsers++
		case err != nil:
			return res, fmt.Errorf("scim: import user %s: %w", u.ID, err)
		default:
			res.Users++
		}
	}
	for _, g := range f.Groups {
		if g.ID == "" || g.DisplayName == "" {
			res.SkippedGroups++
			continue
		}
		_, err := db.CreateSCIMGroup(ctx, store.SCIMGroup{TenantID: tenant, ID: g.ID, DisplayName: g.DisplayName,
			MemberIDs: g.MemberIDs, CreatedAt: g.CreatedAt, UpdatedAt: g.UpdatedAt})
		switch {
		case errors.Is(err, store.ErrSCIMConflict):
			res.SkippedGroups++
		case err != nil:
			return res, fmt.Errorf("scim: import group %s: %w", g.ID, err)
		default:
			res.Groups++
		}
	}
	return res, nil
}
