package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"unicode/utf8"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/version"
)

// BatchLoadCap is the §7.6.2 hard cap on batch size. Larger
// requests fail with registry.invalid_argument.
const BatchLoadCap = 50

// BatchLoadRequest is the §7.6.2 request body of POST
// /v1/artifacts:batchLoad. The request selects no harness: the
// registry runs no harness adapter (§2.2). Like the other JSON
// handlers, the decoder ignores keys outside this struct, so a body
// from an older SDK that still sends `harness` loads normally.
//
// Spec: §7.6.2
type BatchLoadRequest struct {
	IDs         []string          `json:"ids"`
	SessionID   string            `json:"session_id,omitempty"`
	VersionPins map[string]string `json:"version_pins,omitempty"`
	// LayerPins maps an ID to the raw ID of the layer whose copy its entry
	// loads (§4.6 Layer-qualified reads). An ID it does not name, and an ID
	// it maps to the empty string, load the copy of the caller's serving
	// layer.
	LayerPins map[string]string `json:"layer_pins,omitempty"`
	// DeliveryRecord selects the delivery record version of every entry: the
	// number 3 selects version 3, and every other value, an absent member
	// included, selects version 2 without refusing the request. It is kept
	// raw so that a value of another JSON type selects version 2 rather than
	// failing the decode.
	DeliveryRecord json.RawMessage `json:"delivery_record,omitempty"`
}

// decodeBatchLoadRequest decodes the first JSON value of body as a batch
// request. encoding/json matches struct members without regard to case, so
// delivery_record is then read again by its exact name: a member spelled
// another way, such as DELIVERY_RECORD, names no version, and the request
// receives version 2.
//
// Spec: §7.6.2 (Wire format), §7.2 (Delivery record version)
func decodeBatchLoadRequest(body io.Reader) (BatchLoadRequest, error) {
	var raw json.RawMessage
	if err := json.NewDecoder(body).Decode(&raw); err != nil {
		return BatchLoadRequest{}, err
	}
	var req BatchLoadRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return BatchLoadRequest{}, err
	}
	// A value that decoded into the struct is an object or null, both of
	// which decode into the map, so the error is discarded.
	var members map[string]json.RawMessage
	_ = json.Unmarshal(raw, &members)
	req.DeliveryRecord = members["delivery_record"]
	return req, nil
}

// bodyRecordVersion returns the delivery record version a batch request
// selects with its delivery_record member, which names the highest version
// the client implements: version 3 for a number whose value is an integer
// from 3 to version.DeliveryRecordMax, and version 2 for every other value,
// an absent member included.
//
// Spec: §7.2 (Delivery record version), §7.6.2
func bodyRecordVersion(raw json.RawMessage) int {
	var n float64
	if json.Unmarshal(raw, &n) != nil {
		return version.DeliveryRecordV2
	}
	return version.RequestedRecordVersionNumber(n)
}

// batchItem is what one entry of a batch request asks for beyond its ID.
type batchItem struct {
	version       string
	layer         string
	sessionID     string
	recordVersion int
}

