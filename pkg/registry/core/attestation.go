package core

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/store"
)

// AttestationReference is one element of the §7.2 attestations member: a
// link of the served version. Signer and AttestedAt are set on a verified
// link only.
//
// Spec: §7.2 (Attestation members), §4.7.11 (Attestation storage)
type AttestationReference struct {
	Digest        string             `json:"digest"`
	PredicateType string             `json:"predicate_type"`
	Verdict       string             `json:"verdict"`
	Signer        *AttestationSigner `json:"signer,omitempty"`
	AttestedAt    string             `json:"attested_at,omitempty"`
}

// AttestationSigner is the signer of a verified link: the instance under
// which its bundle verified and the issuer and identity of its certificate.
type AttestationSigner struct {
	Instance string `json:"instance"`
	Issuer   string `json:"issuer"`
	Identity string `json:"identity"`
}

// ServedOutcome is the §7.2 attestation_outcome member: the outcome the
// registry serves for a version, with its failure on a failed version.
//
// Spec: §7.2 (Attestation members), §4.7.11 (Attestation outcome, Served outcome)
type ServedOutcome struct {
	Outcome     string                    `json:"outcome"`
	Failure     *store.AttestationFailure `json:"failure,omitempty"`
	EvaluatedAt string                    `json:"evaluated_at,omitempty"`
}

// AttestationPolicyCheck returns the constraint of the §4.7.11 policy rule
// that the resolved trust policy of a stored layer breaks, and the empty
// string for a valid policy. serverboot installs the check ingest applies,
// with the trust default, the tenant floor, and the configured instances.
// An error means the check could not read what it needs, such as the
// tenant floor, and fails the read.
type AttestationPolicyCheck func(context.Context, store.LayerConfig) (string, error)

// codeAttestationPolicyInvalid is the §6.10 code a verified version is
// served with while its layer's policy is invalid.
const codeAttestationPolicyInvalid = "ingest.attestation_policy_invalid"

// WithAttestationPolicyCheck installs the §4.7.11 policy validity check that
// serving applies to a verified version. Without it the registry serves the
// stored outcome.
//
// Spec: §4.7.11 (Served outcome)
func (r *Registry) WithAttestationPolicyCheck(fn AttestationPolicyCheck) *Registry {
	r.attestationPolicy = fn
	return r
}

// attachProvenance sets the §7.2 attestation members of a load result from
// the stored links and the stored outcome of rec. It reads the links of rec's
// own copy alone: another layer can hold the same artifact version with links
// of its own, and listing them would name bundles of a copy the load did not
// serve, of a layer the caller may not see. A copy of the empty layer selects
// no layer in the filter, so the links are matched to the copy's layer here as
// well.
//
// Spec: §7.2 (Attestation members), §4.7.11 (Link ownership), §4.6 (Same-ID
// copies)
func (r *Registry) attachProvenance(ctx context.Context, res *LoadArtifactResult, rec store.ManifestRecord) error {
	tenant := r.TenantFor(ctx)
	links, err := r.store.ListAttestationLinks(ctx, tenant, store.LinkFilter{LayerID: rec.Layer, ArtifactID: rec.ArtifactID, Version: rec.Version})
	if err != nil {
		return fmt.Errorf("%w: read the attestations of %s@%s: %v", ErrUnavailable, rec.ArtifactID, rec.Version, err)
	}
	for _, l := range links {
		if l.Layer != rec.Layer {
			continue
		}
		ref := AttestationReference{Digest: l.Digest, PredicateType: l.PredicateType, Verdict: l.Verdict}
		if l.Verdict == store.VerdictVerified {
			ref.Signer = &AttestationSigner{Instance: l.Instance, Issuer: l.SignerIssuer, Identity: l.SignerIdentity}
			if !l.AttestedAt.IsZero() {
				ref.AttestedAt = l.AttestedAt.UTC().Format(time.RFC3339Nano)
			}
		}
		res.Attestations = append(res.Attestations, ref)
	}
	o, err := r.servedOutcome(ctx, tenant, rec)
	if err != nil {
		return err
	}
	res.AttestationOutcome = o
	return nil
}

// servedOutcome returns the outcome the registry serves for rec, nil for
// not_evaluated.
//
// Spec: §4.7.11 (Served outcome)
func (r *Registry) servedOutcome(ctx context.Context, tenant string, rec store.ManifestRecord) (*ServedOutcome, error) {
	return r.outcomeReader(tenant).served(ctx, rec)
}

