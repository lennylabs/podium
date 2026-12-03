package core

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/lint"
	"github.com/lennylabs/podium/pkg/registry/filesystem"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// OverlapReport is the GET /v1/overlap response. A client renders it
// directly: every overlap diagnostic carries its peers as structured entries,
// so no client parses a message.
//
// Spec: §7.3.1
type OverlapReport struct {
	SemanticOverlap OverlapState `json:"semantic_overlap"`
	// Diagnostics is ordered as `podium lint` orders it: by artifact
	// identifier, then code, then message.
	Diagnostics []OverlapDiagnostic `json:"diagnostics"`
	Counts      OverlapReportCounts `json:"counts"`
}

// OverlapState reports whether the read included lint.semantic_overlap, the
// threshold it applied, the model identifier it filtered records by, and how
// many of the artifacts the caller can see have a current computation.
// Computed counts the visible artifacts whose last successful computation is
// for their current served version and the configured model, and Total counts
// the visible artifacts, so a Computed below Total tells a client the report
// can miss overlap of artifacts not computed yet or whose computation failed.
// Threshold, Model, Computed, and Total are null when the check is off.
//
// Spec: §7.3.1
type OverlapState struct {
	State     string   `json:"state"`
	Threshold *float64 `json:"threshold"`
	Model     *string  `json:"model"`
	Computed  *int     `json:"computed"`
	Total     *int     `json:"total"`
}

// OverlapArtifact names one artifact of the report so a client can show it
// without loading it: its identifier, its description as the catalog
// advisories read it, its artifact type, and the identifier of the layer that
// serves its current version. A diagnostic and each of its peers carry it.
//
// Spec: §7.3.1
type OverlapArtifact struct {
	ArtifactID  string `json:"artifact_id"`
	Description string `json:"description"`
	Type        string `json:"type"`
	Layer       string `json:"layer"`
}

// OverlapDiagnostic is one entry of the report's diagnostics, naming its
// artifact. Peers is set on lint.colliding_descriptions and
// lint.semantic_overlap and lists every peer the message names or
// abbreviates, in the message's order.
type OverlapDiagnostic struct {
	OverlapArtifact
	Code     string        `json:"code"`
	Severity string        `json:"severity"`
	Message  string        `json:"message"`
	Peers    []OverlapPeer `json:"peers,omitempty"`
}

// OverlapPeer is one peer of an overlap diagnostic, naming the peer artifact.
// ComputedAt is the time the overlap record was computed, set on a
// lint.semantic_overlap peer only.
type OverlapPeer struct {
	OverlapArtifact
	Similarity float64    `json:"similarity"`
	ComputedAt *time.Time `json:"computed_at,omitempty"`
}

// OverlapReportCounts counts the report's diagnostics by severity.
type OverlapReportCounts struct {
	Error   int `json:"error"`
	Warning int `json:"warning"`
	Info    int `json:"info"`
}

// OverlapQuery holds the optional parameters of the catalog overlap report.
type OverlapQuery struct {
	// Threshold replaces PODIUM_LINT_SEMANTIC_SIMILARITY for this read. It
	// must lie from 0.5 to 1.0.
	Threshold *float64
	// ArtifactID, when set, restricts the response to the diagnostics whose
	// artifact_id it names.
	ArtifactID string
	// Layer, when set, names the layer whose copy of ArtifactID the report
	// describes in place of the caller's serving copy. It requires
	// ArtifactID. An empty Layer is absent.
	Layer string
}

