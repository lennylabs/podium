package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/lennylabs/podium/internal/duration"
	"github.com/lennylabs/podium/pkg/store"
)

// maskedSecret is the sentinel the list, the single read, and the update
// substitute for the receiver's HMAC secret. §7.2.1 returns a credential once,
// from the operation that mints it, so every later response carries the
// sentinel in the secret member's place.
const maskedSecret = "***"

// receiverOut is the §7.3.2 receiver object. The receiver is projected from
// the stored row, so the wire names stay independent of the store's. The
// projection also governs the two value forms §7.2.1 fixes: debounce is emitted as the duration string the
// request body accepts, and every timestamp is emitted in UTC.
//
// Spec: §7.2.1 / §7.3.2
type receiverOut struct {
	ID           string    `json:"id"`
	URL          string    `json:"url"`
	Secret       string    `json:"secret"`
	EventFilter  []string  `json:"event_filter"`
	Disabled     bool      `json:"disabled"`
	FailureCount int       `json:"failure_count"`
	LastDelivery time.Time `json:"last_delivery"`
	LastFailure  time.Time `json:"last_failure"`
	CreatedAt    time.Time `json:"created_at"`
	Debounce     string    `json:"debounce,omitempty"`
}

// receiverToWire projects a stored receiver onto the §7.3.2 object. It names
// every member the object carries, so store.WebhookReceiver.TenantID is withheld
// by not appearing here: §7.2.1 bars a record from restating a tenant that is
// not its own subject, and the receiver's subject is the receiver.
//
// The three timestamps are converted to UTC here, so the object reports UTC
// whatever clock zone stamped them.
//
// Spec: §7.2.1 / §7.3.2
func receiverToWire(r store.WebhookReceiver) receiverOut {
	out := receiverOut{
		ID:           r.ID,
		URL:          r.URL,
		Secret:       r.Secret,
		EventFilter:  r.EventFilter,
		Disabled:     r.Disabled,
		FailureCount: r.FailureCount,
		LastDelivery: r.LastDelivery.UTC(),
		LastFailure:  r.LastFailure.UTC(),
		CreatedAt:    r.CreatedAt.UTC(),
	}
	// A receiver that sets no debounce omits the member; one that sets a
	// window reports it in the string form PUT /v1/webhooks/{id} accepts, so
	// a client feeds a read straight back into an update.
	if r.Debounce > 0 {
		out.Debounce = r.Debounce.String()
	}
	return out
}

