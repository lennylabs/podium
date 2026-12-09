package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/lennylabs/podium/pkg/clientfloor"
	"github.com/lennylabs/podium/pkg/version"
)

// spec: SS 6.10 — every error the bridge returns to the MCP client is a
// structured envelope carrying the namespaced code, message, optional
// machine-readable details, retryable flag, and suggested_action. The
// human-readable summary stays on the `error` key so existing host
// tooling keeps a single string to display.

// registryError is a §6.10 envelope decoded from a registry HTTP error
// response. It implements error so it flows through the existing
// (body, error) return contract of fetchJSON, and exposes the discrete
// fields so callers can forward them without re-parsing a string.
type registryError struct {
	Status          int
	Code            string
	Message         string
	Details         map[string]any
	Retryable       bool
	SuggestedAction string
	// TraceID is the trace ID the registry sets on the envelope of a failure
	// inside it, under which its log records the underlying error.
	TraceID string
}

func (e *registryError) Error() string {
	if e.Code != "" {
		return e.Code + ": " + e.Message
	}
	return e.Message
}

// parseRegistryError decodes the §6.10 envelope from a >=400 registry
// response body. When the body is a structured envelope with a code, the
// discrete fields are preserved; otherwise the status and raw body are
// kept in the message, matching the prior "HTTP <status>: <body>" form.
func parseRegistryError(status int, body []byte) error {
	var env struct {
		Code            string         `json:"code"`
		Message         string         `json:"message"`
		Details         map[string]any `json:"details"`
		Retryable       bool           `json:"retryable"`
		SuggestedAction string         `json:"suggested_action"`
		TraceID         string         `json:"trace_id"`
	}
	if err := json.Unmarshal(body, &env); err == nil && env.Code != "" {
		// Spec: §7.2.3 — a floor refusal's message is operator text that
		// reaches the host and the model, so it is rendered: invalid UTF-8
		// replaced, control characters removed, and the length bounded.
		if env.Code == clientfloor.Code {
			env.Message = clientfloor.RenderMessage(env.Message)
			env.SuggestedAction = clientfloor.RenderMessage(env.SuggestedAction)
		}
		return &registryError{
			Status: status,
			Code:   env.Code,
			// The registry's message repeats the code as its own prefix
			// ("registry.not_found: <id>"), and Error() and the MCP
			// envelope both prepend the code, so the prefix is dropped
			// here to keep a client from reading the code twice.
			Message:         strings.TrimPrefix(env.Message, env.Code+": "),
			Details:         env.Details,
			Retryable:       env.Retryable,
			SuggestedAction: env.SuggestedAction,
			TraceID:         env.TraceID,
		}
	}
	return &registryError{Status: status, Message: fmt.Sprintf("HTTP %d: %s", status, body)}
}

// errorResult builds the §6.10 structured MCP error result from a
// message. When the message is prefixed with a namespaced code (for
// example "network.registry_unreachable: ..."), the code is split out
// and the retryable / suggested_action defaults for bridge-originated
// codes are filled in. Messages without a namespaced prefix (decode
// failures, "unknown tool", and similar internal errors) stay a bare
// {"error": "<msg>"} since they are outside the §6.10 code taxonomy.
func errorResult(msg string) map[string]any {
	code, rest := splitNamespacedCode(msg)
	if code == "" {
		return map[string]any{"error": msg}
	}
	retryable, suggested := bridgeCodeMeta(code)
	return errorEnvelope(code, rest, nil, retryable, suggested)
}

// materializeFailure converts a pkg/materialize write error into the error
// result. The package's own errors already begin with "materialize: ", so the
// prefix is added only to an error that lacks it, such as an operating-system
// error the writer returns unwrapped.
func materializeFailure(err error) map[string]any {
	msg := err.Error()
	if !strings.HasPrefix(msg, "materialize: ") {
		msg = "materialize: " + msg
	}
	return errorResult(msg)
}

// errorResultFrom converts an error into the §6.10 structured result. A
// *registryError carries the registry-set envelope fields through
// unchanged, trace_id included, so the host can quote the ID an operator
// finds the registry's log line under; any other error falls back to
// errorResult on its message.
//
// Spec: §6.10 (Internal failures)
func errorResultFrom(err error) map[string]any {
	// Spec: §6.10 (auth.token_expired) — a credential the MCP server cannot
	// obtain fails a meta-tool call and a resource request alike.
	var cred *credentialError
	if errors.As(err, &cred) {
		return credentialFailure(cred)
	}
	var re *registryError
	if errors.As(err, &re) && re.Code != "" {
		m := errorEnvelope(re.Code, re.Message, re.Details, re.Retryable, re.SuggestedAction)
		if re.TraceID != "" {
			m["trace_id"] = re.TraceID
		}
		return m
	}
	return errorResult(err.Error())
}

