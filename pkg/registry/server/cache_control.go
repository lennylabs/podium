package server

import (
	"net/http"
	"strings"
)

// privateRevalidateCacheControl is the default cache policy of a control-plane
// response. private keeps a shared cache (a CDN or a proxy in front of the
// registry) from storing it, because the response is visibility-filtered for
// the caller who received it. no-cache lets the caller's own cache keep it only
// to revalidate, so the registry evaluates the caller's visibility again before
// it answers 304.
//
// Spec: §7.2 (Response caching)
const privateRevalidateCacheControl = "private, no-cache"

// privateImmutableCacheControl is the cache policy of a content-addressed read
// that is still visibility-checked: the bytes under the key never change, so
// the caller's own cache keeps them for a year, and private keeps a shared
// cache from serving them to a caller the registry would refuse.
//
// Spec: §7.2 (Response caching), §13.12 (Filesystem backend)
const privateImmutableCacheControl = "private, max-age=31536000, immutable"

// privateCachePrefixes names the routes whose responses depend on the caller's
// identity. /healthz, /readyz, /metrics, and the static web UI assets are
// outside it.
var privateCachePrefixes = []string{"/v1/", "/objects/", "/scim/"}

// PrivateCaching marks every identity-dependent response private before the
// wrapped handler runs. A handler that fixes a stricter or longer-lived private
// policy (the bundle read, the /objects route, the event stream) overrides it.
//
// The header is written before the handler runs, so a refusal the handler or
// an inner middleware writes carries it too: a 404 cached for one caller and
// served to another would hide content from a caller entitled to it, and a 200
// cached for one caller would disclose it to a caller who is not.
//
// Spec: §7.2 (Response caching)
func PrivateCaching(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isPrivateCachePath(r.URL.Path) {
			w.Header().Set("Cache-Control", privateRevalidateCacheControl)
		}
		next.ServeHTTP(w, r)
	})
}

func isPrivateCachePath(path string) bool {
	for _, p := range privateCachePrefixes {
		if strings.HasPrefix(path, p) {
			return true
		}
	}
	return false
}