// outcomeReader decides the served outcomes of the versions of one read. It
// decides the policy of each layer once, so a search or a coverage report
// that reads many versions of one layer reads the layer once.
type outcomeReader struct {
	r      *Registry
	tenant string
	// constraints holds the constraint each decided layer's policy breaks,
	// the empty string for a valid policy.
	constraints map[string]string
}

// outcomeReader returns a reader for the versions of tenant.
func (r *Registry) outcomeReader(tenant string) *outcomeReader {
	return &outcomeReader{r: r, tenant: tenant, constraints: map[string]string{}}
}

// served returns the outcome the registry serves for rec, nil for
// not_evaluated. While the resolved policy of the version's layer is
// invalid, a verified version is served as failed with
// ingest.attestation_policy_invalid, the constraint of the rule that fails,
// and the scope layer. The decision reads the layer as it is stored now and
// changes no stored outcome. A layer the store no longer holds has no policy
// the registry can decide, so its verified versions are served as failed
// under policy_rule, which fails closed.
//
// Spec: §4.7.11 (Served outcome)
func (o *outcomeReader) served(ctx context.Context, rec store.ManifestRecord) (*ServedOutcome, error) {
	so := rec.Outcome()
	if so.Outcome == "" || so.Outcome == store.OutcomeNotEvaluated {
		return nil, nil
	}
	out := &ServedOutcome{Outcome: so.Outcome, Failure: so.Failure}
	if so.EvaluatedAt != nil {
		out.EvaluatedAt = so.EvaluatedAt.UTC().Format(time.RFC3339Nano)
	}
	if so.Outcome != store.OutcomeVerified || o.r.attestationPolicy == nil {
		return out, nil
	}
	constraint, err := o.constraint(ctx, rec.Layer)
	if err != nil {
		return nil, err
	}
	if constraint != "" {
		out.Outcome = store.OutcomeFailed
		out.Failure = &store.AttestationFailure{Code: codeAttestationPolicyInvalid, Scope: "layer", Constraint: constraint}
	}
	return out, nil
}

// outcomeName returns the name of the outcome the registry serves for rec:
// verified, failed, or not_evaluated.
//
// Spec: §4.7.11 (Served outcome), §7.2 (Attestation outcome filter)
func (o *outcomeReader) outcomeName(ctx context.Context, rec store.ManifestRecord) (string, error) {
	so, err := o.served(ctx, rec)
	if err != nil || so == nil {
		return store.OutcomeNotEvaluated, err
	}
	return so.Outcome, nil
}

// constraint returns the constraint of the policy rule that the stored
// policy of layerID breaks, the empty string for a valid policy, and
// policy_rule for a layer the store does not hold.
func (o *outcomeReader) constraint(ctx context.Context, layerID string) (string, error) {
	if c, ok := o.constraints[layerID]; ok {
		return c, nil
	}
	constraint := "policy_rule"
	lc, err := o.r.store.GetLayerConfig(ctx, o.tenant, layerID)
	switch {
	case err == nil:
		if constraint, err = o.r.attestationPolicy(ctx, lc); err != nil {
			return "", fmt.Errorf("%w: decide the trust policy of layer %s: %v", ErrUnavailable, layerID, err)
		}
	case !errors.Is(err, store.ErrNotFound):
		return "", fmt.Errorf("%w: read layer %s: %v", ErrUnavailable, layerID, err)
	}
	o.constraints[layerID] = constraint
	return constraint, nil
}

// checkOutcomeFilter refuses a search attestation outcome filter that names
// no outcome. The empty value sets no filter.
//
// Spec: §7.2 (Attestation outcome filter), §6.10
func checkOutcomeFilter(v string) error {
	switch v {
	case "", store.OutcomeVerified, store.OutcomeFailed, store.OutcomeNotEvaluated:
		return nil
	}
	return fmt.Errorf("%w: attestation_outcome must be verified, failed, or not_evaluated: %q", ErrInvalidArgument, v)
}