// BatchLoadEnvelope is one per-item response. Status is "ok" or
// "error"; on error the Error field carries the §6.10 envelope. An "ok"
// entry carries every §4.7.10 record field the single-load response serves,
// including sensitivity, so a client rebuilds the delivery record from the
// entry alone.
type BatchLoadEnvelope struct {
	ID          string `json:"id"`
	Status      string `json:"status"`
	Type        string `json:"type,omitempty"`
	Version     string `json:"version,omitempty"`
	ContentHash string `json:"content_hash,omitempty"`
	// ContentDigest is the §4.7.10 content digest of an ok entry that
	// carries a version 3 record, absent on one that carries version 2.
	//
	// Spec: §7.6.2 (Delivery record)
	ContentDigest string `json:"content_digest,omitempty"`
	Sensitivity   string `json:"sensitivity,omitempty"` // Spec: §4.7.10, §7.6.2
	ManifestBody  string `json:"manifest_body,omitempty"`
	Frontmatter   string `json:"frontmatter,omitempty"`
	// SkillRaw is the verbatim SKILL.md for a type: skill artifact (§4.3.4),
	// delivered so the SDK materializes the authored skill file byte-for-byte
	// rather than reconstructing it from frontmatter plus body. Empty for
	// non-skills.
	SkillRaw string `json:"skill_raw,omitempty"`
	// Resources carries every bundled resource as a §7.6.2 reference. A
	// resource the registry holds inline on the manifest record travels
	// inline, whatever its size and whether or not an object store is
	// configured. Every other resource travels as a presigned_url the SDK
	// fetches concurrently afterward, per the §7.6.2 wire example
	// {path, presigned_url, content_hash}.
	Resources []BatchResource `json:"resources,omitempty"`
	// Layer names the serving layer of an ok entry, whichever record version
	// it carries, and is absent when the served row records no layer. A
	// version 3 record frames it.
	//
	// Spec: §7.6.2 (Delivery record)
	Layer string `json:"layer,omitempty"`
	// Overrides lists the layers below the serving layer in the caller's
	// resolution order that hold a copy of the ID, highest first. It is
	// absent when no layer is overridden and on an entry that layer_pins
	// names a layer for.
	//
	// Spec: §7.6.2 (Delivery record), §7.2 (Other response members)
	Overrides []string `json:"overrides,omitempty"`
	// DeliveryRecord is 3 on an ok entry that carries a version 3 record and
	// absent on one that carries version 2 (§7.2 Delivery record version).
	DeliveryRecord     int    `json:"delivery_record,omitempty"`
	Deprecated         bool   `json:"deprecated,omitempty"`
	ReplacedBy         string `json:"replaced_by,omitempty"`
	DeprecationWarning string `json:"deprecation_warning,omitempty"`
	// DeliveryHash and DeliverySignature are the §4.7.10 attestation of the
	// record this envelope delivers, composed and signed by the same code as
	// the single-load response, so both paths serve one digest per artifact.
	DeliveryHash      string `json:"delivery_hash,omitempty"`
	DeliverySignature string `json:"delivery_signature,omitempty"`
	// ArtifactRevision is the §4.7.10 ingest time of the served version,
	// framed into DeliveryHash. An error entry carries no record and omits it.
	ArtifactRevision string `json:"artifact_revision,omitempty"`
	// Attestations and AttestationOutcome are the §7.2 attestation members,
	// which an ok entry carries as the single-load response does (§7.6.2).
	Attestations       []core.AttestationReference `json:"attestations,omitempty"`
	AttestationOutcome *core.ServedOutcome         `json:"attestation_outcome,omitempty"`
	Error              *ErrorResponse              `json:"error,omitempty"`
}

// BatchResource is one §7.6.2 bundled-resource reference in a batch
// envelope. A resource the registry holds inline on the manifest record
// travels in Inline (base64-encoded, with InlineBase64 set, when the payload
// is not valid UTF-8), including when a copy of it also exists in object
// storage. Every other resource travels as a presigned_url naming the object
// the §13.4 stored-row admission read.
type BatchResource struct {
	Path         string `json:"path"`
	PresignedURL string `json:"presigned_url,omitempty"`
	ContentHash  string `json:"content_hash"`
	// ContentDigest is the §4.7.10 resource content digest of the body, on a
	// reference of an entry that carries a version 3 record and absent on
	// one of an entry that carries version 2 (§7.6.2 Delivery record).
	ContentDigest string `json:"content_digest,omitempty"`
	Inline        string `json:"inline,omitempty"`
	InlineBase64  bool   `json:"inline_base64,omitempty"`
}

// handleBatchLoad answers POST /v1/artifacts:batchLoad per
// §7.6.2. Partial failure is the rule: items the caller cannot
// see come back as status=error with the §6.10 envelope; the
// batch HTTP status stays 200. Each item of a valid request is
// charged against the tenant's §4.7.8 materialization rate before
// any item loads. The items admitPrefix refuses come back as
// per-item quota.materialize_rate_exceeded errors, and a request
// rejected as a whole charges nothing.
//
// Spec: §7.6.2, §4.7.8
func (s *Server) handleBatchLoad(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "registry.invalid_argument",
			"method not allowed: "+r.Method)
		return
	}
	body, ok := readBody(w, r, s.maxBody)
	if !ok {
		return
	}
	req, err := decodeBatchLoadRequest(bytes.NewReader(body))
	if err != nil {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", err.Error())
		return
	}
	if len(req.IDs) == 0 {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument",
			"ids is required and must be non-empty")
		return
	}
	if len(req.IDs) > BatchLoadCap {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument",
			"ids exceeds the batch cap of 50")
		return
	}
	if overLongID(req.IDs) {
		writeErrorDetails(w, http.StatusBadRequest, "registry.invalid_argument",
			"ids lists an ID longer than the canonical ID limit of 1024 characters",
			map[string]any{"constraint": layer.IDLengthConstraint})
		return
	}
	if msg := strayPinKey(req); msg != "" {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", msg)
		return
	}
	// Spec: §4.7.6 — an over-long session_id refuses the whole request.
	if err := core.CheckSessionID(req.SessionID); err != nil {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", err.Error())
		return
	}
	id := s.identity(r)
	recordVersion := s.servedRecordVersion(bodyRecordVersion(req.DeliveryRecord))
	admitted := admitPrefix(len(req.IDs), func() bool { return s.allowMaterialize(r.Context()) })
	out := make([]BatchLoadEnvelope, 0, len(req.IDs))
	for i, artifactID := range req.IDs {
		if i >= admitted {
			out = append(out, BatchLoadEnvelope{ID: artifactID, Status: "error", Error: materializeQuotaEnvelope()})
			continue
		}
		out = append(out, s.loadOneForBatch(r.Context(), id, artifactID, batchItem{
			version:       req.VersionPins[artifactID],
			layer:         req.LayerPins[artifactID],
			sessionID:     req.SessionID,
			recordVersion: recordVersion,
		}))
	}
	writeJSON(w, http.StatusOK, out)
}