// CatalogOverlap builds the §7.3.1 catalog overlap report over the caller's
// serving copies (§4.6 Same-ID copies): for each ID id can see, the current
// served version (§4.7.6) of the copy that serves it, read through the
// caller's resolved view. It runs lint.thin_description and
// lint.colliding_descriptions over that set, across layers, and, when the
// check is on, reports lint.semantic_overlap from the stored records whose
// two copies both serve id. A record with a copy of a hidden layer, or with
// an overridden copy, is neither reported nor counted, and computed and total
// count the serving copies alone. It reads stored records and descriptions
// and issues no index query, so a hidden artifact is never named or counted.
// An out-of-range q.Threshold, and a q.Layer without q.ArtifactID, is
// ErrInvalidArgument.
//
// q.Layer makes the report describe that layer's copy of q.ArtifactID: the
// copy takes the place of the caller's serving copy of the ID in the set the
// checks read, so its diagnostics name the layer and its peers stay the
// caller's serving copies of other IDs. A layer that holds no copy in the
// caller's view answers as a copy with no overlap, and semantic_overlap keeps
// describing the serving copies, so the answer is the same whether a layer
// the caller cannot see exists or holds the ID.
//
// Spec: §7.3.1
func (r *Registry) CatalogOverlap(ctx context.Context, id layer.Identity, q OverlapQuery) (*OverlapReport, error) {
	if q.Layer != "" && q.ArtifactID == "" {
		return nil, fmt.Errorf("%w: layer is accepted only together with artifact", ErrInvalidArgument)
	}
	threshold := r.semanticThreshold()
	if q.Threshold != nil {
		if !lint.ValidSimilarity(*q.Threshold) {
			return nil, fmt.Errorf("%w: threshold must be a number from 0.5 to 1.0", ErrInvalidArgument)
		}
		threshold = *q.Threshold
	}
	res, err := r.resolvedManifests(ctx, id, selection{})
	if err != nil {
		return nil, err
	}
	served := dedupeLatest(res.rows())
	state, err := r.overlapState(ctx, served, threshold)
	if err != nil {
		return nil, err
	}
	set := served
	if q.Layer != "" {
		var ok bool
		if set, ok = withLayerCopy(res, served, q.ArtifactID, q.Layer); !ok {
			return newOverlapReport(state, nil, q.ArtifactID, nil), nil
		}
	}
	records := make([]filesystem.ArtifactRecord, 0, len(set))
	for _, m := range set {
		records = append(records, descriptionRecord(m))
	}
	rules := (&lint.Linter{Thresholds: r.overlap.thresholds}).DescriptionRules()
	diags := (&lint.Linter{Rules: rules}).Lint(ctx, nil, records)
	if r.overlap.semantic.Enabled {
		semantic, err := r.storedSemanticDiagnostics(ctx, set, set, threshold)
		if err != nil {
			return nil, err
		}
		diags = append(diags, semantic...)
		lint.SortDiagnostics(diags)
	}
	return newOverlapReport(state, diags, q.ArtifactID, overlapArtifacts(set)), nil
}

// overlapState returns the report's semantic_overlap member over served, the
// caller's serving copies: "off" with null members when the check is off,
// and otherwise the threshold the read applies, the configured model, and the
// computed and total counts of the serving copies. A per-copy read keeps
// this member, so it never depends on the copy the request names.
//
// Spec: §7.3.1
func (r *Registry) overlapState(ctx context.Context, served []store.ManifestRecord, threshold float64) (OverlapState, error) {
	if !r.overlap.semantic.Enabled {
		return OverlapState{State: "off"}, nil
	}
	model := r.overlapModel()
	computed, err := r.computedCount(ctx, served, model)
	if err != nil {
		return OverlapState{}, err
	}
	total := len(served)
	return OverlapState{State: "on", Threshold: &threshold, Model: &model, Computed: &computed, Total: &total}, nil
}

// withLayerCopy returns served, the caller's serving copies in ascending ID
// order, with the serving copy of artifactID replaced by the current served
// version (§4.7.6) of layerID's copy of it, and whether the caller's view
// holds that copy. The view holds no copy of a layer that does not exist,
// that the caller cannot see, or that is soft-deleted, nor of an ID the
// caller's read scopes exclude, so each of those reports false from the
// caller's view alone. When layerID serves the ID, the result equals served.
//
// Spec: §7.3.1, §4.6 (Same-ID copies)
func withLayerCopy(res resolution, served []store.ManifestRecord, artifactID, layerID string) ([]store.ManifestRecord, bool) {
	rows, ok := res.copyIn(artifactID, layerID)
	if !ok {
		return nil, false
	}
	named := pickLatest(rows)
	out := make([]store.ManifestRecord, len(served))
	for i, m := range served {
		if m.ArtifactID == artifactID {
			m = named
		}
		out[i] = m
	}
	return out, true
}

