package server

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"

	"github.com/lennylabs/podium/pkg/layer/layerid"
	"github.com/lennylabs/podium/pkg/layer/webhook"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
)

// maxWebhookBody bounds the inbound webhook payload read so a hostile or
// misconfigured sender cannot exhaust memory. §9.3 "Bounded payloads": the
// verifier only needs the raw body to recompute the HMAC.
const maxWebhookBody = 1 << 20 // 1 MiB

// webhookRefusal is the one message of every refused delivery. It names no
// layer, tenant, source type, or provider, because a delivery carries no
// caller identity and a refusal that varied by cause would tell anyone on the
// network which layer IDs exist and how each is sourced.
//
// Spec: §7.3.1 (Inbound webhook refusals)
const webhookRefusal = "webhook delivery refused: the signature does not verify for the named layer"

// placeholderWebhookSecret is the secret every delivery's body is hashed
// under, whatever the named layer, so the hashing work does not depend on
// whether the layer exists, how it is sourced, or which provider it names. It
// is random per process, and its digest is never compared with anything.
var placeholderWebhookSecret = newPlaceholderWebhookSecret()

// placeholderMAC computes the HMAC-SHA256 of body under the placeholder
// secret and discards it. It is the default LayerEndpoint.webhookMAC.
//
// Spec: §7.3.1 (Inbound webhook refusals)
func placeholderMAC(body []byte) {
	mac := hmac.New(sha256.New, []byte(placeholderWebhookSecret))
	_, _ = mac.Write(body)
	_ = mac.Sum(nil)
}

func newPlaceholderWebhookSecret() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand does not fail on a supported platform; a fixed value
		// still refuses every delivery, because the handler never accepts
		// a placeholder check.
		return "podium-webhook-placeholder-secret"
	}
	return hex.EncodeToString(b)
}

// handleWebhook is the §7.3.1 inbound webhook ingest trigger
// (POST /v1/ingest/webhook/{id}, or /v1/ingest/webhook/{tenant}/{id} on a
// multi-tenant endpoint). It loads the layer's configured
// GitProvider and webhook secret, verifies the delivery signature through
// the process-global webhook.Default GitProvider registry (§9.1/§9.2), and
// only on success queues the reingest the polling endpoint records. A
// failed verification returns 401 ingest.webhook_invalid (§6.10) and never
// reaches the content store. A delivery that names no layer, an unknown or
// inactive tenant, or a layer that is not a git source gets that same
// response after the same signature work, so the route is no oracle for
// layer IDs or source types.
//
// The GitProvider registry is the build-path consumer that makes "import a
// custom GitProvider into a source build" change behavior: a provider
// registered via webhook.Default.Register is selected here by the layer's
// configured provider id without editing this handler.
//
// Spec: §7.3.1
func (e *LayerEndpoint) handleWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "registry.invalid_argument",
			"method not allowed: "+r.Method)
		return
	}
	if rejectIfReadOnly(w, e.mode) {
		return
	}
	id := r.PathValue("id")
	if id == "" {
		id = r.URL.Query().Get("id")
	}
	if id == "" {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", "layer id required")
		return
	}
	cfg, found, err := e.webhookLayer(r, id)
	if err != nil {
		writeUnavailable(w, r, err)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxWebhookBody))
	if err != nil {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", "could not read body")
		return
	}
	// Spec: §7.3.1 (Inbound webhook refusals) — every delivery costs two
	// HMAC computations over the body: one under the placeholder secret, and
	// either the built-in provider's own single hash or a second placeholder
	// hash. A missing layer, a layer that is not a git source, a provider the
	// registry has not registered, and one that declares no constant work all
	// take the second placeholder hash, so the hashing a refusal costs does
	// not tell an existing layer of a built-in provider from a missing ID.
	e.webhookMAC(body)
	verifiable := found && cfg.SourceType == "git"
	provID := cfg.GitProvider
	if provID == "" {
		provID = "github"
	}
	if !verifiable || !webhook.Default.ConstantWork(provID) {
		e.webhookMAC(body)
	}
	var verr error
	if verifiable {
		verr = webhook.Default.Verify(provID, body, webhookSignatureHeader(r, provID), cfg.WebhookSecret)
	}
	if !verifiable || verr != nil {
		// §6.10 ingest.webhook_invalid: the signature did not verify, the
		// provider id has no registered GitProvider, or the delivery names no
		// git layer. The delivery is rejected before any ingest so unverified
		// content never reaches the store, and the message is the same for
		// every cause.
		writeError(w, http.StatusUnauthorized, "ingest.webhook_invalid", webhookRefusal)
		return
	}
	// spec: §7.3.1 — the local-source authorization rule. A verified
	// delivery drives the same ingest the guarded reingest drives, so a
	// stored git layer whose repository string resolves to go-git's file
	// transport is refused here rather than re-read with the registry's own
	// rights by the holder of the per-layer secret. A repository naming a
	// network endpoint is not classified, so every existing webhook for such
	// a layer keeps working, its stored local_path included.
	if !e.authorizeLocalSource(w, r, cfg.SourceType, cfg.LocalPath, cfg.CloneRepo()) {
		return
	}
	// §7.3.1: a verified delivery "fetches the new commit, ingests". Drive
	// the ingest pipeline (no break-glass on the webhook path) and return its
	// result summary. Without a runner wired the handler records the intent.
	// The git host records the response, so the cycle's semantic overlap
	// advisories name only peers in the ingested layer.
	e.runIngestAndRespond(w, r.WithContext(core.ContextWithWebhookTrigger(r.Context())), cfg, nil)
}

