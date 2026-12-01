package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/registry/core"
)

// Spec: §6.10 (Internal failures), §13.4 — a stored-row admission refusal
// carries the fixed message of its code on the single load and on a bulk-load
// item, and neither carries the resource path or object key the refusal names.
func TestAdmissionRefusal_FixedMessagePerCode(t *testing.T) {
	t.Parallel()
	for _, sentinel := range []error{core.ErrContentHashMismatch, core.ErrStoredSignatureMissing, core.ErrStoredSignatureInvalid} {
		code := sentinel.Error()
		err := fmt.Errorf("%w: resource scripts/run.sh (objects/ab12) is absent from object storage", sentinel)
		rec := httptest.NewRecorder()
		(&Server{}).writeCoreError(rec, httptest.NewRequest(http.MethodGet, "/v1/load_artifact?id=team/a", nil), err)
		var single ErrorResponse
		if jerr := json.Unmarshal(rec.Body.Bytes(), &single); jerr != nil {
			t.Fatal(jerr)
		}
		item := errorEnvelopeFor(context.Background(), "team/a", err)
		for label, env := range map[string]ErrorResponse{"load_artifact": single, "bulk-load item": *item} {
			if env.Code != code || env.Message != internalFailureMessages[code] || env.TraceID == "" {
				t.Errorf("%s %s = %s %q trace %q, want the fixed message and a trace ID", code, label, env.Code, env.Message, env.TraceID)
			}
			if strings.Contains(env.Message, "objects/ab12") || strings.Contains(env.Message, "run.sh") {
				t.Errorf("%s %s message %q names the stored row's detail", code, label, env.Message)
			}
		}
	}
}

// Spec: §6.10 (Internal failures), §4.7 — a re-embed pass that fails inside
// the registry answers the fixed message and a trace ID.
func TestWriteReembedError_UnavailableIsOpaque(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	writeReembedError(rec, httptest.NewRequest(http.MethodPost, "/v1/admin/reembed", nil),
		fmt.Errorf("embed: Post %q: dial tcp 10.0.0.7:11434: connection refused", "http://10.0.0.7:11434/api/embed"))
	var env ErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusInternalServerError || env.Message != unavailableMessage || env.TraceID == "" || strings.Contains(rec.Body.String(), "10.0.0.7") {
		t.Errorf("re-embed failure = %d %s, want 500 with the fixed message, a trace ID, and no host", rec.Code, rec.Body.String())
	}
}

// A caller-supplied value in a log line is quoted, so it cannot start a
// second line, and cut to 256 bytes.
func TestQuoteForLog_QuotesAndBounds(t *testing.T) {
	t.Parallel()
	if got := quoteForLog("/v1/x\nforged"); got != `"/v1/x\nforged"` {
		t.Errorf("quoteForLog = %s, want the newline escaped", got)
	}
	if got := quoteForLog(strings.Repeat("a", 300)); len(got) != 256+2 {
		t.Errorf("quoteForLog of 300 bytes has length %d, want 258", len(got))
	}
}

// Spec: §6.10 (Internal failures), §7.6.2 — a bulk-load item reports the
// trace ID of the bulk-load request, and a code without its own fixed message
// takes the registry.unavailable one.
func TestItemFailure_TraceIDAndMessageFallback(t *testing.T) {
	t.Parallel()
	ctx := withAuditMeta(context.Background(), AuditMeta{TraceID: "4bf92f3577b34da6a3ce929d0e0e4736"})
	if env := itemFailure(ctx, "team/a", "registry.unavailable", fmt.Errorf("boom")); env.TraceID != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Errorf("item trace ID = %q, want the request's", env.TraceID)
	}
	if got := internalFailureMessage("registry.some_future_code"); got != unavailableMessage {
		t.Errorf("fallback message = %q, want the registry.unavailable message", got)
	}
}