// handleWebhooksList serves §7.3.2 receiver CRUD at the collection
// level: GET /v1/webhooks lists, POST /v1/webhooks creates.
func (s *Server) handleWebhooksList(w http.ResponseWriter, r *http.Request) {
	// spec: §7.3.2 — receiver CRUD is an org-level configuration gated on
	// the per-tenant admin role. A non-admin caller is refused with
	// auth.forbidden before any read or write, closing the gap where any
	// authenticated caller (or an unauthenticated standalone bind) could
	// register a receiver and point the registry at an internal endpoint.
	// Mirrors handleAdminGrants in admin.go.
	if err := s.requireAdmin(r); err != nil {
		writeError(w, http.StatusForbidden, "auth.forbidden", err.Error())
		return
	}
	// Spec: §7.3.2 — a receiver belongs to the tenant the request resolves
	// to (§6.3.1), the same tenant requireAdmin authorized the caller in, so
	// an admin of one tenant never reads or writes another tenant's receivers.
	tenant := s.core.TenantFor(r.Context())
	switch r.Method {
	case http.MethodGet:
		rs, err := s.webhooks.Store.ListWebhookReceivers(r.Context(), tenant)
		if err != nil {
			writeUnavailable(w, r, err)
			return
		}
		// Strip secrets from the response so listing does not leak
		// the HMAC key to anyone with read access.
		out := make([]receiverOut, len(rs))
		for i, r := range rs {
			r.Secret = maskedSecret
			out[i] = receiverToWire(r)
		}
		writeJSON(w, http.StatusOK, map[string]any{"receivers": out})
	case http.MethodPost:
		// spec: §13.2.1 — creating a webhook receiver is a write endpoint,
		// rejected in read-only mode with registry.read_only (consistent
		// with the layer-admin handlers). GET above stays available so
		// operators can still inspect receivers.
		if rejectIfReadOnly(w, s.mode) {
			return
		}
		var body struct {
			URL         string   `json:"url"`
			Secret      string   `json:"secret"`
			EventFilter []string `json:"event_filter"`
			Disabled    bool     `json:"disabled"`
			Debounce    string   `json:"debounce"`
		}
		if !decodeBody(w, r, s.maxBody, &body) {
			return
		}
		if body.URL == "" {
			writeError(w, http.StatusBadRequest, "registry.invalid_argument", "url is required")
			return
		}
		debounce, ok := parseDebounce(w, body.Debounce)
		if !ok {
			return
		}
		if !s.validateReceiverURL(r.Context(), w, body.URL) {
			return
		}
		if body.Secret == "" {
			body.Secret = generateWebhookSecret()
		}
		rec := store.WebhookReceiver{
			ID:          newWebhookID(),
			TenantID:    tenant,
			URL:         body.URL,
			Secret:      body.Secret,
			EventFilter: body.EventFilter,
			Disabled:    body.Disabled,
			Debounce:    debounce,
			CreatedAt:   time.Now().UTC(),
		}
		if err := s.webhooks.Store.CreateWebhookReceiver(r.Context(), rec); err != nil {
			writeUnavailable(w, r, err)
			return
		}
		// Return the secret on creation so the operator can record it;
		// subsequent List calls mask it.
		writeJSON(w, http.StatusCreated, receiverToWire(rec))
	default:
		writeError(w, http.StatusMethodNotAllowed, "registry.invalid_argument",
			"method not allowed: "+r.Method)
	}
}

// handleWebhookOne serves the per-receiver routes at /v1/webhooks/{id}:
// GET reads, PUT updates (re-enable / change filter), DELETE removes.
func (s *Server) handleWebhookOne(w http.ResponseWriter, r *http.Request) {
	// spec: §7.3.2 — the per-receiver routes are admin-gated for the same
	// reason as the collection route (handleWebhooksList): a non-admin
	// caller is refused with auth.forbidden before the route is dispatched.
	if err := s.requireAdmin(r); err != nil {
		writeError(w, http.StatusForbidden, "auth.forbidden", err.Error())
		return
	}
	// Spec: §7.3.2 — a receiver belongs to the tenant the request resolves
	// to (§6.3.1), the same tenant requireAdmin authorized the caller in, so
	// an admin of one tenant never reads or writes another tenant's receivers.
	tenant := s.core.TenantFor(r.Context())
	const prefix = "/v1/webhooks/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		writeError(w, http.StatusNotFound, "registry.not_found", "no such webhook")
		return
	}
	id := r.URL.Path[len(prefix):]
	if id == "" {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", "id is required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		rec, err := s.webhooks.Store.GetWebhookReceiver(r.Context(), tenant, id)
		if !s.receiverFound(w, r, err) {
			return
		}
		rec.Secret = maskedSecret
		writeJSON(w, http.StatusOK, receiverToWire(rec))
	case http.MethodPut:
		// spec: §13.2.1 — editing a webhook receiver is a write endpoint,
		// rejected in read-only mode with registry.read_only.
		if rejectIfReadOnly(w, s.mode) {
			return
		}
		if _, err := s.webhooks.Store.GetWebhookReceiver(r.Context(), tenant, id); !s.receiverFound(w, r, err) {
			return
		}
		var body struct {
			URL         *string   `json:"url,omitempty"`
			Secret      *string   `json:"secret,omitempty"`
			EventFilter *[]string `json:"event_filter,omitempty"`
			Disabled    *bool     `json:"disabled,omitempty"`
			Debounce    *string   `json:"debounce,omitempty"`
		}
		if !decodeBody(w, r, s.maxBody, &body) {
			return
		}
		// Spec: §7.3.2 (Receiver storage) — the update writes only the
		// members the body names, so a delivery outcome another replica
		// records at the same time keeps its members.
		patch := store.WebhookReceiverPatch{URL: body.URL, Secret: body.Secret, EventFilter: body.EventFilter, Disabled: body.Disabled}
		if body.URL != nil {
			// Re-validate the receiver URL against the SSRF policy when the
			// edit changes it, so a PUT cannot move a receiver to a target
			// the policy refuses (§7.3.2).
			if !s.validateReceiverURL(r.Context(), w, *body.URL) {
				return
			}
		}
		if body.Debounce != nil {
			debounce, ok := parseDebounce(w, *body.Debounce)
			if !ok {
				return
			}
			patch.Debounce = &debounce
		}
		current, err := s.webhooks.Store.UpdateWebhookReceiver(r.Context(), tenant, id, patch)
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "registry.not_found", "no such webhook")
			return
		}
		if err != nil {
			writeUnavailable(w, r, err)
			return
		}
		current.Secret = maskedSecret
		writeJSON(w, http.StatusOK, receiverToWire(current))
	case http.MethodDelete:
		// spec: §13.2.1 — removing a webhook receiver is a write endpoint,
		// rejected in read-only mode with registry.read_only.
		if rejectIfReadOnly(w, s.mode) {
			return
		}
		if err := s.webhooks.Store.DeleteWebhookReceiver(r.Context(), tenant, id); err != nil {
			writeUnavailable(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		writeError(w, http.StatusMethodNotAllowed, "registry.invalid_argument",
			"method not allowed: "+r.Method)
	}
}

