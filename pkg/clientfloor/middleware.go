package clientfloor

import (
	"encoding/json"
	"log"
	"net/http"
	"strings"

	"github.com/lennylabs/podium/pkg/audit"
)

// envelope is the §6.10 error envelope of a refusal. It is written here
// rather than through the registry server's envelope writer because the
// middleware wraps the whole listener, ahead of the server package's
// handlers, and the refusal carries a fixed set of members.
type envelope struct {
	Code            string  `json:"code"`
	Message         string  `json:"message"`
	Details         Refusal `json:"details"`
	Retryable       bool    `json:"retryable"`
	SuggestedAction string  `json:"suggested_action"`
}

// Middleware wraps next with the floor. A policy that is not active returns
// next unchanged. The registry installs it outside authentication, the
// browser-origin gate, and tenant routing, so a refused request reaches no
// handler, records no audit event, counts against no quota or usage count,
// and an old client with an expired credential still reads the notice.
//
// Spec: §7.2.3
func (p *Policy) Middleware(next http.Handler) http.Handler {
	if !p.Active() {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if exemptPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		ref, refused := p.Check(r.Header.Get(audit.ClientHeader))
		if !refused {
			next.ServeHTTP(w, r)
			return
		}
		// The members are §7.2.2-normalized, so the log line carries no
		// control byte. The message is operator text and is not logged.
		log.Printf("client floor: refused %s version %s, below the minimum %s", ref.Client, ref.Version, ref.Minimum)
		writeRefusal(w, ref)
	})
}

// writeRefusal writes the 400 envelope. 426 is not used because RFC 9110
// requires it to carry an Upgrade header naming a protocol, and a client
// release is not a protocol; 401 and 403 would report an authentication or
// authorization decision the floor does not make.
//
// Spec: §6.10, §7.2.3
func writeRefusal(w http.ResponseWriter, ref Refusal) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(envelope{
		Code:            Code,
		Message:         ref.Message,
		Details:         ref,
		SuggestedAction: "Update the client to version " + ref.Minimum + " or later.",
	})
}

// exemptPath reports whether path is one §7.2.3 keeps outside the floor:
// the health and readiness checks, the metrics endpoint, the web UI with
// its assets and the root redirect to it, and the web UI routes under
// /v1/ui/.
//
// Spec: §7.2.3
func exemptPath(path string) bool {
	switch path {
	case "/", "/healthz", "/readyz", "/metrics", "/app":
		return true
	}
	return strings.HasPrefix(path, "/app/") || strings.HasPrefix(path, "/v1/ui/")
}
