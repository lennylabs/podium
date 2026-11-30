package core

import (
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/store"
)

// adminPrecedence applies the §4.6 read-time precedence to rows, the servable
// rows of the layers in seen: a row a user-defined layer contributes is
// dropped when an admin-defined layer in seen contributes a row of the same
// ID. seen is the caller's view, so a layer the caller does not see withholds
// no row; the bypass reads and the admin diagnostic override pass every
// layer. A row whose layer is not in seen takes part in neither side, which
// covers a registry whose store keeps no layer rows. Rows of one class are
// left to version resolution, as is every row when seen holds no
// user-defined layer.
//
// Spec: §4.6 (Collisions, Read-time precedence)
func adminPrecedence(rows []store.ManifestRecord, seen []layer.Layer) []store.ManifestRecord {
	user := map[string]bool{}
	admin := map[string]bool{}
	for _, l := range seen {
		if l.UserDefined {
			user[l.ID] = true
		} else {
			admin[l.ID] = true
		}
	}
	if len(user) == 0 || len(admin) == 0 {
		return rows
	}
	taken := map[string]bool{}
	for _, m := range rows {
		if admin[m.Layer] {
			taken[m.ArtifactID] = true
		}
	}
	out := make([]store.ManifestRecord, 0, len(rows))
	for _, m := range rows {
		if user[m.Layer] && taken[m.ArtifactID] {
			continue
		}
		out = append(out, m)
	}
	return out
}
