package store

import (
	"context"
	"errors"
	"time"
)

// SCIMUser is a §6.3.1 SCIM user of one tenant's directory. Version counts
// the writes of the row: a create stores 1, and each update that the store
// accepts adds one, so a writer that read the row can tell whether another
// writer changed it since.
type SCIMUser struct {
	TenantID   string
	ID         string
	ExternalID string
	UserName   string
	// UserNameKey is the key userName uniqueness compares, which the caller
	// computes from UserName (the SCIM receiver uses scim.NameFold) so that
	// the receiver's list filter and the store's unique index apply one
	// fold. The store keeps it and refuses a user without one.
	UserNameKey string
	Email       string
	Active      bool
	Version     int64
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// SCIMGroup is a §6.3.1 SCIM group of one tenant's directory, with its
// members' ids in the order they were stored.
type SCIMGroup struct {
	TenantID    string
	ID          string
	DisplayName string
	MemberIDs   []string
	Version     int64
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// SCIMDirectoryStore holds the §6.3.1 SCIM directory of every tenant. Every
// method is scoped to one tenant, and no method reads or writes another
// tenant's rows. The store enforces per-tenant uniqueness of an id, of a
// userName key (SCIMUser.UserNameKey), and of a displayName, so writers on different
// replicas cannot both admit one name.
//
// Spec: §4.7.1, §6.3.1, §9.1
type SCIMDirectoryStore interface {
	// CreateSCIMUser stores u at version 1 and returns the stored row. An id
	// or a folded userName the tenant already holds is ErrSCIMConflict.
	CreateSCIMUser(ctx context.Context, u SCIMUser) (SCIMUser, error)
	// GetSCIMUser returns the user or ErrNotFound.
	GetSCIMUser(ctx context.Context, tenantID, id string) (SCIMUser, error)
	// ListSCIMUsers returns the tenant's users ordered by id.
	ListSCIMUsers(ctx context.Context, tenantID string) ([]SCIMUser, error)
	// UpdateSCIMUser writes u over the stored user only while the stored
	// version equals u.Version, and returns the row at its new version. A
	// missing user is ErrNotFound, a changed version ErrSCIMStale, and a
	// userName another user holds ErrSCIMConflict.
	UpdateSCIMUser(ctx context.Context, u SCIMUser) (SCIMUser, error)
	// DeleteSCIMUser removes the user and its memberships, and advances the
	// version of every group that held it, so a writer holding an earlier
	// read of such a group retries. A missing user is no error.
	DeleteSCIMUser(ctx context.Context, tenantID, id string) error

	// CreateSCIMGroup stores g at version 1. An id or a displayName the
	// tenant already holds is ErrSCIMConflict.
	CreateSCIMGroup(ctx context.Context, g SCIMGroup) (SCIMGroup, error)
	// GetSCIMGroup returns the group or ErrNotFound.
	GetSCIMGroup(ctx context.Context, tenantID, id string) (SCIMGroup, error)
	// ListSCIMGroups returns the tenant's groups ordered by id.
	ListSCIMGroups(ctx context.Context, tenantID string) ([]SCIMGroup, error)
	// UpdateSCIMGroup writes g, its members included, over the stored group
	// in one transaction, under the version rule of UpdateSCIMUser.
	UpdateSCIMGroup(ctx context.Context, g SCIMGroup) (SCIMGroup, error)
	// DeleteSCIMGroup removes the group and its memberships. A missing
	// group is no error.
	DeleteSCIMGroup(ctx context.Context, tenantID, id string) error

	// SCIMGroupMembers returns the userName of every active member of the
	// group whose displayName is displayName, in member order, for the §4.6
	// groups: expansion. A missing group returns nil.
	SCIMGroupMembers(ctx context.Context, tenantID, displayName string) ([]string, error)
}

// SCIMRowLocker is the in-process capability of a store that can read a SCIM
// row with a row lock inside the write transaction and apply a change there,
// so writers on different replicas wait for each other instead of retrying.
// It takes a function and is therefore not part of the wire-serializable
// SPI (§9.3); the SCIM receiver uses it when the store offers it and falls
// back to the versioned read and update of SCIMDirectoryStore otherwise. The
// write keeps the version rule: apply's result is written only at the
// version the locked read returned.
//
// Spec: §6.3.1
type SCIMRowLocker interface {
	UpdateSCIMUserLocked(ctx context.Context, tenantID, id string, apply func(SCIMUser) (SCIMUser, error)) (SCIMUser, error)
	UpdateSCIMGroupLocked(ctx context.Context, tenantID, id string, apply func(SCIMGroup) (SCIMGroup, error)) (SCIMGroup, error)
}

// Errors of SCIMDirectoryStore. They describe a write the store refused and
// reach a client only through the SCIM receiver, which maps them.
var (
	// ErrSCIMConflict reports an id, userName, or displayName that the
	// tenant's directory already holds.
	ErrSCIMConflict = errors.New("store: scim: conflict")
	// ErrSCIMStale reports an update whose version no longer matches the
	// stored row, because another writer changed it first.
	ErrSCIMStale = errors.New("store: scim: stale version")
	// ErrSCIMKeyRequired refuses a user write without a UserNameKey.
	ErrSCIMKeyRequired = errors.New("store: scim: userName key is required")
)