// withOutcomes sets the served outcome of each descriptor in ds from the
// stored row of the copy it names among rows: the row of the descriptor's
// layer, ID, and version. Keying by the layer reads the outcome of the copy
// the entry names, so another layer's copy of the same ID and version, which
// holds an outcome of its own, never supplies it. A descriptor whose row rows
// does not hold reads the zero row, whose outcome is not_evaluated.
//
// Spec: §7.2 (Attestation outcome of a listed artifact), §4.6 (Same-ID copies)
func (o *outcomeReader) withOutcomes(ctx context.Context, ds []ArtifactDescriptor, rows []store.ManifestRecord) error {
	byCopy := make(map[[3]string]store.ManifestRecord, len(rows))
	for _, m := range rows {
		byCopy[[3]string{m.Layer, m.ArtifactID, m.Version}] = m
	}
	for i := range ds {
		so, err := o.served(ctx, byCopy[[3]string{ds[i].Layer, ds[i].ID, ds[i].Version}])
		if err != nil {
			return err
		}
		ds[i].AttestationOutcome = so
	}
	return nil
}

// LoadAttestation returns the bytes of the stored bundle digest to a caller
// who can see a version that links it: a served version of the request's
// tenant whose layer is visible to the caller under the caller's read
// scope. A link names the layer, the ID, and the version of the row it
// references, and the check matches it to the caller's visible rows by all
// three, so a visible row of the same ID and version does not admit a link
// of a hidden layer's row. The visible rows include the rows of overridden
// copies (§4.6 Same-ID copies), which the caller can load with a layer
// qualifier. When the caller's read scope is narrowed, the bundle is served
// only when that scope admits the ID of every artifact subject its
// statement lists, because a statement can list a whole layer. Every other
// request, including one for a digest the registry does not store, returns
// ErrNotFound, and the caller's visible versions are resolved before the
// links are read, so a caller who sees no linked version cannot tell
// whether the bundle exists.
//
// Spec: §7.3.5 (Serving bundles)
func (r *Registry) LoadAttestation(ctx context.Context, id layer.Identity, digest string) ([]byte, error) {
	notFound := fmt.Errorf("%w: attestation %s", ErrNotFound, digest)
	view, err := r.callerView(ctx, id)
	if err != nil {
		return nil, err
	}
	if !validAttestationDigest(digest) {
		return nil, notFound
	}
	tenant := r.TenantFor(ctx)
	links, err := r.store.ListAttestationLinks(ctx, tenant, store.LinkFilter{Digest: digest})
	if err != nil {
		return nil, fmt.Errorf("%w: read the links of attestation %s: %v", ErrUnavailable, digest, err)
	}
	if !linksVisible(links, view.rows) {
		return nil, notFound
	}
	a, err := r.store.GetAttestation(ctx, tenant, digest)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return nil, notFound
	case err != nil:
		return nil, fmt.Errorf("%w: read attestation %s: %v", ErrUnavailable, digest, err)
	}
	if scopes := layer.ParseScopes(id.Scopes); scopes.Active() && !scopeAdmitsSubjects(scopes, a.Bundle) {
		return nil, notFound
	}
	if namesHiddenVersion(a.Bundle, view) {
		return nil, notFound
	}
	return a.Bundle, nil
}

// namesHiddenVersion reports whether the bundle's statement lists an artifact
// subject that names, by ID and package digest, a served version of a layer
// outside the caller's view while no row the caller sees carries that ID and
// package digest. A subject that a visible row matches withholds nothing,
// because the caller already holds that name and digest, so the answer does
// not depend on whether a hidden layer holds the same package. A subject whose
// sha256 member is not a well-formed digest names no version, and neither
// does one whose name breaks the subject name character rule. A subject that
// names no served version, such as an artifact removed after signing, names
// nothing hidden, so a stale link keeps serving, and a row that stores no
// package digest matches no subject. A bundle that does not parse is treated
// as naming a hidden version, which fails closed; the registry stored only
// bundles it verified.
//
// Spec: §7.3.5 (Serving bundles), §4.7.11 (subject rules)
func namesHiddenVersion(raw []byte, view callerView) bool {
	sum, err := sign.InspectAttestationBundle(raw)
	if err != nil {
		return true
	}
	named := map[[2]string]bool{}
	for _, s := range sum.Statement.Subjects {
		if strings.HasPrefix(s.Name, ".podium/") {
			continue
		}
		// A sha256 member that is not 64 lowercase hexadecimal digits, an
		// empty or absent one included, names no package digest under the
		// §4.7.11 subject rules. Matching it would pair it with a stored row
		// that holds no package digest, so a bundle placed in a layer the
		// caller controls could learn whether a hidden ID exists without
		// holding its content.
		d := s.Digest["sha256"]
		if !isLowerHex64(d) {
			continue
		}
		// A name that breaks the §4.7.11 subject name character rule names
		// nothing, as sign.AttestationStatement.Lists matches no such name.
		// Matching its ID part would withhold the bundle exactly when a hidden
		// layer holds that ID and digest, so a bundle with a name such as
		// "z@1.0.0" followed by a no-break space would tell a caller whether
		// the hidden version exists.
		if s.Name == "" || attest.CheckSubjectNameCharacters(s.Name) != nil {
			continue
		}
		id, _ := attest.ParseSubjectName(s.Name)
		named[[2]string{id, d}] = true
	}
	packageOf := func(m store.ManifestRecord) [2]string {
		return [2]string{m.ArtifactID, strings.TrimPrefix(m.PackageDigest, "sha256:")}
	}
	for _, m := range view.rows {
		delete(named, packageOf(m))
	}
	for _, m := range view.servable {
		if m.PackageDigest != "" && !view.inView(m.Layer) && named[packageOf(m)] {
			return true
		}
	}
	return false
}

