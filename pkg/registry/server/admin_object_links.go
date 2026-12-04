package server

import (
	"net/url"

	"github.com/lennylabs/podium/pkg/objectstore"
)

// adminOverrideParam is the query parameter that requests the §4.7.2 admin
// diagnostic override, on a read and on an object link that a read under the
// override handed out.
const adminOverrideParam = "as_admin"

// markAdminObjectLinks adds the admin override to every object link of a
// load_artifact response that a read under the §4.7.2 override served. The
// /objects/ route checks a fetch against the caller's own view unless the link
// carries the override, so without it an admin could not fetch a large
// resource or manifest body of a layer outside that view, although the read
// served the copy.
//
// Spec: §13.12 (Filesystem backend), §4.7.2
func markAdminObjectLinks(resp *LoadArtifactResponse) {
	for path, link := range resp.LargeResources {
		link.URL = withAdminOverride(link.URL)
		resp.LargeResources[path] = link
	}
	if resp.ManifestBodyURL != nil {
		resp.ManifestBodyURL.URL = withAdminOverride(resp.ManifestBodyURL.URL)
	}
}

// withAdminOverride returns raw with as_admin=1 in its query. A SigV4
// presigned URL is returned unchanged: S3 authorizes it by its signature, any
// holder can follow it, and a query parameter added after signing would only
// be ignored or break the signature. A URL that does not parse is returned
// unchanged, and its fetch is then checked against the caller's own view.
func withAdminOverride(raw string) string {
	if objectstore.PresignedSigV4(raw) {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	q.Set(adminOverrideParam, "1")
	u.RawQuery = q.Encode()
	return u.String()
}
