package sync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/lennylabs/podium/internal/buildinfo"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/objectstore"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/version"
)

// defaultServerTimeout bounds every server-source HTTP request so a sync
// against an unresponsive registry fails rather than hanging.
const defaultServerTimeout = 30 * time.Second

// serverUnreachableError wraps a transport-level failure reaching a
// server-source registry (dial, DNS, timeout, connection reset), distinct from
// a structured >=400 response which means the registry answered and refused.
// It drives the §7.4 offline-first degraded-network behavior in Run: an
// unreachable server in offline-first mode is tolerated, while a structured
// rejection still fails the sync.
type serverUnreachableError struct{ err error }

func (e *serverUnreachableError) Error() string { return e.err.Error() }
func (e *serverUnreachableError) Unwrap() error { return e.err }

// syncManifestResponse is the GET /v1/sync/manifest body: the caller's
// effective view as a flat artifact list (§7.5 server-source enumeration).
type syncManifestResponse struct {
	Artifacts []manifestEntry `json:"artifacts"`
}

// manifestEntry is one entry of the sync manifest: the serving copy of an
// ID, with its layer and the overridden layers (§4.6 Same-ID copies).
type manifestEntry struct {
	ID        string   `json:"id"`
	Type      string   `json:"type"`
	Version   string   `json:"version"`
	Layer     string   `json:"layer"`
	Overrides []string `json:"overrides"`
}

// errorEnvelope is the §6.10 structured error a registry returns on a
// non-2xx response.
type errorEnvelope struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// RegistryError is a §6.10 error envelope a registry answered a
// control-plane request with. Its text is "<code>: <message>", which the
// callers report as before.
type RegistryError struct {
	Code    string
	Message string
}

// Error renders the code and the message.
func (e *RegistryError) Error() string { return e.Code + ": " + e.Message }

// codeNotFound is the §6.10 code of a layer-qualified load whose layer holds
// no copy of the ID that the caller can see (§4.6 Layer-qualified reads).
const codeNotFound = "registry.not_found"

// ClientHeaderValue is the §7.2.2 value podium sync sends on control-plane
// requests. An empty adapterID (a marketplace render) omits harness. It is
// exported for the one podium sync request pkg/sync does not send: the
// podium sync --preview scope preview, which cmd/podium sends.
//
// Spec: §7.2.2
func ClientHeaderValue(adapterID string) string {
	return audit.CallerClient{Name: audit.ClientNameCLI, Version: buildinfo.Version, Harness: adapterID, Purpose: audit.PurposeSync}.Header()
}