// webhookLayer loads the layer a delivery names. A single-tenant endpoint
// reads its bound tenant. A multi-tenant endpoint reads the tenant ID from the
// path, because the delivery carries no caller organization from which §6.3.1
// could select one, and requires that tenant to be provisioned and active. A
// deactivated tenant's rows persist, so the layer read alone would still find
// its layer; an unknown and an inactive tenant report found=false, as a
// delivery naming no layer does, and so does a layer whose ID breaks the §4.6
// layer ID rule. A store failure is returned as an error.
//
// Spec: §7.3.1 (Inbound webhook refusals)
func (e *LayerEndpoint) webhookLayer(r *http.Request, id string) (cfg store.LayerConfig, found bool, err error) {
	ctx := r.Context()
	tenantID, _ := e.tenant(ctx)
	if e.multiTenant {
		tenantID = r.PathValue("tenant")
		t, err := e.store.GetTenant(ctx, tenantID)
		if err != nil && !errors.Is(err, store.ErrTenantNotFound) {
			return store.LayerConfig{}, false, err
		}
		if err != nil || !t.Active {
			return store.LayerConfig{}, false, nil
		}
	}
	cfg, err = e.store.GetLayerConfig(ctx, tenantID, id)
	if errors.Is(err, store.ErrNotFound) {
		return store.LayerConfig{}, false, nil
	}
	if err != nil {
		return store.LayerConfig{}, false, err
	}
	// Spec: §4.6 (Stored layers whose ID breaks the rule) — no ingest cycle
	// runs for such a layer, so a delivery that names it is refused as one
	// that names no layer.
	if !layerid.Valid(cfg.ID) {
		return store.LayerConfig{}, false, nil
	}
	return cfg, true, nil
}

// webhookSignatureHeader returns the signature credential for the named
// GitProvider from the delivery headers. Each provider reads one header, the
// one its Git host sends. GitHub signs in X-Hub-Signature-256, which the github
// provider reads alone (§7.3.1 Inbound webhook refusals). Bitbucket Cloud,
// Server, and Data Center sign in X-Hub-Signature as "sha256=<hex>" and send
// no X-Hub-Signature-256, so the bitbucket provider reads X-Hub-Signature
// alone. GitLab sends a shared token in X-Gitlab-Token. A custom provider's
// deliveries are read from X-Hub-Signature-256 alone, so a sender cannot steer
// a provider's check to another hash algorithm through the legacy
// X-Hub-Signature (sha1) header.
func webhookSignatureHeader(r *http.Request, provID string) string {
	switch provID {
	case "gitlab":
		return r.Header.Get("X-Gitlab-Token")
	case "bitbucket":
		return r.Header.Get("X-Hub-Signature")
	default: // github and custom providers
		return r.Header.Get("X-Hub-Signature-256")
	}
}