// computedCount returns how many of served, the serving copies the caller can
// see at their current served versions, have a last successful computation
// of their own copy for that version and model. The entry of another copy of
// the same ID counts for nothing.
//
// Spec: §7.3.1
func (r *Registry) computedCount(ctx context.Context, served []store.ManifestRecord, model string) (int, error) {
	runs, err := r.store.ListOverlapComputations(ctx, r.TenantFor(ctx))
	if err != nil {
		return 0, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	entries := make(map[store.OverlapCopy]store.OverlapComputation, len(runs))
	for _, c := range runs {
		entries[c.Copy()] = c
	}
	n := 0
	for _, m := range served {
		if c, ok := entries[copyOf(m)]; ok && c.Version == m.Version && c.ModelID == model {
			n++
		}
	}
	return n, nil
}

// overlapArtifacts maps the identifier of each served record the caller can
// see to the artifact fields the report gives a diagnostic or a peer. The
// report names only those artifacts, so the map holds every artifact it
// names and no other.
//
// Spec: §7.3.1
func overlapArtifacts(served []store.ManifestRecord) map[string]OverlapArtifact {
	out := make(map[string]OverlapArtifact, len(served))
	for _, m := range served {
		out[m.ArtifactID] = OverlapArtifact{
			ArtifactID:  m.ArtifactID,
			Description: advisoryDescription(m),
			Type:        m.Type,
			Layer:       m.Layer,
		}
	}
	return out
}

// overlapArtifactOf returns the report fields of id. An identifier missing
// from artifacts, which a diagnostic over the caller's served set never
// names, carries its identifier alone.
func overlapArtifactOf(artifacts map[string]OverlapArtifact, id string) OverlapArtifact {
	if a, ok := artifacts[id]; ok {
		return a
	}
	return OverlapArtifact{ArtifactID: id}
}

// newOverlapReport renders diagnostics into the response, keeping only those
// of artifactID when it is set and counting the ones it keeps. artifacts
// gives each diagnostic and each peer its description, type, and layer.
func newOverlapReport(state OverlapState, diags []lint.Diagnostic, artifactID string, artifacts map[string]OverlapArtifact) *OverlapReport {
	report := &OverlapReport{SemanticOverlap: state, Diagnostics: []OverlapDiagnostic{}}
	for _, d := range diags {
		if artifactID != "" && d.ArtifactID != artifactID {
			continue
		}
		report.Diagnostics = append(report.Diagnostics, OverlapDiagnostic{
			OverlapArtifact: overlapArtifactOf(artifacts, d.ArtifactID),
			Code:            d.Code,
			Severity:        string(d.Severity),
			Message:         d.Message,
			Peers:           overlapPeers(d.Peers, artifacts),
		})
		switch d.Severity {
		case lint.SeverityError:
			report.Counts.Error++
		case lint.SeverityWarning:
			report.Counts.Warning++
		case lint.SeverityInfo:
			report.Counts.Info++
		}
	}
	return report
}

// overlapPeers renders lint peers with their artifact fields, carrying
// computed_at only when the peer came from a stored record.
func overlapPeers(peers []lint.Peer, artifacts map[string]OverlapArtifact) []OverlapPeer {
	if len(peers) == 0 {
		return nil
	}
	out := make([]OverlapPeer, 0, len(peers))
	for _, p := range peers {
		op := OverlapPeer{OverlapArtifact: overlapArtifactOf(artifacts, p.ArtifactID), Similarity: p.Similarity}
		if !p.ComputedAt.IsZero() {
			at := p.ComputedAt.UTC()
			op.ComputedAt = &at
		}
		out = append(out, op)
	}
	return out
}

// storedSemanticDiagnostics reads the tenant's overlap records and builds
// lint.semantic_overlap for subjects, each a copy (§4.6 Same-ID copies). A
// record is reported only when both of its copies are in nameable at their
// served versions, its model is the configured model, and its similarity is
// at or above threshold. A subject's diagnostic names the peers of the
// subject's own copy, so a record of another copy of the subject's ID never
// reaches it. The diagnostics are ordered by artifact identifier.
//
// Spec: §7.3.1
func (r *Registry) storedSemanticDiagnostics(ctx context.Context, subjects, nameable []store.ManifestRecord, threshold float64) ([]lint.Diagnostic, error) {
	records, err := r.store.ListOverlapRecords(ctx, r.TenantFor(ctx))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	byCopy := make(map[store.OverlapCopy]store.ManifestRecord, len(nameable))
	for _, m := range nameable {
		byCopy[copyOf(m)] = m
	}
	pairsOf := map[store.OverlapCopy][]lint.SemanticPair{}
	for _, p := range reportablePairs(records, byCopy, r.overlapModel()) {
		pairsOf[p.a] = append(pairsOf[p.a], lint.SemanticPair{A: p.a.ArtifactID, B: p.b.ArtifactID, Similarity: p.rec.Similarity, ComputedAt: p.rec.ComputedAt})
		pairsOf[p.b] = append(pairsOf[p.b], lint.SemanticPair{A: p.b.ArtifactID, B: p.a.ArtifactID, Similarity: p.rec.Similarity, ComputedAt: p.rec.ComputedAt})
	}
	var out []lint.Diagnostic
	for _, m := range subjects {
		sub := lint.SemanticSubject{
			ArtifactID: m.ArtifactID,
			// Only ARTIFACT.md carries lint_suppress (§4.3.4).
			Suppressed: parsedArtifact(m).Suppresses(lint.SemanticOverlapCode),
		}
		out = append(out, lint.SemanticDiagnostics([]lint.SemanticSubject{sub}, pairsOf[copyOf(m)], threshold)...)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ArtifactID < out[j].ArtifactID })
	return out, nil
}

