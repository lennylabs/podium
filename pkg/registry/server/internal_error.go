package server

import (
	"context"
	"log"
	"net/http"
	"strconv"

	"github.com/lennylabs/podium/pkg/audit"
)

// unavailableMessage is the fixed message of a registry.unavailable failure.
const unavailableMessage = "The registry could not complete the request because of an internal failure."

// internalFailureMessages maps each code a failure inside the registry is
// answered with to its fixed message. The underlying error can come from the
// metadata store, its database driver, the object store, the vector backend,
// the embedding provider, or the signing provider, and its text can name a
// database host and port, a schema that carries a tenant ID, or a statement,
// so no envelope carries it. The admission messages name no resource path or
// object key for the same reason.
//
// Spec: §6.10 (Internal failures), §13.4
var internalFailureMessages = map[string]string{
	"registry.unavailable":              unavailableMessage,
	"registry.unknown":                  "The registry could not complete this item because of an internal failure.",
	"materialize.content_hash_mismatch": "The registry refused a stored row whose bytes do not reproduce its stored content hash.",
	"materialize.signature_invalid":     "The registry refused a stored row whose signature does not verify under its verification key set.",
	"materialize.signature_missing":     "The registry refused a stored row that carries no signature.",
}

// internalFailureMessage returns the fixed message of code, falling back to
// the registry.unavailable message for a code with no entry so an unlisted
// code still never carries the underlying error.
func internalFailureMessage(code string) string {
	if m, ok := internalFailureMessages[code]; ok {
		return m
	}
	return unavailableMessage
}

// contextTraceID returns the §8.1 trace ID that withAuditMetaMiddleware
// attached to ctx, and "" when none is attached.
func contextTraceID(ctx context.Context) string {
	if m, ok := AuditMetaFromContext(ctx); ok {
		return m.TraceID
	}
	return ""
}

// requestTraceID returns the §8.1 trace ID of r: the one the audit
// middleware attached, so the error envelope, the log line, and the request's
// audit records share it, or, on a route outside that middleware such as the
// layer routes, the one the request's headers carry or a fresh one.
//
// Spec: §6.10 (Internal failures), §8.1
func requestTraceID(r *http.Request) string {
	if id := contextTraceID(r.Context()); id != "" {
		return id
	}
	return traceIDFromRequest(r)
}

// internalFailure logs err under traceID and returns the envelope that
// reports it: code, msg, and the trace ID, with no text of err. where names
// the operation in the log line.
//
// Spec: §6.10 (Internal failures)
func internalFailure(traceID, where, code, msg string, err error) *ErrorResponse {
	// The error is quoted, so a newline in it cannot forge a second line.
	log.Printf("registry: %s: %s (trace_id=%s): %s", where, code, traceID, strconv.Quote(err.Error()))
	e := &ErrorResponse{Code: code, Message: msg, TraceID: traceID}
	enrichEnvelope(e)
	return e
}

// itemFailure is internalFailure for one item of a bulk load, whose trace ID
// is the bulk-load request's. A context without one gets a fresh trace ID,
// so the item's envelope and its log line still match.
//
// Spec: §6.10 (Internal failures), §7.6.2
func itemFailure(ctx context.Context, artifactID, code string, err error) *ErrorResponse {
	traceID := contextTraceID(ctx)
	if traceID == "" {
		traceID = audit.NewTraceID()
	}
	return internalFailure(traceID, "bulk load item "+quoteForLog(artifactID), code, internalFailureMessage(code), err)
}

// writeInternalError answers r with a failure inside the registry: status,
// code, and the code's fixed message, with the request's trace ID in the
// envelope and the underlying error in the registry log only.
//
// Spec: §6.10 (Internal failures)
func writeInternalError(w http.ResponseWriter, r *http.Request, status int, code string, err error) {
	writeInternalFailure(w, r, status, code, internalFailureMessage(code), err)
}

// writeUnavailable answers r with 500 registry.unavailable for err, which
// names a failure inside the registry.
//
// Spec: §6.10 (Internal failures)
func writeUnavailable(w http.ResponseWriter, r *http.Request, err error) {
	writeInternalError(w, r, http.StatusInternalServerError, "registry.unavailable", err)
}

// writeInternalFailure is writeInternalError with a caller-chosen fixed
// message, for a route whose message names the failed operation, such as the
// quota read or the browser sign-in exchange. msg is a constant of the
// caller and never carries the text of err.
//
// Spec: §6.10 (Internal failures)
func writeInternalFailure(w http.ResponseWriter, r *http.Request, status int, code, msg string, err error) {
	e := internalFailure(requestTraceID(r), r.Method+" "+quoteForLog(r.URL.Path), code, msg, err)
	writeJSON(w, status, e)
}

// publicReason returns the reason a successful response carries for one
// failure entry: reason itself when public is empty, because it describes the
// caller's own content, and otherwise public, the fixed text of the failure's
// kind, after logging reason under the request's trace ID. traceID is set on
// the first replacement so every entry of one response shares it and the
// caller adds it to the body.
//
// Spec: §6.10 (Internal failures)
func publicReason(r *http.Request, traceID *string, subject, reason, public string) string {
	if public == "" {
		return reason
	}
	if *traceID == "" {
		*traceID = requestTraceID(r)
	}
	log.Printf("registry: %s %s: %s (trace_id=%s): %s", r.Method, quoteForLog(r.URL.Path), quoteForLog(subject), *traceID, strconv.Quote(reason))
	return public
}

// quoteForLog quotes a caller-supplied value for a log line, so a value with
// a newline cannot forge a second line.
func quoteForLog(s string) string {
	const limit = 256
	if len(s) > limit {
		s = s[:limit]
	}
	return strconv.Quote(s)
}
