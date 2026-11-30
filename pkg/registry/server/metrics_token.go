package server

import (
	"crypto/subtle"
	"net/http"
	"strings"
)

// MetricsTokenGate admits a request to next only when it carries token as an
// Authorization bearer credential, compared in constant time. Any other
// request is refused with 403 auth.forbidden, whose message names
// PODIUM_METRICS_TOKEN and never the expected value. An empty token admits
// every request, so the caller installs the gate only when a token is set.
//
// Spec: §13.8 (Protecting /metrics)
func MetricsTokenGate(token string, next http.Handler) http.Handler {
	if token == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
			writeError(w, http.StatusForbidden, "auth.forbidden",
				"this registry serves /metrics only to a request that carries PODIUM_METRICS_TOKEN as an Authorization bearer token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// IsLoopbackBind reports whether a host:port bind address listens only on a
// loopback interface, by the rule the §13.10 bind refusals apply. A wildcard
// address binds every interface and is not loopback.
func IsLoopbackBind(bind string) bool {
	return isLoopbackBind(bind)
}