// fetchServerRecords reads the caller's effective view from a server-source
// registry (§7.5) and returns adapter-ready records. It mirrors the MCP
// server's server-source delivery (§2.2): the served frontmatter becomes
// ARTIFACT.md, a skill's body is appended for SKILL.md, and bundled
// resources are decoded inline or fetched from their §7.2 presigned URLs.
// Every record passes check before it is returned. An entry whose ID breaks
// the §4.7.11 well-formed rule is not requested, and a record that breaks
// the well-formed rule or the request binding is returned refused, so a run
// that selects it skips it; every other failure of a load fails the call.
// Each other record carries the attestation check that a run applies when
// it selects the record.
//
// Spec: §4.7.10, §4.7.11 (Well-formed requests and records, Request
// binding), §7.5
func fetchServerRecords(ctx context.Context, opts Options, check *sign.DeliveryCheck, requireV3 bool, att *Attestation) ([]materialRecord, error) {
	client := opts.HTTPClient
	if client == nil {
		client = defaultClient(defaultServerTimeout)
	}
	base := strings.TrimRight(opts.RegistryPath, "/")
	clientHeader := ClientHeaderValue(opts.AdapterID)

	var list syncManifestResponse
	if err := httpGetJSON(ctx, client, base+"/v1/sync/manifest", opts.Token, clientHeader, &list); err != nil {
		return nil, fmt.Errorf("sync manifest: %w", err)
	}

	f := serverFetcher{client: client, base: base, token: opts.Token, clientHeader: clientHeader, check: check, requireV3: requireV3}
	f.attest = att.Checker(attest.HTTPBundleSource{BaseURL: base, Client: client, MaxBytes: att.Limits.MaxBytes,
		Prepare: func(r *http.Request) { setControlHeaders(r, opts.Token, clientHeader) }})
	plan := newLayerPlan(opts.Scope, opts.toggleLayers)
	out := make([]materialRecord, 0, len(list.Artifacts))
	for _, entry := range list.Artifacts {
		// Spec: §4.7.11 — an ID that breaks the well-formed rule is refused
		// before it is requested.
		if err := attest.CheckRequestedID(entry.ID); err != nil {
			out = append(out, materialRecord{ID: entry.ID, LayerID: entry.Layer, refusal: err})
			continue
		}
		rec, err := f.fetchEntry(ctx, entry, plan)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	refuseRepeatedIDs(out)
	// Spec: §7.5 (Record version floor) — decided once every load of the
	// materialization has completed and before anything is written.
	if err := checkRecordVersions(out, opts.recordFloor); err != nil {
		return nil, err
	}
	return out, nil
}

// inMaterializationMessage is the message of the §7.5 refusal of a version 2
// record that a version 3 or version 4 record of the same materialization
// decides (§6.10).
const inMaterializationMessage = "the registry served version 3 to other requests of this materialization, so a party on the network path may have removed the request header from some requests"

// floorMessage is the message of the §7.5 refusal of a record below the
// record version floor the target's lock records (§6.10).
func floorMessage(floor int) string {
	return fmt.Sprintf("the target's lock records a version %d record floor (delivery_record: %d), so a party on the network path may have removed the request header or the registry was restored to a release before 0.8.0; after a deliberate change, remove the top-level delivery_record member from the target's lock", floor, floor)
}

// checkRecordVersions refuses the records of one materialization of a target
// that the §7.5 rules refuse: every record of a version below the floor the
// target's previous lock records, and, when the lock records no floor, every
// version 2 record once the materialization also loaded a version 3 or
// version 4 record from the source, whichever arrived first. A refusal fails
// the target, so the error names the first such record in load order.
//
// Spec: §7.5 (Record version floor), §6.10 (materialize.request_mismatch)
func checkRecordVersions(records []materialRecord, floor int) error {
	sawV3 := false
	var v2, below *materialRecord
	for i := range records {
		v := records[i].recordVersion
		// A filesystem-source record carries no delivery record (version 0)
		// and is outside both rules.
		if v < version.DeliveryRecordV2 {
			continue
		}
		if version.FramesLayer(v) {
			sawV3 = true
		} else if v2 == nil {
			v2 = &records[i]
		}
		if floor > 0 && v < floor && below == nil {
			below = &records[i]
		}
	}
	switch {
	case below != nil:
		return fmt.Errorf("load_artifact %s: %w", below.ID, attest.NewRecordFloorFailure(below.recordVersion, floor, floorMessage(floor)))
	case floor > 0 || v2 == nil:
		return nil
	case sawV3:
		return fmt.Errorf("load_artifact %s: %w", v2.ID, attest.NewVersion2Failure(inMaterializationMessage))
	}
	return nil
}

// fetchEntry loads the copy of one sync-manifest entry that the run selects:
// the layer a toggles.add entry names, then the one layer of the qualified
// includes that match the ID and hold a copy of it, and otherwise the layer
// the manifest names. A named layer that holds no copy the caller can see
// answers registry.not_found and selects nothing, so the next choice
// applies. Two qualified includes that both select a copy of the ID refuse
// the run with a *ScopeError, which the CLI reports with exit status 2.
//
// Spec: §7.5, §7.5.1 (Layer-qualified includes), §7.5.5
func (f serverFetcher) fetchEntry(ctx context.Context, entry manifestEntry, plan layerPlan) (materialRecord, error) {
	if layerID := plan.toggleLayer(entry.ID); layerID != "" {
		rec, found, err := f.fetchNamed(ctx, entry.ID, layerID)
		if err != nil || found {
			return rec, err
		}
	}
	var selected []materialRecord
	for _, layerID := range plan.qualifiedLayers(entry.ID) {
		rec, found, err := f.fetchNamed(ctx, entry.ID, layerID)
		if err != nil {
			return materialRecord{}, err
		}
		if found {
			selected = append(selected, rec)
		}
	}
	switch len(selected) {
	case 0:
	case 1:
		return selected[0], nil
	default:
		return materialRecord{}, &ScopeError{Err: fmt.Errorf("config.invalid: two layer-qualified includes select two layers for %s (%s and %s)",
			entry.ID, selected[0].LayerID, selected[1].LayerID)}
	}
	// Spec: §4.7.10 (Record version negotiation) — the manifest entry's
	// layer is named implicitly; the toggle and qualifier layers above are
	// named explicitly.
	rec, err := f.fetchServerRecord(ctx, entry.ID, entry.Layer, true)
	if err != nil {
		return materialRecord{}, fmt.Errorf("load_artifact %s: %w", entry.ID, err)
	}
	if rec.refusal == nil {
		rec.Overrides = entry.Overrides
	}
	return rec, nil
}

// fetchNamed loads the copy of id that a qualifier or a toggle names. found
// is false when the registry answers registry.not_found, which a
// layer-qualified load answers when the layer holds no copy of the ID that
// the caller can see (§4.6 Layer-qualified reads). The binding requires the
// record's layer to be layerID, which the scope filter and the toggles match
// it by.
func (f serverFetcher) fetchNamed(ctx context.Context, id, layerID string) (rec materialRecord, found bool, err error) {
	rec, err = f.fetchServerRecord(ctx, id, layerID, false)
	var re *RegistryError
	if errors.As(err, &re) && re.Code == codeNotFound {
		return materialRecord{}, false, nil
	}
	if err != nil {
		return materialRecord{}, false, fmt.Errorf("load_artifact %s: %w", version.Reference{ID: id, Layer: layerID}, err)
	}
	return rec, true, nil
}

// refuseRepeatedIDs refuses every record of an ID that the sync manifest
// lists more than once. An effective view lists each ID once, so a repeat
// is a registry assertion no record can answer; refusing every copy keeps
// one copy from passing the check while another is written or rendered.
//
// Spec: §7.5 (Author attestation)
func refuseRepeatedIDs(records []materialRecord) {
	seen := make(map[string]int, len(records))
	for _, rec := range records {
		seen[rec.ID]++
	}
	for i := range records {
		if seen[records[i].ID] > 1 {
			records[i].refusal = attest.NewFailure(attest.CodeRequestMismatch, attest.ConstraintDuplicateID,
				"the sync manifest lists the ID more than once")
			records[i].check = nil
		}
	}
}

// serverFetcher holds what every load_artifact request of one server-source
// load shares: the client, the registry base URL, the caller credential, the
// §7.2.2 X-Podium-Client value, and the resolved delivery check.
type serverFetcher struct {
	client       *http.Client
	base         string
	token        string
	clientHeader string
	check        *sign.DeliveryCheck
	// requireV3 is the §4.7.10 layer verification setting of the sync.
	requireV3 bool
	// attest runs the §4.7.11 attestation check of a loaded record, with
	// bundles from the registry's bundle endpoint.
	attest *attest.Checker
}

// fetchServerRecord loads one artifact over HTTP, verifies it by the §4.7.10
// procedure, and assembles its record. The request names layerID when it is
// non-empty and asks for a version 3 delivery record. A layer named
// explicitly requires a version 3 record of that layer. A layer named
// implicitly, the layer of a sync-manifest entry, accepts a version 2 record
// under the layer member check, and requires a version 3 record to frame
// that layer. The body is read only through version.ParseLoadResponse and
// its exact-name member maps, so sync refuses exactly the bodies the MCP
// server and the SDKs refuse.
//
// Spec: §4.7.10, §4.7.11 (Request binding), §6.6 step 2, §7.5
func (f serverFetcher) fetchServerRecord(ctx context.Context, id, layerID string, implicit bool) (materialRecord, error) {
	body, err := httpGetBody(ctx, f.client, loadURL(f.base, id, layerID), f.token, f.clientHeader, recordVersionHeader)
	if err != nil {
		return materialRecord{}, err
	}
	served, err := version.ParseLoadResponse(body)
	if err != nil {
		return materialRecord{}, servedRecordError(err)
	}
	request := attest.Request{ID: id, Layer: layerID, RequireLayerVerification: f.requireV3, ImplicitLayer: implicit}
	requested := layerID
	if layerID, err = recordLayer(served, layerID); err != nil {
		return materialRecord{}, err
	}
	if err := f.restoreManifestDocument(ctx, &served); err != nil {
		return materialRecord{}, err
	}
	resources, err := f.fetchLargeResources(ctx, served)
	if err != nil {
		return materialRecord{}, err
	}
	if err := f.check.Verify(ctx, served.Record, served.Hash, served.Signature); err != nil {
		return materialRecord{}, err
	}
	// Spec: §4.7.11 — after §4.7.10 step 7 the record answers the request
	// for id, or it is refused and nothing of it is read.
	recordVersion := served.Record.RecordVersion
	if err := bindServed(request, served.Record); err != nil {
		// A refused record lists under the layer the request named, which
		// the scope filter and the toggles select it by, so the refusal is
		// reported for the include or toggle that asked for it; a version 2
		// record would otherwise list under its unattested layer member.
		listed := layerID
		if requested != "" {
			listed = requested
		}
		return materialRecord{ID: id, LayerID: listed, refusal: err, recordVersion: recordVersion}, nil
	}
	if implicit && !version.FramesLayer(recordVersion) {
		// Spec: §7.5 (Layer member check) — the layer member lies outside
		// the record; a present member that names another layer than the
		// manifest entry, an empty string included, is refused, and the
		// lock records the entry's layer.
		member, present := servedLayerMember(served.Members)
		if present && member != requested {
			return materialRecord{ID: id, LayerID: layerID, recordVersion: recordVersion,
				refusal: attest.NewFailure(attest.CodeRequestMismatch, attest.ConstraintLayer,
					fmt.Sprintf("the version 2 response's layer member names %q, not the sync-manifest entry's layer %q", member, requested))}, nil
		}
		layerID = requested
	}
	rec := recordFromServed(served.Record, id, layerID, resources)
	rec.recordVersion = recordVersion
	checker := f.attest
	rec.check = func(ctx context.Context) (attest.Result, error) {
		return checker.Verify(ctx, attest.Delivery{Request: request, Served: served})
	}
	return rec, nil
}

// recordVersionHeader is the §7.2 request header with which every sync load
// names the highest delivery record version this build implements. A
// registry before 0.8.0 ignores it.
var recordVersionHeader = map[string]string{"X-Podium-Delivery-Record": version.DeliveryRecordHeaderValue()}

// loadURL is the §7.2 load request for id, naming layerID in the layer
// parameter when it is non-empty.
func loadURL(base, id, layerID string) string {
	q := url.Values{"id": {id}}
	if layerID != "" {
		q.Set("layer", layerID)
	}
	return base + "/v1/load_artifact?" + q.Encode()
}

// recordLayer returns the layer a record lists under: the layer a version 3
// record frames, which the delivery hash covers; for a version 2 record, the
// layer member outside the record when it is non-empty; and otherwise the
// layer the request named or the manifest listed.
//
// Spec: §4.7.10, §7.5.3
func recordLayer(served version.Served, fallback string) (string, error) {
	if version.FramesLayer(served.Record.RecordVersion) {
		return served.Record.Layer, nil
	}
	layer, err := servedLayer(served.Members)
	if err != nil || layer == "" {
		return fallback, err
	}
	return layer, nil
}

// bindServed applies the §4.7.11 well-formed rule to the resource paths of
// a served record and the request binding of req.
//
// Spec: §4.7.11 (Well-formed requests and records, Request binding)
func bindServed(req attest.Request, rec version.DeliveryRecord) error {
	if err := attest.CheckRecordPaths(rec); err != nil {
		return err
	}
	return attest.BindRequest(req, rec)
}

// servedLayerMember reads the layer member by exact name and reports
// whether it is present. A null is absent, as §4.7.10 step 2 reads every
// member, and an empty string is present. recordLayer has already refused a
// member of another JSON type, so the read here does not fail.
func servedLayerMember(members map[string]json.RawMessage) (string, bool) {
	raw, ok := members["layer"]
	if !ok || string(raw) == "null" {
		return "", false
	}
	layer, _ := servedLayer(members)
	return layer, true
}

// servedLayer reads the layer member by exact name. An absent member or a
// null reads as empty, and a value of another JSON type is refused. layer sits
// outside the delivery record, so a case variant or an earlier repeated
// occurrence of the name is never read (§4.7.10 steps 1 and 2).
func servedLayer(members map[string]json.RawMessage) (string, error) {
	raw, ok := members["layer"]
	if !ok {
		return "", nil
	}
	var layer string
	if err := json.Unmarshal(raw, &layer); err != nil {
		return "", fmt.Errorf("materialize.content_hash_mismatch: layer: %w", err)
	}
	return layer, nil
}

// restoreManifestDocument follows a manifest_body_url, checks the fetched
// document against the link's content hash and, in a version 3 response, its
// content digest (§4.7.10 step 6), and completes
// the record with the document and the body manifest.ManifestBodyOf derives
// from it. A no-op when the document arrived inline.
//
// Spec: §4.7.10, §6.6, §13.12
func (f serverFetcher) restoreManifestDocument(ctx context.Context, served *version.Served) error {
	link := served.ManifestLink
	if link == nil {
		return nil
	}
	doc, err := fetchBytes(ctx, f.client, link.URL, f.token)
	if err != nil {
		return fmt.Errorf("fetch manifest body: %w", err)
	}
	if err := version.CheckLinked(doc, link.ContentHash, link.ContentDigest); err != nil {
		return fmt.Errorf("materialize.content_hash_mismatch: manifest body: %w", err)
	}
	body, err := manifest.ManifestBodyOf(doc)
	if err != nil {
		// ManifestBodyOf returns no error today; the branch keeps a future
		// failure from framing an empty body, and no test can reach it.
		return fmt.Errorf("materialize.content_hash_mismatch: manifest body: %w", err)
	}
	served.PlaceManifestDocument(doc, body)
	return nil
}

// fetchLargeResources returns the inline bodies together with each §7.2
// large resource fetched from its presigned URL and checked against the
// link's content hash and, in a version 3 response, its content digest
// (§4.7.10 step 6), so the materialized package is
// complete on disk. Paths are fetched in sorted order.
func (f serverFetcher) fetchLargeResources(ctx context.Context, served version.Served) (map[string][]byte, error) {
	resources := make(map[string][]byte, len(served.Inline)+len(served.Links))
	for path, body := range served.Inline {
		resources[path] = body
	}
	paths := make([]string, 0, len(served.Links))
	for path := range served.Links {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		link := served.Links[path]
		body, err := fetchBytes(ctx, f.client, link.URL, f.token)
		if err != nil {
			return nil, fmt.Errorf("fetch resource %q: %w", path, err)
		}
		if err := version.CheckLinked(body, link.ContentHash, link.ContentDigest); err != nil {
			return nil, fmt.Errorf("materialize.content_hash_mismatch: large resource %s: %w", path, err)
		}
		resources[path] = body
	}
	return resources, nil
}

// recordFromServed builds the adapter-ready record of a verified delivery
// record.
func recordFromServed(rec version.DeliveryRecord, id, layerID string, resources map[string][]byte) materialRecord {
	out := materialRecord{
		ID:      id,
		LayerID: layerID,
		// ContentHash is the registry's authoritative §6.6 content hash for
		// the resolved (id, version) pair. The lock pins it verbatim so the
		// committed (id, version, content_hash) triple is the registry's
		// system-of-record value rather than a digest recomputed from the
		// served bytes (§14.11).
		ContentHash:   rec.ContentHash,
		ArtifactBytes: []byte(rec.Frontmatter),
		AuthoredBytes: []byte(rec.Frontmatter),
		Resources:     resources,
	}
	// spec: §4.3.4 / §11 — a skill's SKILL.md is delivered verbatim so the
	// materialized file is byte-identical to the filesystem-source consumer.
	// The authored SKILL.md frontmatter (name, description, compatibility,
	// allowed-tools, …) cannot be reconstructed from ARTIFACT.md frontmatter
	// plus body, so the registry ships the original bytes in skill_raw.
	if rec.Type == string(manifest.TypeSkill) {
		out.SkillBytes = []byte(rec.SkillRaw)
	}
	// Resolve the served manifests so the §4.3 target_harnesses gate, the
	// §6.9 guard, and the §7.5.8 listing read the artifact. Spec: §4.3.4,
	// §6.9 — a skill resolves from both manifests, so a metadata-only
	// invocation: user reaches the guard as the adapter reads it, as on a
	// filesystem-source record. A parse failure leaves Artifact nil; the
	// artifact then materializes for every harness (the gate only excludes
	// opt-outs).
	if a, perr := manifest.ResolveArtifact(out.ArtifactBytes, out.SkillBytes); perr == nil {
		// Spec: §7.5, §13.4 — the lock version is the served version member,
		// which the delivery check verified. An ARTIFACT.md overlay may omit
		// version (§4.3.4), so the served document does not state it.
		a.Version = rec.Version
		out.Artifact = a
	}
	return out
}

// httpGetJSON issues a bounded GET through httpGetBody and decodes the JSON
// body into out.
func httpGetJSON(ctx context.Context, client *http.Client, rawURL, token, clientHeader string, out any) error {
	body, err := httpGetBody(ctx, client, rawURL, token, clientHeader, nil)
	if err != nil {
		return err
	}
	return json.Unmarshal(body, out)
}

// httpGetBody issues a bounded GET and returns the body bytes, mapping a
// non-2xx response to the registry's §6.10 error envelope. When token is
// non-empty it is attached as Authorization: Bearer so the registry resolves
// the caller's identity (§6.3.2 / §14.11). When clientHeader is non-empty it
// is sent as X-Podium-Client (§7.2.2). Only control-plane requests come
// through here; fetchBytes follows the links that must not carry it. extra
// holds further request headers, such as the §7.2 delivery record version.
// A §6.10 envelope is returned as a *RegistryError.
func httpGetBody(ctx context.Context, client *http.Client, rawURL, token, clientHeader string, extra map[string]string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	setControlHeaders(req, token, clientHeader)
	for k, v := range extra {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		// A transport-level failure (the registry could not be reached) is the
		// §7.4 degraded-network condition; tag it so Run can apply the cache
		// mode. A non-2xx status below is a structured rejection, not this.
		return nil, &serverUnreachableError{err}
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var env errorEnvelope
		if json.Unmarshal(body, &env) == nil && env.Code != "" {
			return nil, &RegistryError{Code: env.Code, Message: env.Message}
		}
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return body, nil
}

// defaultClient is the client a call builds when its caller passes none.
// It carries the transport of http.DefaultClient, so a hook the process
// installs there reaches these requests too: the podium CLI installs the
// §7.2.3 refusal check that way. A zero timeout sets none, which the event
// stream needs.
//
// Spec: §7.2.3
func defaultClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: http.DefaultClient.Transport}
}

