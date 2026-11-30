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

// writeContentTag sets the entity tag of a content-addressed, visibility-checked
// read (an object or an attestation bundle) and reports whether the request's
// If-None-Match matches it, in which case the caller answers 304. The caller
// runs its visibility check first, so a 304 is never an answer to a caller the
// route refuses. The read keeps the default private, no-cache policy rather
// than a long lifetime: the bytes never change, but a caller's access does, and
// a browser that kept them for a year would serve them after sign-out or after
// the caller lost access without the registry being asked.
//
// Spec: §7.2 (Response caching), §7.3.5, §13.12 (Filesystem backend)
func writeContentTag(w http.ResponseWriter, r *http.Request, etag string) bool {
	w.Header().Set("ETag", etag)
	return ifNoneMatchHit(r.Header.Get("If-None-Match"), etag)
}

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