// linksVisible reports whether a link names a row of visible by its layer,
// ID, and version.
//
// Spec: §7.3.5 (Serving bundles)
func linksVisible(links []store.AttestationLink, visible []store.ManifestRecord) bool {
	type rowKey struct{ layer, id, version string }
	seen := make(map[rowKey]bool, len(visible))
	for _, m := range visible {
		seen[rowKey{m.Layer, m.ArtifactID, m.Version}] = true
	}
	for _, l := range links {
		if seen[rowKey{l.Layer, l.ArtifactID, l.Version}] {
			return true
		}
	}
	return false
}

// scopeAdmitsSubjects reports whether scopes admits the ID of every artifact
// subject the bundle's statement lists, leaving aside the reserved subjects
// under .podium/. A bundle that does not parse admits nothing, which fails
// closed; the registry stored only bundles it verified.
//
// Spec: §7.3.5 (Serving bundles), §6.3.1
func scopeAdmitsSubjects(scopes layer.ScopeSet, raw []byte) bool {
	sum, err := sign.InspectAttestationBundle(raw)
	if err != nil {
		return false
	}
	for _, s := range sum.Statement.Subjects {
		if strings.HasPrefix(s.Name, ".podium/") {
			continue
		}
		id, _ := attest.ParseSubjectName(s.Name)
		if !scopes.AllowsRead(id) {
			return false
		}
	}
	return true
}

// validAttestationDigest reports whether d is sha256: followed by 64
// lowercase hexadecimal digits, the form of an attestation digest.
func validAttestationDigest(d string) bool {
	const prefix = "sha256:"
	return strings.HasPrefix(d, prefix) && isLowerHex64(d[len(prefix):])
}

// isLowerHex64 reports whether s is 64 lowercase hexadecimal digits, the form
// of the hexadecimal part of a sha256 digest.
func isLowerHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// InvalidTrustLayer names a live layer whose trust policy is invalid and
// the constraint of the §4.7.11 rule it breaks.
type InvalidTrustLayer struct {
	ID         string `json:"id"`
	Constraint string `json:"constraint"`
}

// InvalidTrustLayers returns the live layers of tenantID whose trust policy
// is invalid under the installed policy check, which reads the tenant floor
// as it is stored now, in the order the store lists them. A tenant floor
// update reports them. Without a policy check it returns none.
//
// Spec: §4.7.11 (Tenant trust floor, Policy that became invalid), §7.3.3
func (r *Registry) InvalidTrustLayers(ctx context.Context, tenantID string) ([]InvalidTrustLayer, error) {
	out := []InvalidTrustLayer{}
	if r.attestationPolicy == nil {
		return out, nil
	}
	layers, err := r.store.ListLayerConfigs(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("%w: read the layers of tenant %s: %v", ErrUnavailable, tenantID, err)
	}
	for _, lc := range layers {
		constraint, err := r.attestationPolicy(ctx, lc)
		if err != nil {
			return nil, fmt.Errorf("%w: decide the trust policy of layer %s: %v", ErrUnavailable, lc.ID, err)
		}
		if constraint != "" {
			out = append(out, InvalidTrustLayer{ID: lc.ID, Constraint: constraint})
		}
	}
	return out, nil
}
