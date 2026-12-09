package server

import (
	"errors"
	"strings"

	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/registry/core"
)

// spec: SS 6.10 — the structured error envelope carries a `retryable`
// flag and a `suggested_action` remediation hint. errorCodeMeta is the
// per-code source of truth for both so every emission path (writeError,
// writeErrorDetails, writeQuotaError, writeCoreError, and the batch-load
// errorEnvelopeFor) reports them consistently rather than leaving them
// unset.
type errorCodeMeta struct {
	// retryable reports whether the condition clears on its own so the
	// caller may retry the same request without operator action.
	retryable bool
	// suggestedAction is the operator remediation hint. Empty when the
	// code has no single actionable remediation.
	suggestedAction string
	// byConstraint replaces suggestedAction for an envelope whose
	// details.constraint names a cause with a remediation of its own.
	byConstraint map[string]string
}

// errorCodeRegistry maps a §6.10 namespaced code to its envelope
// defaults. Codes absent from the map default to retryable=false and an
// empty suggested_action. Entries cover both codes the server emits over
// HTTP today and the spec's canonical examples (auth.untrusted_runtime,
// quota.storage_exceeded) so the remediation text is defined in one
// place if any handler emits them.
var errorCodeRegistry = map[string]errorCodeMeta{
	// Spec: §6.10 — a request the cnsa2 profile refuses repeats until the
	// request or the profile changes.
	cryptoprofile.CodeMaterializeViolation: {
		suggestedAction: "Pin the version with its sha384: content digest, or ask the registry operator to add the surface to PODIUM_CRYPTO_EXCEPTIONS.",
	},
	// Transient conditions: the caller may retry.
	"registry.unavailable": {
		retryable:       true,
		suggestedAction: "Retry the request; if the condition persists, check the registry's health endpoint and logs.",
	},
	"quota.search_qps_exceeded": {
		retryable:       true,
		suggestedAction: "Reduce the search request rate or raise the tenant's search QPS quota.",
	},
	"quota.materialize_rate_exceeded": {
		retryable:       true,
		suggestedAction: "Reduce the load_artifact and bulk-load request rate, retry refused items after a backoff, or raise the tenant's materialize quota.",
	},
	// spec §13.2.1: read-only mode is a transient state the registry
	// leaves automatically once the Postgres primary is reachable again,
	// so a write rejected with registry.read_only succeeds on retry once
	// the registry recovers, with no operator action required.
	"registry.read_only": {
		retryable:       true,
		suggestedAction: "Retry the write once the registry leaves read-only mode; reads continue to serve from the replica.",
	},
	// spec §13.4: stored-row admission refuses a row that fails its
	// integrity check before the registry serves it. The condition is in the
	// stored row, so a retry fails the same way until an operator repairs
	// the row, and each hint names that repair.
	"materialize.content_hash_mismatch": {
		suggestedAction: "The registry refused a stored row whose bytes do not reproduce its stored content hash; retrying does not help. An operator reads the registry log for the row, then restores it from backup, reruns the reviewed sign-stored-rows pass where the rewrite held it back, or publishes a new version of the artifact.",
	},
	"materialize.signature_invalid": {
		suggestedAction: "The registry refused a stored row whose signature does not verify under any key of its verification key set; retrying does not help. An operator restores the signing key or lists its public half on a verify: line of the key file and runs sign-stored-rows, or publishes a new version of the artifact.",
	},
	"materialize.signature_missing": {
		suggestedAction: "The signing registry refused a stored row that carries no signature; retrying does not help. An operator signs it with a reviewed sign-stored-rows --include-unsigned dry run and a run with its --plan-digest, or publishes a new version of the artifact.",
	},
	// spec §7.3.1 ingest-cases: "Same version, different content_hash |
	// Rejected as ingest.immutable_violation. The author bumps the version."
	// A stored (artifact_id, version) is immutable (§4.7), so retrying the
	// same content never succeeds; the remediation is a version bump.
	"ingest.immutable_violation": {
		suggestedAction: "Bump the artifact version; an existing version's content is immutable.",
	},
	// spec §7.3.1 ingest-cases: "Lint failure | Rejected as
	// ingest.lint_failed. The artifact remains at its previous version (if
	// any)." The refusal is a fault in the layer's content, so reingesting the
	// same source repeats it; the remediation is to correct the artifact the
	// message names. This is the code an unparseable manifest carries, and the
	// hint is what keeps that refusal off the registry-availability
	// remediation.
	"ingest.lint_failed": {
		suggestedAction: "Correct the artifact the message names in the layer's source, then reingest; the same source fails identically until it is fixed.",
	},
	// spec §4.7.11 (Ingest verification): the attestation steps refuse a
	// cycle whose layer content no accepted bundle covers. The condition is
	// in the layer's source or its policy, so a retry of the same source
	// fails the same way; `podium layer show` prints the next step for each
	// constraint.
	"ingest.attestation_missing": {
		suggestedAction: "Run the signing workflow on the tracked ref and check that the layer's signers match the bundles' certificates; `podium layer show <id>` prints the next step for the constraint.",
	},
	"ingest.attestation_mismatch": {
		suggestedAction: "The tracked ref holds content no bundle covers; run the signing workflow on it, and compare the listed subjects with `podium attest check`.",
	},
	"ingest.attestation_stale": {
		suggestedAction: "Run the signing workflow on the current tip of the main branch; after a rewrite or a change of the layer's source, reset the mark with `podium layer reingest <id> --reset-attestation-mark`.",
	},
	"ingest.attestation_invalid": {
		suggestedAction: "Rebuild the attestation directory within the limits, or rename the package directories the details list.",
	},
	// Spec: §4.7.11 (Tenant trust floor) — a policy that the tenant trust
	// floor makes invalid is fixed against the floor, which the generic
	// hint does not name.
	"ingest.attestation_policy_invalid": {
		suggestedAction: "Update the layer's trust policy with `podium layer update` so that it holds a requirement and names only configured Sigstore instances.",
		byConstraint: map[string]string{
			"below_floor":           floorPolicyAction,
			"missing_required_type": floorPolicyAction,
			"signer_outside_floor":  floorPolicyAction,
			"crypto_profile":        "Replace each signer the registry's cnsa2 profile refuses with an ML-DSA-87 key-based signer, or add attestation to PODIUM_CRYPTO_EXCEPTIONS (attestation:cnsa1 admits an ECDSA P-384 signer).",
		},
	},
	// The public-good root is stale until a refresh succeeds, which the
	// registry retries on its own, so a later reingest can succeed without
	// operator action.
	"ingest.attestation_root_stale": {
		retryable:       true,
		suggestedAction: "Check the registry's access to the Sigstore TUF repository, or set PODIUM_ATTESTATION_TRUSTED_ROOT_FILE.",
	},
	// spec §7.3.3, §13.4: a tenant creation that must run key-migration parts
	// that change the store is refused, and a retry is refused the same way
	// until an operator runs the key migration.
	"config.layer_keys_migration_required": {
		suggestedAction: "Back up the store, run podium-server layer-keys migrate or podium admin layer-keys migrate, and send the request again.",
	},
	// Hard caps: retrying without operator action does not succeed.
	"quota.layer_count_exceeded": {
		suggestedAction: "Remove an existing user-defined layer or raise the tenant's layer quota.",
	},
	"quota.storage_exceeded": {
		suggestedAction: "Remove unused artifacts or raise the tenant's storage quota.",
	},
	// The spec's canonical §6.10 example: an injected-session-token whose
	// issuer is not a registered runtime key. The remediation text is the
	// verbatim spec string.
	"auth.untrusted_runtime": {
		suggestedAction: "Add the runtime's signing key with 'podium admin runtime register --keys-file', then restart the registry.",
	},
	// §6.3.3 / §6.10: the registry-process oidc-jwt provider's codes. The
	// remediation names both accepted credential locations, because the
	// registry verifies the same token whether a gateway forwarded it in the
	// configured token header or the registry obtained it through the §6.3.4
	// exchange and returned it in the session cookie.
	"auth.token_expired": {
		suggestedAction: "Refresh the token. For 'injected-session-token' the runtime reissues it; for 'oidc-jwt' a gateway forwards a new token, and a browser session is renewed by signing in again.",
	},
	"auth.untrusted_token": {
		suggestedAction: "Verify the token reaching the registry comes from the issuer and audience configured for 'oidc-jwt' (PODIUM_OAUTH_ISSUER, PODIUM_OAUTH_AUDIENCE). A gateway-forwarded token is corrected at the gateway; a browser session is re-established by signing in again.",
	},
	"auth.tenant_unknown": {
		suggestedAction: "Provision the organization as a tenant, or forward a token whose org_id claim names an existing tenant.",
	},
	// §6.3.4 / §6.10: the browser acquisition flow's codes. Both are
	// permanent for the request that took them, so neither is retryable.
	// auth.csrf_invalid covers the browser-origin gate's refusal and the
	// sign-in callback's pre-authorization refusal on one axis.
	"auth.csrf_invalid": {
		suggestedAction: "Reload the web UI and retry the operation from it; if the registry is behind a gateway, pass the browser-facing Host header through unrewritten.",
	},
	"auth.exchange_failed": {
		suggestedAction: "Check the configured OAuth client credential and that the redirect URI the registry sends is registered with the identity provider for this client.",
	},
	// §7.3.3: tenant management is a multi-tenant-only capability. A
	// single-tenant registry has no additional tenant to manage, so the
	// operation never succeeds outside multi-tenant mode.
	"registry.tenant_management_unavailable": {
		suggestedAction: "Start the registry in multi-tenant mode (PODIUM_MULTI_TENANT) to manage tenants.",
	},
	// §6.10: the overlap rebuild and the re-embed need configuration the
	// operator may leave off, and the same request fails until the
	// configuration changes and the registry restarts.
	"registry.overlap_rebuild_unavailable": {
		suggestedAction: "Set PODIUM_LINT_SEMANTIC_OVERLAP=on and configure a search index (PODIUM_VECTOR_BACKEND with PODIUM_EMBEDDING_PROVIDER, or a self-embedding vector backend), then restart the registry.",
	},
	// §7.2.1: the registry refuses the same body until the operator raises
	// PODIUM_REQUEST_MAX_BODY_BYTES, so the refusal is not retryable.
	requestTooLargeCode: {
		suggestedAction: "Send a smaller request, such as a batch that names fewer IDs, or ask the registry operator to raise PODIUM_REQUEST_MAX_BODY_BYTES.",
	},
	"registry.reembed_unavailable": {
		suggestedAction: "Configure vector search (PODIUM_VECTOR_BACKEND with PODIUM_EMBEDDING_PROVIDER, or a self-embedding vector backend), then restart the registry.",
	},
}

