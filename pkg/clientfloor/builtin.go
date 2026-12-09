package clientfloor

import "github.com/lennylabs/podium/pkg/audit"

// builtinMinimums is the built-in minimum version of each Podium client name
// for this release of the registry. An empty value is an absent minimum: the
// release refuses no release of that client on its own account.
//
// The values are part of the release. Each release prep reviews them against
// the changes since the previous tag that a client of an older release does
// not handle (a removed or changed endpoint, wire member, or delivery
// record, or a newly refused request), and the release's upgrade notes state
// them. An operator can raise a minimum through PODIUM_CLIENT_MIN_VERSIONS
// and cannot lower it, so a value set here too high cannot be worked around
// without a new release.
//
// 0.8.0: the release set the mcp minimum to 0.8.0 and kept cli and sdk
// absent. A 0.7.0 podium-mcp, run against a 0.8.0 registry that holds copies
// of one ID in several layers, keeps one revision mark per ID, so after the
// serving layer falls back to an older copy it refuses every later latest
// load with materialize.stale_resolution, and it caches a lower-precedence
// copy under the bare ID.
//
// 0.9.0: the registry serves every request the delivery record version its
// signing key selects, 3 or 4, and serves no version 2. A 0.7.0 podium CLI or
// SDK names no record version and reads none, so it would report a version 3
// or 4 record as materialize.content_hash_mismatch. 0.8.0 is the first
// release of each client that names version 3, so cli and sdk are 0.8.0 as
// well. The values do not follow the signing key: a 0.8.0 client refuses a
// version 4 record with materialize.record_version_unsupported, whose message
// is itself an upgrade notice.
//
// A minimum equal to the release being prepared is set by that release's
// prep, with the version bump, and not ahead of it: an untagged build reports
// the previous release's version in X-Podium-Client, so such a minimum would
// refuse the clients built from the same source. A pre-release prep sets it
// to the pre-release version, such as 0.8.0-rc.1, which semver orders below
// 0.8.0. TestBuiltinMinimums_TrackTheRelease enforces the rule.
//
// Spec: §7.2.3, §4.7.10 (Record version changes)
var builtinMinimums = map[string]string{
	audit.ClientNameCLI: "0.8.0",
	audit.ClientNameMCP: "0.8.0",
	audit.ClientNameSDK: "0.8.0",
}

// BuiltinMinimums returns a copy of this release's built-in minimums, keyed
// by client name, with an empty value for an absent minimum.
//
// Spec: §7.2.3
func BuiltinMinimums() map[string]string {
	out := make(map[string]string, len(builtinMinimums))
	for k, v := range builtinMinimums {
		out[k] = v
	}
	return out
}
