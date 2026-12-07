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
// 0.8.0: the release sets the mcp minimum to 0.8.0 and keeps cli and sdk
// absent. A 0.7.0 podium-mcp, run against a 0.8.0 registry that holds copies
// of one ID in several layers, does two things wrong. It keeps one revision
// mark per ID, so after the serving layer falls back to an older copy in a
// lower layer it refuses every later latest load of the ID with
// materialize.stale_resolution until the user runs podium cache
// reset-revisions. It also passes a layer argument that its tool schema does
// not advertise through to the registry, caches the lower-precedence copy it
// is served under the bare ID, and keeps serving that copy in offline-first.
// The 0.7.0 CLI and SDKs are unaffected: a request that does not ask for a
// version 3 delivery record still receives version 2, no wire member they
// read was removed, the new entity tag changes only caching, and neither
// sends an @ in id or an @layer: reference.
//
// The mcp value was set by the 0.8.0 release prep, with the version bump,
// and not ahead of it: an untagged build reports the previous release's
// version in X-Podium-Client, so a minimum equal to the release being
// prepared would have refused the podium-mcp built from the same source. A
// pre-release prep sets the value to the pre-release version, such as
// 0.8.0-rc.1, which semver orders below 0.8.0, and a release prep sets it to
// the release.
// TestBuiltinMinimums_TrackTheRelease enforces both.
//
// Spec: §7.2.3
var builtinMinimums = map[string]string{
	audit.ClientNameCLI: "",
	audit.ClientNameMCP: "0.8.0",
	audit.ClientNameSDK: "",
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