// setControlHeaders attaches the caller credential and the §7.2.2
// X-Podium-Client value of a control-plane request, each when non-empty.
func setControlHeaders(req *http.Request, token, clientHeader string) {
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if clientHeader != "" {
		req.Header.Set(audit.ClientHeader, clientHeader)
	}
}

// fetchBytes downloads a large-resource URL with a bounded read. The §13.11
// authentication mechanism differs by backend, so the caller credential is
// attached selectively:
//
//   - Filesystem backend: the URL is the registry's token-bound
//     /objects/{content_hash} route, which has no embedded signature. The token
//     is attached as Authorization: Bearer so the registry validates it and
//     confirms visibility before serving (the consumer sends the same session
//     token it used for load_artifact).
//   - S3 backend: the URL is presigned with AWS Signature V4 and is
//     self-validating; "consumers do not send credentials when following the
//     URL." An Authorization header alongside the SigV4 query makes S3 reject
//     the request as "multiple authentication types" (HTTP 400), so the token
//     MUST be withheld. objectstore.PresignedSigV4 detects this case by the
//     SigV4 query.
func fetchBytes(ctx context.Context, client *http.Client, rawURL, token string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	if token != "" && !objectstore.PresignedSigV4(rawURL) {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, &serverUnreachableError{err}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 256<<20))
}

