package main

import (
	"encoding/json"
	"strings"

	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/clientfloor"
	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/registry/filesystem"
	"github.com/lennylabs/podium/pkg/version"
)

// resourceURIPrefix is the scheme + path the bridge uses to address an
// artifact through MCP's resource protocol. The artifact's canonical ID
// (which may itself contain slashes, e.g. "finance/close/checklist")
// follows the prefix verbatim.
const resourceURIPrefix = "podium://artifact/"

// resourceMimeType labels every mirrored artifact body. Artifact
// manifests are Markdown with YAML frontmatter.
const resourceMimeType = "text/markdown"

// resourcesListResult is the §5.0 read-only mirror enumeration: one
// resource per artifact in the caller's effective view.
type resourcesListResult struct {
	Resources []resourceDescriptor `json:"resources"`
}

type resourceDescriptor struct {
	URI      string `json:"uri"`
	Name     string `json:"name"`
	MimeType string `json:"mimeType"`
}

// handleResourcesList answers MCP `resources/list`. It enumerates the
// caller's full effective view through the registry's no-top-K
// /v1/sync/manifest endpoint and maps each artifact to a resource URI.
// `mcp-server` artifacts are filtered out for the same reason they are
// filtered from the bridge's tool results (§5): a bridge host fixes its
// MCP server list at startup and cannot connect to one discovered
// mid-session. The mirror is read-only and never materializes.
func (s *mcpServer) handleResourcesList() any {
	body, err := s.fetchJSON("/v1/sync/manifest", nil)
	if err != nil {
		return resourceFetchFailure(err)
	}
	var view struct {
		Artifacts []struct {
			ID   string `json:"id"`
			Type string `json:"type"`
		} `json:"artifacts"`
	}
	if err := json.Unmarshal(body, &view); err != nil {
		return errorResult("decode sync/manifest: " + err.Error())
	}
	out := []resourceDescriptor{}
	for _, a := range view.Artifacts {
		if a.ID == "" || hiddenFromBridge(a.Type) {
			continue
		}
		out = append(out, resourceDescriptor{
			URI:      resourceURIPrefix + a.ID,
			Name:     a.ID,
			MimeType: resourceMimeType,
		})
	}
	return resourcesListResult{Resources: out}
}

// handleResourcesRead answers MCP `resources/read`. It resolves the
// requested URI back to an artifact ID, loads the artifact body from the
// same /v1/load_artifact path the canonical `load_artifact` tool uses,
// and returns the artifact's file as the resource content.
// This is the read-only half of the §5.0 mirror. It decodes the body by the
// same §4.7.10 steps load_artifact applies, through parseLoadArtifact, and
// runs the same §6.6 reconstitution and verification, through
// verifyServedArtifact, and the §6.5 freshness check, and performs none of
// load_artifact's other effects: it emits no read event, caches nothing,
// advances no revision mark, runs neither §4.4.1 gate, and materializes
// nothing. A bare read of an ID the §6.4 workspace overlay holds is answered
// by the overlay, as a load_artifact that names no layer is.
//
// Spec: §5.0, §6.6 step 2, §4.7.9, §4.7.10, §6.5, §6.4
func (s *mcpServer) handleResourcesRead(raw json.RawMessage) any {
	// §4.7.11: every read result carries the notices of the process, and the
	// warning of an overlay package of the requested ID that the policy did
	// not apply, as every load result does.
	return s.withLoadNotices(s.resourcesRead(raw), resourceReadID(raw))
}

// resourceReadID returns the artifact ID that a resources/read request names,
// or "" when its URI names none.
func resourceReadID(raw json.RawMessage) string {
	var args struct {
		URI string `json:"uri"`
	}
	if json.Unmarshal(raw, &args) != nil {
		return ""
	}
	id, _, _ := artifactFromResourceURI(args.URI)
	return id
}

