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
// 0.8.0: a review of the 0.8.0 changes against the 0.7.0 clients found
// nothing that makes a 0.7.0 client fail or mis-verify, so every minimum is
// absent. The review covers the same-ID copies of several layers: a request
// that does not ask for a version 3 delivery record still receives version
// 2, no wire member that a 0.7.0 client reads was removed, the new entity tag
// changes only caching (a conditional GET that a 0.7.0 podium-mcp sends after
// a failed HEAD, or for a cached record it cannot read, gets the full response
// where 0.7.0 answered 304, and its HEAD revalidation, which compares
// X-Podium-Content-Hash, is unaffected), and a 0.7.0 client never sends an @ in
// id or an @layer: reference, the request forms that 0.8.0 answers
// differently.
//
// Spec: §7.2.3
var builtinMinimums = map[string]string{
	audit.ClientNameCLI: "",
	audit.ClientNameMCP: "",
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