// reportedPair is one pair of copies a read reports, a sorting before b, with
// the record that gives it its similarity and computed time.
type reportedPair struct {
	a, b store.OverlapCopy
	rec  store.OverlapRecord
}

// copyLess orders copies by identifier and then layer.
func copyLess(a, b store.OverlapCopy) bool {
	if a.ArtifactID != b.ArtifactID {
		return a.ArtifactID < b.ArtifactID
	}
	return a.Layer < b.Layer
}

// reportablePairs keeps the records whose owner and peer copies are in
// nameable at the served versions nameable holds and whose model is model,
// and returns one pair per two copies, in copy order. When both copies own a
// record naming the other, the more recently computed record gives the pair
// its similarity and its computed time; a tie goes to the record whose owner
// copy sorts first, so the read is deterministic.
//
// Spec: §7.3.1
func reportablePairs(records []store.OverlapRecord, nameable map[store.OverlapCopy]store.ManifestRecord, model string) []reportedPair {
	at := func(c store.OverlapCopy, version string) bool {
		m, ok := nameable[c]
		return ok && m.Version == version
	}
	byPair := map[[2]store.OverlapCopy]store.OverlapRecord{}
	for _, rec := range records {
		owner, peer := rec.OwnerCopy(), rec.PeerCopy()
		if rec.ModelID != model || !at(owner, rec.OwnerVersion) || !at(peer, rec.PeerVersion) {
			continue
		}
		key := [2]store.OverlapCopy{owner, peer}
		if copyLess(peer, owner) {
			key = [2]store.OverlapCopy{peer, owner}
		}
		if prev, seen := byPair[key]; seen && !supersedes(rec, prev) {
			continue
		}
		byPair[key] = rec
	}
	out := make([]reportedPair, 0, len(byPair))
	for k, rec := range byPair {
		out = append(out, reportedPair{a: k[0], b: k[1], rec: rec})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].a != out[j].a {
			return copyLess(out[i].a, out[j].a)
		}
		return copyLess(out[i].b, out[j].b)
	})
	return out
}

// supersedes reports whether rec, a record of the same two copies as prev
// owned by the other side, is the one a read reports.
func supersedes(rec, prev store.OverlapRecord) bool {
	if !rec.ComputedAt.Equal(prev.ComputedAt) {
		return rec.ComputedAt.After(prev.ComputedAt)
	}
	return copyLess(rec.OwnerCopy(), prev.OwnerCopy())
}