// servedRecordFailure converts a refusal of a served load_artifact body to
// the §6.10 result. A record of a version this build does not implement
// carries the served and implemented versions in details and the upgrade
// notice as its message. A version 2 record is a request binding refusal
// of requestedID, with the constraint delivery_record and details.served
// and details.required, as every other binding refusal names the artifact;
// every other refusal keeps the code its message leads with.
//
// Spec: §4.7.10 (Verification procedure step 2), §6.10
func servedRecordFailure(err error, requestedID string) map[string]any {
	var rv *version.RecordVersionUnsupportedError
	if errors.As(err, &rv) {
		return errorEnvelope(version.CodeRecordVersionUnsupported, rv.Message(), rv.Details(), rv.Retryable(), rv.SuggestedAction())
	}
	return verifyFailureResult(err, requestedID)
}

// errorResultWithStatus surfaces a non-200 HTTP status alongside the error
// message for callers that fetch over HTTP.
func errorResultWithStatus(msg string, status int) any {
	if status == http.StatusOK {
		return errorResult(msg)
	}
	return errorResult(fmt.Sprintf("%s (HTTP %d)", msg, status))
}

// errorEnvelope assembles the MCP error result map. `error` holds the
// human-readable "code: message" summary; the discrete envelope fields
// sit alongside it. details and suggested_action are omitted when empty.
func errorEnvelope(code, message string, details map[string]any, retryable bool, suggested string) map[string]any {
	summary := message
	if code != "" {
		summary = code + ": " + message
	}
	m := map[string]any{
		"error":     summary,
		"code":      code,
		"message":   message,
		"retryable": retryable,
	}
	if len(details) > 0 {
		m["details"] = details
	}
	if suggested != "" {
		m["suggested_action"] = suggested
	}
	return m
}

// bridgeCodeMeta returns the §6.10 retryable flag and remediation hint
// for codes the bridge originates itself. Registry-originated codes
// already carry these fields (decoded in fetchJSON), so they are not
// re-derived here.
func bridgeCodeMeta(code string) (retryable bool, suggested string) {
	switch code {
	case "network.registry_unreachable":
		return true, "Check network connectivity to the registry; the request can be retried once it is reachable."
	case "config.unknown_harness":
		return false, "Set PODIUM_HARNESS to a registered adapter identifier."
	case "materialize.signature_invalid":
		return false, "The registry served bytes whose signature did not validate; verify the artifact's signing provenance before use."
	// Spec: §4.7.11, §6.10 — the consumer verification codes the bridge
	// originates. A stale root clears once a refresh succeeds; every other
	// refusal repeats until the registry, the bundle, or the policy changes.
	case "materialize.request_mismatch":
		return false, "The registry answered with a record that does not answer the request, or the requested ID or a resource path breaks the well-formed rule. Check the ID and the version argument; a registry that substitutes records is not to be trusted."
	case "materialize.attestation_missing":
		return false, "The artifact carries no attestation the registry serves, or the bundle is not cached offline. Ask the author to sign the layer, or load it while the registry is reachable."
	case "materialize.attestation_invalid":
		return false, "An attestation of the artifact fails verification. Check the trusted roots of the policy and PODIUM_ATTESTATION_MAX_BYTES."
	case "materialize.attestation_untrusted":
		return false, "No signer the consumer trust policy names attested the artifact. Add a rule with the author's signer to the policy file that ~/.podium/sync.yaml names, or load another artifact."
	case "materialize.attestation_mismatch":
		return false, "The served record differs from what the signer attested. Reingest the layer from the signed commit."
	case "materialize.attestation_root_stale":
		return true, "The public-good trusted root is past its maximum age. Let the MCP server refresh it through the Sigstore TUF repository, or raise root_max_age."
	case "config.attestation_policy_unavailable":
		return false, "Fix the consumer trust policy that the message names: ~/.podium/sync.yaml, the machine sync.yaml, or the policy file."
	case "materialize.stale_resolution":
		// Spec: §6.9. Retrying in the same session reproduces the refusal,
		// because the registry pins `latest` per session (§4.7.6).
		return false, "A party between the registry and the MCP server served an older record for a latest load, or the registry served it from a lagging replica in read-only mode. A new session loads the current latest once the registry is out of read-only mode: pass a new session_id, or restart the MCP server when the load passes none. If the registry was restored from a backup, a lagging replica was promoted, or the newest version left the caller's view, stop every MCP server that uses this cache directory and run podium cache reset-revisions <id>."
	}
	return false, ""
}

// splitNamespacedCode separates a leading "namespace.code: rest" prefix
// from a message. It returns an empty code when the prefix is not a
// §6.10-style namespaced code (lowercase dotted segments with no spaces).
func splitNamespacedCode(msg string) (code, rest string) {
	i := strings.Index(msg, ": ")
	if i <= 0 {
		return "", msg
	}
	prefix := msg[:i]
	if !isNamespacedCode(prefix) {
		return "", msg
	}
	return prefix, msg[i+2:]
}

// isNamespacedCode reports whether s looks like a §6.10 code: at least
// two dot-separated lowercase segments, e.g. "auth.untrusted_runtime".
func isNamespacedCode(s string) bool {
	if s == "" || s[len(s)-1] == '.' {
		return false
	}
	dot := false
	for i, r := range s {
		switch {
		case r >= 'a' && r <= 'z':
			// always allowed
		case r >= '0' && r <= '9', r == '_':
			if i == 0 {
				return false
			}
		case r == '.':
			if i == 0 {
				return false
			}
			dot = true
		default:
			return false
		}
	}
	return dot
}