// floorPolicyAction is the suggested action of a layer trust policy that the
// tenant trust floor makes invalid.
const floorPolicyAction = "Update the layer's trust policy with `podium layer update` until it meets the tenant trust floor; a tenant admin lists every reason the floor makes it invalid with GET /v1/layers/trust_floor. A layer declared in registry.yaml takes its policy from the declaration, so change the declaration and restart the registry."

// admissionCode returns the §6.10 code of a §13.4 stored-row admission
// refusal: the sentinel's own text, which is the code it names. None of the
// codes has a registry entry, so each is served retryable: false.
// Callers reach it only for an error that wraps one of the three, so the
// registry.unavailable return is defensive.
func admissionCode(err error) string {
	for _, sentinel := range []error{core.ErrContentHashMismatch, core.ErrStoredSignatureMissing, core.ErrStoredSignatureInvalid} {
		if errors.Is(err, sentinel) {
			return sentinel.Error()
		}
	}
	return "registry.unavailable"
}

// enrichEnvelope fills the retryable flag and suggested_action from the
// per-code registry when the caller has not already set them, taking the
// action of the details' constraint where the code names one for it. An
// explicitly-set retryable=true is never downgraded, and a caller-set
// suggested_action wins over the default.
func enrichEnvelope(e *ErrorResponse) {
	meta, ok := errorCodeRegistry[e.Code]
	if !ok {
		return
	}
	if meta.retryable {
		e.Retryable = true
	}
	if e.SuggestedAction != "" {
		return
	}
	e.SuggestedAction = meta.suggestedAction
	if constraint, _ := e.Details["constraint"].(string); meta.byConstraint[constraint] != "" {
		e.SuggestedAction = meta.byConstraint[constraint]
	}
}

// isProfileRefusal reports whether err is a refusal of the cnsa2 profile at
// use.
func isProfileRefusal(err error) bool {
	_, ok := cryptoprofile.UseSurface(err)
	return ok
}

// profileRefusalEnvelope is the §6.10 envelope of a cnsa2 refusal at use:
// materialize.crypto_profile_violation with details.surface.
//
// Spec: §6.10 (materialize.crypto_profile_violation)
func profileRefusalEnvelope(err error) *ErrorResponse {
	surface, _ := cryptoprofile.UseSurface(err)
	msg := strings.TrimPrefix(err.Error(), cryptoprofile.CodeMaterializeViolation+": ")
	e := &ErrorResponse{Code: cryptoprofile.CodeMaterializeViolation, Message: msg, Details: map[string]any{"surface": string(surface)}}
	enrichEnvelope(e)
	return e
}