// IngestSemanticOverlap computes the overlap records of each row an ingest
// cycle stored as a new version, after the cycle's writes, and returns
// lint.semantic_overlap for each copy it computed. stored names the rows by
// layer, ID, and version. The computation works per copy, so whether a row is
// its copy's current version, and so whether it is computed, never depends
// on another layer's copy of the ID. A diagnostic names a peer only when the
// peer is in the ingested layer or in a layer whose visibility includes
// public or organization, so a reingest response never names an artifact of
// a layer restricted to groups or users, and it never names another copy of
// the subject's own ID; a cycle a source webhook triggered (ctx carries
// ContextWithWebhookTrigger) names only peers in the ingested layer. A failed
// computation produces no diagnostic for that copy, and nothing here fails
// the cycle: a store read that fails is logged and reports nothing.
//
// Spec: §7.3.1
func (r *Registry) IngestSemanticOverlap(ctx context.Context, layerID string, stored []vector.RowKey) []lint.Diagnostic {
	if len(stored) == 0 {
		return nil
	}
	out, served, err := r.computeOverlapKeys(ctx, stored, overlapBatchOptions{})
	if err != nil {
		log.Printf("%s: layer %s: %v", lint.SemanticOverlapCode, layerID, err)
		return nil
	}
	computed := out.computed
	if len(computed) == 0 {
		return nil
	}
	eligible := r.ingestPeerLayers(ctx, layerID)
	var nameable, subjects []store.ManifestRecord
	for _, m := range served {
		if eligible[m.Layer] {
			nameable = append(nameable, m)
		}
	}
	for _, c := range computed {
		subjects = append(subjects, served[c])
	}
	diags, err := r.storedSemanticDiagnostics(ctx, subjects, nameable, r.semanticThreshold())
	if err != nil {
		log.Printf("%s: layer %s: %v", lint.SemanticOverlapCode, layerID, err)
		return nil
	}
	return diags
}

// webhookTriggerKey marks a context whose ingest cycle a source webhook
// triggered.
type webhookTriggerKey struct{}

// ContextWithWebhookTrigger marks ctx as carrying an ingest cycle that a
// source webhook triggered. The git host records the webhook response, so
// IngestSemanticOverlap then names only peers in the ingested layer. The
// inbound webhook handler sets it on the request context it passes to the
// ingest runner.
//
// Spec: §7.3.1
func ContextWithWebhookTrigger(ctx context.Context) context.Context {
	return context.WithValue(ctx, webhookTriggerKey{}, true)
}

// webhookTriggered reports whether ctx carries ContextWithWebhookTrigger.
func webhookTriggered(ctx context.Context) bool {
	v, _ := ctx.Value(webhookTriggerKey{}).(bool)
	return v
}

// ingestPeerLayers returns the layers whose artifacts an ingest diagnostic may
// name: the ingested layer, and, unless a source webhook triggered the cycle,
// every layer of the tenant whose visibility includes public or organization
// (§4.6).
//
// Spec: §7.3.1
func (r *Registry) ingestPeerLayers(ctx context.Context, layerID string) map[string]bool {
	allowed := map[string]bool{layerID: true}
	if webhookTriggered(ctx) {
		return allowed
	}
	for _, l := range r.resolveLayers(ctx) {
		if l.Visibility.Public || l.Visibility.Organization {
			allowed[l.ID] = true
		}
	}
	return allowed
}

// descriptionRecord projects a stored record onto the lint record the
// description checks read: its identifier, its lint_suppress, and its
// description as advisoryDescription defines it.
func descriptionRecord(m store.ManifestRecord) filesystem.ArtifactRecord {
	a := parsedArtifact(m)
	a.Description = advisoryDescription(m)
	return filesystem.ArtifactRecord{ID: m.ArtifactID, Artifact: a}
}

// advisoryDescription returns m's description as the catalog advisories
// define it: the ARTIFACT.md description, or the SKILL.md description when
// ARTIFACT.md states none. The stored description of a skill is its SKILL.md
// description when SKILL.md states one (§4.7 embedding projection), so the
// ARTIFACT.md description is read from the stored frontmatter first; `podium
// lint` applies the same order to a checkout.
//
// Spec: §7.3.1
func advisoryDescription(m store.ManifestRecord) string {
	if d := parsedArtifact(m).Description; strings.TrimSpace(d) != "" {
		return d
	}
	return m.Description
}