// resourcesRead serves one resources/read request.
func (s *mcpServer) resourcesRead(raw json.RawMessage) any {
	var args struct {
		URI string `json:"uri"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errorResult("registry.invalid_argument: the resources/read parameters do not decode: " + err.Error())
	}
	id, layerID, ok := artifactFromResourceURI(args.URI)
	if !ok {
		return errorResult("registry.invalid_argument: uri must be " + resourceURIPrefix + "<id> or " + resourceURIPrefix + "<id>@layer:<layer-ref>")
	}
	// §4.7.11: the requested ID is the ID in the resource URI, with no pin.
	// An ID that breaks the well-formed rule is refused before the request.
	if err := attest.CheckRequestedID(id); err != nil {
		return verifyFailureResult(err, id)
	}
	// §6.4: the workspace overlay replaces the serving copy of its IDs, so it
	// answers a bare read as it answers a load_artifact that names no layer.
	// A read that names a layer is answered by that layer's copy.
	if layerID == "" {
		if rec := s.overlayMatch(id); rec != nil {
			return overlayResource(rec, args.URI)
		}
	}
	loadArgs := map[string]any{"id": id}
	if layerID != "" {
		loadArgs["layer"] = layerID
	}
	// The scope of the credential this request sends keys the §6.5
	// comparison below. No validator is sent, so the answer is never a 304.
	body, _, _, scope, err := s.fetchJSONConditional("/v1/load_artifact", loadArgs, "")
	if err != nil {
		return resourceFetchFailure(err)
	}
	resp, err := parseLoadArtifact(body)
	if err != nil {
		return servedRecordFailure(err, id)
	}
	if resp.ID == "" {
		return errorResult("registry.not_found: " + id)
	}
	// §5.0: the mirror is a read-only mirror of load_artifact, so it returns
	// no text load_artifact would refuse. The refreshers are the ones the
	// live load_artifact path passes, built from the same arguments.
	if err := s.verifyServedArtifact(&resp, deliverOpts{
		refresh:         s.largeResourceRefresher(loadArgs),
		manifestRefresh: s.manifestBodyRefresher(loadArgs),
		request:         &attest.Request{ID: id, Layer: layerID},
	}); err != nil {
		return verifyFailureResult(err, id)
	}
	// §5: load_artifact refuses an mcp-server artifact, so the mirror returns
	// no text for one either, with the error a missing ID returns. The type is
	// read after the verification, which binds it to the served record.
	if hiddenFromBridge(resp.Type) {
		return bridgeNotFound(id)
	}
	// §6.5: the mirror always requests `latest`, so its answer is compared
	// like a fresh load_artifact answer. A pass records the session reference
	// the registry's pin implies and never advances the revision mark.
	session := s.effectiveSessionID(loadArgs)
	rev, env := s.checkFreshness(resp, scope.mark, session)
	if env != nil {
		return env
	}
	s.resolutions.NoteSession(s.markKey(scope.mark, copyRefOf(resp), resp.ID), session, rev)
	// §5.0: the frontmatter member is the whole ARTIFACT.md, body included,
	// so the text is that document, or the SKILL.md of a skill, once.
	result := resourceContents(args.URI, resourceDocument(resp.Type, resp.Frontmatter, resp.SkillRaw))
	// §4.7.11: a read delivered under warn carries its warnings, and every
	// read carries the notices of the process.
	if len(resp.attestationWarnings) > 0 {
		result["attestation_warning"] = strings.Join(resp.attestationWarnings, "; ")
	}
	return result
}

// resourceContents is the result of a resources/read request that returns
// text for uri.
func resourceContents(uri, text string) map[string]any {
	return map[string]any{
		"contents": []map[string]any{
			{
				"uri":      uri,
				"mimeType": resourceMimeType,
				"text":     text,
			},
		},
	}
}

// overlayResource answers a bare resources/read from the workspace overlay
// record of the ID. It performs none of load_artifact's effects, as a
// registry-served read performs none: it writes no audit event and
// materializes nothing. An overlay mcp-server artifact is refused as
// load_artifact refuses it, with the error a missing ID returns.
//
// Spec: §5.0, §5, §6.4 (Collisions with registry-side artifacts)
func overlayResource(rec *filesystem.ArtifactRecord, uri string) map[string]any {
	if rec.Artifact != nil && hiddenFromBridge(string(rec.Artifact.Type)) {
		return bridgeNotFound(rec.ID)
	}
	typ := ""
	if rec.Artifact != nil {
		typ = string(rec.Artifact.Type)
	}
	return resourceContents(uri, resourceDocument(typ, string(rec.ArtifactBytes), string(rec.SkillBytes)))
}

// resourceDocument is the text of a resources/read result: the artifact's
// file, which is the SKILL.md of a skill and the ARTIFACT.md of every other
// type. A skill's ARTIFACT.md carries only Podium frontmatter and is absent
// from a skill package that has none, so the SKILL.md is the file that holds
// the skill. A skill with no SKILL.md bytes falls back to its ARTIFACT.md.
//
// Spec: §5.0, §4.3.4
func resourceDocument(typ, artifactDoc, skillDoc string) string {
	if typ == string(manifest.TypeSkill) && skillDoc != "" {
		return skillDoc
	}
	return artifactDoc
}

// artifactFromResourceURI strips the podium artifact-resource scheme and
// returns the canonical artifact ID and the raw layer ID a §4.2 layer
// qualifier names, empty for the serving copy. It reports false for any URI
// that does not carry the prefix, whose ID portion is empty, or whose text
// after the ID is not one canonical layer qualifier.
//
// Spec: §5.0, §4.2 (Layer-qualified references)
func artifactFromResourceURI(uri string) (id, layerID string, ok bool) {
	if !strings.HasPrefix(uri, resourceURIPrefix) {
		return "", "", false
	}
	rest := strings.TrimPrefix(uri, resourceURIPrefix)
	if !strings.Contains(rest, "@") {
		return rest, "", rest != ""
	}
	ref, err := version.ParseReference(rest)
	if err != nil || ref.Pin != "" || ref.Layer == "" {
		return "", "", false
	}
	return ref.ID, ref.Layer, true
}

// resourceFetchFailure is the error result of a registry request a resource
// method sent: the registry's §6.10 envelope when it answered, and
// network.registry_unreachable when it could not be reached. The resource
// mirror keeps no offline fallback, so an unreachable registry is a failure
// under every cache mode.
//
// Spec: §6.1.1 (Resource requests), §6.9
func resourceFetchFailure(err error) map[string]any {
	if r := cryptoRefusalResult(err); r != nil {
		return r
	}
	if isRegistryUnreachable(err) {
		return errorResult("network.registry_unreachable: " + err.Error())
	}
	return errorResultFrom(err)
}

// credentialError is a failure to obtain the caller's credential before a
// registry request is sent, such as a device-code flow the identity
// provider refuses. The registry was never contacted, so the failure is no
// unreachable registry, and the §6.5 cache does not answer the call in its
// place. The meta-tools and the resource methods report it through
// credentialFailure.
type credentialError struct {
	err error
}

func (e *credentialError) Error() string { return e.err.Error() }
func (e *credentialError) Unwrap() error { return e.err }

// credentialFailure is the error result of a meta-tool call or a resource
// request whose credential could not be obtained. It carries auth.token_expired, the code
// of the §6.9 oauth-device-code row: the cached token could not be used or
// refreshed and the interactive reauthentication did not complete, so the
// remedy is a new sign-in, which the hint names.
//
// Spec: §6.1.1 (Resource requests), §6.9, §6.10 (auth.token_expired)
func credentialFailure(err *credentialError) map[string]any {
	return errorEnvelope("auth.token_expired", err.Error(), nil, false,
		"Complete the device-code sign-in that the MCP server starts on the next request. If the identity provider keeps refusing it, check PODIUM_OAUTH_AUTHORIZATION_ENDPOINT, the OAuth client ID, and the audience.")
}

// The JSON-RPC error codes of a failed resource request.
//
// Spec: §6.1.1 (Resource requests)
const (
	// rpcResourceNotFound is the MCP code for a resource that is not found.
	rpcResourceNotFound = -32002
	// rpcInvalidParams is the JSON-RPC code for invalid parameters.
	rpcInvalidParams = -32602
	// rpcInternalError is the JSON-RPC code for an internal error.
	rpcInternalError = -32603
)

// resourceResponse splits the outcome of a resource method into the
// JSON-RPC result and error. A resource result has no member that marks a
// failure, so an error result becomes a JSON-RPC error: its code follows the
// envelope's code, its message is the envelope's message rendered by the
// §7.2.3 client rules, and its data is the §6.10 envelope, which keeps the
// attestation_warning member an error result carries. A failure with no
// §6.10 code is an internal error with its rendered text as the message.
//
// Spec: §6.1.1 (Resource requests), §7.2.3
func resourceResponse(result any) (any, *rpcError) {
	if !isErrorResult(result) {
		return result, nil
	}
	m := result.(map[string]any)
	code, _ := m["code"].(string)
	if code == "" {
		text, _ := m["error"].(string)
		message := clientfloor.Render(text)
		if message == "" {
			message = "the resource request failed"
		}
		e := &rpcError{Code: rpcInternalError, Message: message}
		if w, ok := m["attestation_warning"]; ok {
			e.Data = map[string]any{"attestation_warning": w}
		}
		return nil, e
	}
	data := make(map[string]any, len(m))
	for k, v := range m {
		if k != "error" {
			data[k] = v
		}
	}
	// §6.1.1: the message reaches the host's display, so it is rendered as a
	// client renders a refusal message whatever the code.
	raw, _ := m["message"].(string)
	message := clientfloor.Render(raw)
	if message == "" {
		message = code
	}
	return nil, &rpcError{Code: resourceErrorCode(code), Message: message, Data: data}
}

// resourceErrorCode maps a §6.10 code to the JSON-RPC code of a failed
// resource request.
//
// Spec: §6.1.1 (Resource requests)
func resourceErrorCode(code string) int {
	switch code {
	case "registry.not_found":
		return rpcResourceNotFound
	case "registry.invalid_argument":
		return rpcInvalidParams
	}
	return rpcInternalError
}