// overLongID reports whether ids lists an ID longer than the §4.2 length
// limit. No artifact that ingest admits has such an ID, so the request is
// refused as a whole, and the refusal holds no part of the ID.
//
// Spec: §4.2 (Length of canonical IDs), §7.6.2 (Wire format)
func overLongID(ids []string) bool {
	return slices.ContainsFunc(ids, manifest.IDTooLong)
}

// strayPinKey returns the refusal message of a request whose layer_pins or
// version_pins holds a key that ids does not list, naming the member and the
// key, and "" when every key names a requested ID. Such a key is most often a
// mistyped ID, and ignoring it would load another copy or version than the
// caller meant. layer_pins is checked first, and the keys of each member in
// byte order, so the message names the same key on every run.
//
// Spec: §7.6.2 (Wire format)
func strayPinKey(req BatchLoadRequest) string {
	requested := make(map[string]bool, len(req.IDs))
	for _, id := range req.IDs {
		requested[id] = true
	}
	for _, m := range []struct {
		member string
		pins   map[string]string
	}{{"layer_pins", req.LayerPins}, {"version_pins", req.VersionPins}} {
		keys := make([]string, 0, len(m.pins))
		for k := range m.pins {
			if !requested[k] {
				keys = append(keys, k)
			}
		}
		if len(keys) == 0 {
			continue
		}
		sort.Strings(keys)
		return fmt.Sprintf("%s key %q names no ID that ids lists", m.member, keys[0])
	}
	return ""
}

// admitPrefix charges n items in request order through allow and returns how
// many were admitted. Admission is a prefix: the first refusal ends charging,
// so allow is never called after it returns false, and that item and every
// later one are refused. Stopping at the first refusal keeps a token that
// refills mid-batch from admitting a later item after an earlier one was
// refused. n == 0 makes no call.
//
// The handler charges every item before it loads the first one, whatever each
// item's outcome turns out to be, so a visibility.denied item still costs a
// token and no charge is refunded. Charging ahead of the loads is safe because
// core.LoadArtifact draws no tokens, so the admitted count does not depend on
// the loads.
//
// Spec: §7.6.2, §4.7.8
func admitPrefix(n int, allow func() bool) int {
	for i := 0; i < n; i++ {
		if !allow() {
			return i
		}
	}
	return n
}