// receiverFound reports whether a receiver read succeeded. It answers a
// missing receiver with 404 registry.not_found and any other store failure
// with registry.unavailable, so a store outage never tells a client that
// its receiver does not exist.
//
// Spec: §7.3.2, §6.10
func (s *Server) receiverFound(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "registry.not_found", "no such webhook")
	default:
		writeUnavailable(w, r, err)
	}
	return false
}

// newWebhookID returns a short opaque identifier; the format is not
// load-bearing — receivers reference themselves by URL in practice
// and the ID is just for CRUD addressing.
func newWebhookID() string {
	buf := make([]byte, 8)
	_, _ = rand.Read(buf)
	return "wh-" + hex.EncodeToString(buf)
}

// generateWebhookSecret returns a 32-byte hex string. Operators
// who supply their own secret on POST take precedence; the auto-
// generated value is convenient when the receiver also generates
// the secret out-of-band.
func generateWebhookSecret() string {
	buf := make([]byte, 32)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

// parseDebounce parses the §7.3.2 per-receiver debounce window from the
// request body. An empty value leaves the window unset, which preserves
// per-event delivery. A non-empty value parses as a Go duration string;
// an unparsable or negative value writes registry.invalid_argument naming
// the debounce field and returns ok=false so the caller stops.
func parseDebounce(w http.ResponseWriter, raw string) (time.Duration, bool) {
	if raw == "" {
		return 0, true
	}
	d, err := duration.Parse(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument",
			fmt.Sprintf("debounce: %v", err))
		return 0, false
	}
	if d < 0 {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument",
			"debounce: must not be negative")
		return 0, false
	}
	return d, true
}

// validateReceiverURL checks url against the worker's SSRF policy (§7.3.2)
// at registration so a receiver cannot be created or moved to a target the
// policy refuses. The registry originates the outbound request, so the URL
// is validated with the same policy the worker re-checks at delivery; the
// handler reads the policy through s.webhooks.Policy(). A nil policy skips
// the registration-time check, and the worker still re-validates before
// each POST. A rejected target writes registry.invalid_argument naming the
// disallowed host and returns false so the caller stops.
func (s *Server) validateReceiverURL(ctx context.Context, w http.ResponseWriter, url string) bool {
	policy := s.webhooks.Policy()
	if policy == nil {
		return true
	}
	if err := policy.Validate(ctx, url); err != nil {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", err.Error())
		return false
	}
	return true
}