// servedRecordError reports a load_artifact body that fails the §4.7.10
// decoding. A record of a version this build does not implement keeps its
// *version.RecordVersionUnsupportedError, whose text leads with
// materialize.record_version_unsupported and carries the upgrade notice; every
// other refusal reports materialize.content_hash_mismatch.
//
// Spec: §4.7.10 (Verification procedure step 2), §6.10
func servedRecordError(err error) error {
	var unsupported *version.RecordVersionUnsupportedError
	if errors.As(err, &unsupported) {
		return err
	}
	return fmt.Errorf("materialize.content_hash_mismatch: %w", err)
}

// DecodeServed applies the §4.7.10 decoding to a load_artifact response body
// and completes the record with a document that manifest_body_url links,
// fetched with client and token and checked against the link's content
// hash. It runs no delivery check, no request binding, and no attestation
// check, which `podium verify` reports apart (§4.7.9). A nil client uses one
// bounded by the server-source timeout.
//
// Spec: §4.7.9, §4.7.10
func DecodeServed(ctx context.Context, client *http.Client, token string, body []byte) (version.Served, error) {
	served, err := version.ParseLoadResponse(body)
	if err != nil {
		return version.Served{}, servedRecordError(err)
	}
	if client == nil {
		client = defaultClient(defaultServerTimeout)
	}
	f := serverFetcher{client: client, token: token}
	if err := f.restoreManifestDocument(ctx, &served); err != nil {
		return version.Served{}, err
	}
	return served, nil
}

// BindServed applies the §4.7.11 well-formed rule to the resource paths of a
// served record and the request binding of req, as a server-source sync does
// for each record it loads.
//
// Spec: §4.7.11 (Well-formed requests and records, Request binding)
func BindServed(req attest.Request, rec version.DeliveryRecord) error {
	return bindServed(req, rec)
}