// loadOneForBatch loads one batch entry. An entry whose ID has a layer_pins
// value reads that layer's copy, resolves within it, and neither reuses nor
// records the session's pin; an entry that cannot be loaded answers alike
// whether the layer it names is missing or hidden.
//
// Spec: §7.6.2, §4.6 (Layer-qualified reads)
func (s *Server) loadOneForBatch(ctx context.Context, id layer.Identity, artifactID string, item batchItem) BatchLoadEnvelope {
	res, err := s.core.LoadArtifact(ctx, id, artifactID, core.LoadArtifactOptions{
		Version:   item.version,
		Layer:     item.layer,
		SessionID: item.sessionID,
	})
	if err != nil {
		return BatchLoadEnvelope{
			ID:     artifactID,
			Status: "error",
			Error:  batchLoadError(ctx, artifactID, err),
		}
	}
	env := BatchLoadEnvelope{
		ID:                 res.ID,
		Status:             "ok",
		Type:               res.Type,
		Version:            res.Version,
		ContentHash:        res.ContentHash,
		Sensitivity:        res.Sensitivity,
		ManifestBody:       res.ManifestBody,
		Frontmatter:        string(res.Frontmatter),
		SkillRaw:           string(res.SkillRaw),
		Layer:              res.Layer,
		Overrides:          res.Overrides,
		Deprecated:         res.Deprecated,
		ReplacedBy:         res.ReplacedBy,
		DeprecationWarning: res.DeprecationWarning,
		ArtifactRevision:   res.ArtifactRevision,
		Attestations:       res.Attestations,
		AttestationOutcome: res.AttestationOutcome,
	}
	if version.FramesLayer(item.recordVersion) {
		env.DeliveryRecord = item.recordVersion
	}
	// Spec: §7.6.2 (Delivery record) — only a version 3 entry serves the
	// digests its record frames.
	contentDigest, resourceDigests := servedDigests(res, item.recordVersion)
	env.ContentDigest = contentDigest
	// Spec: §4.7.10 — the batch entry carries the attestation the single-load
	// response carries for the same admitted result.
	deliveryHash, deliverySig, err := s.attestDelivery(ctx, res, item.recordVersion)
	if err != nil {
		return BatchLoadEnvelope{
			ID:     artifactID,
			Status: "error",
			Error:  errorEnvelopeFor(ctx, artifactID, err),
		}
	}
	env.DeliveryHash, env.DeliverySignature = deliveryHash, deliverySig
	// Spec: §7.6.2, §13.4 — a resource the admitted row holds inline travels
	// inline from the bytes admission hashed, and is never presigned, because
	// admission read no object under its key. Every other resource travels as
	// a presigned link to the object admission read.
	for _, ref := range res.Resources {
		br, err := s.batchResource(ctx, ref)
		if err != nil {
			return BatchLoadEnvelope{
				ID:     artifactID,
				Status: "error",
				Error:  errorEnvelopeFor(ctx, artifactID, err),
			}
		}
		br.ContentDigest = resourceDigests[ref.Path]
		env.Resources = append(env.Resources, br)
	}
	return env
}

// batchResource builds one admitted ref's §7.6.2 reference. A server with no
// object store answers an object-held ref with an error rather than serving
// bytes.
func (s *Server) batchResource(ctx context.Context, ref store.ResourceRef) (BatchResource, error) {
	br := BatchResource{Path: ref.Path, ContentHash: ref.ContentHash}
	if ref.Inline == nil {
		link, err := s.presignResource(ctx, ref)
		if err != nil {
			return BatchResource{}, err
		}
		br.PresignedURL = link.URL
		return br, nil
	}
	// §4.1/§7.2: a binary resource is base64-encoded so encoding/json does
	// not replace its non-UTF-8 bytes with U+FFFD.
	if utf8.Valid(ref.Inline) {
		br.Inline = string(ref.Inline)
	} else {
		br.Inline = base64.StdEncoding.EncodeToString(ref.Inline)
		br.InlineBase64 = true
	}
	return br, nil
}

// batchLoadError maps a per-item load failure to the §7.6.2 envelope. A
// not-found or visibility-filtered artifact both surface as
// visibility.denied (the spec's documented per-item code) so the caller
// cannot tell whether the artifact exists in some hidden layer; §7.6.2
// forbids that existence leak. Other errors pass through errorEnvelopeFor.
// spec: §7.6.2.
func batchLoadError(ctx context.Context, artifactID string, err error) *ErrorResponse {
	if errors.Is(err, core.ErrNotFound) {
		e := &ErrorResponse{Code: "visibility.denied", Message: "artifact not visible to caller"}
		enrichEnvelope(e)
		return e
	}
	return errorEnvelopeFor(ctx, artifactID, err)
}

// errorEnvelopeFor maps a core error to the §6.10 envelope of the bulk-load
// item artifactID. The retryable flag and suggested_action are assigned by
// enrichEnvelope from the per-code registry so per-item batch errors carry
// the same envelope fields as the top-level writeError path. A failure inside
// the registry carries its code's fixed message and the trace ID of the
// bulk-load request, and the error itself goes to the log.
//
// Spec: §6.10 (Internal failures), §7.6.2
func errorEnvelopeFor(ctx context.Context, artifactID string, err error) *ErrorResponse {
	var e *ErrorResponse
	switch {
	case errors.Is(err, core.ErrNotFound):
		e = &ErrorResponse{Code: "registry.not_found", Message: err.Error()}
	case errors.Is(err, core.ErrUnavailable):
		return itemFailure(ctx, artifactID, "registry.unavailable", err)
	case errors.Is(err, core.ErrInvalidArgument):
		e = &ErrorResponse{Code: "registry.invalid_argument", Message: err.Error()}
	case errors.Is(err, core.ErrContentHashMismatch),
		errors.Is(err, core.ErrStoredSignatureMissing),
		errors.Is(err, core.ErrStoredSignatureInvalid):
		return itemFailure(ctx, artifactID, admissionCode(err), err)
	default:
		return itemFailure(ctx, artifactID, "registry.unknown", err)
	}
	enrichEnvelope(e)
	return e
}
