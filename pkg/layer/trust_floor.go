package layer

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/lennylabs/podium/pkg/store"
)

// ErrTrustFloor wraps every refusal of a tenant trust floor value, so a
// caller tells a floor refusal from another failure with errors.Is.
var ErrTrustFloor = errors.New("tenant trust floor")

// TrustFloors returns the §4.7.11 trust floor of a tenant: the tenant
// object's members on a multi-tenant registry, and the deployment setting
// on a single-tenant one. An error means the floor could not be read, and
// every caller fails closed on it.
type TrustFloors func(ctx context.Context, tenantID string) (store.TrustFloor, error)

// Floor returns the floor of tenantID, the zero floor for a nil source. A
// floor that breaks a rule the store decides (store.TrustFloor.Validate),
// such as a mode the registry cannot read, is returned as an error, so
// every caller fails closed on it as on a floor it could not read rather
// than read it as no minimum. The registry's source applies the remaining
// floor rules through Checked.
//
// Spec: §4.7.11 (Tenant trust floor)
func (f TrustFloors) Floor(ctx context.Context, tenantID string) (store.TrustFloor, error) {
	if f == nil {
		return store.TrustFloor{}, nil
	}
	floor, err := f(ctx, tenantID)
	if err != nil {
		return store.TrustFloor{}, err
	}
	if err := floor.Validate(); err != nil {
		return store.TrustFloor{}, unreadableFloor(tenantID, err)
	}
	return floor, nil
}

// Checked returns a source that reads each floor through f and applies
// every §4.7.11 floor rule to it under instances, the Sigstore instances
// the registry configures. A floor that CheckTrustFloor refuses, such as a
// tenant row edited by hand or one that names an instance an operator has
// since removed, is returned as an error, so every caller fails closed on
// it as on a floor it could not read. Floor alone applies only the rules
// the store decides, because the instances are not its to know. A nil f
// stays nil, which Floor reads as no floor.
//
// Spec: §4.7.11 (Tenant trust floor)
func (f TrustFloors) Checked(instances TrustInstances) TrustFloors {
	if f == nil {
		return nil
	}
	return func(ctx context.Context, tenantID string) (store.TrustFloor, error) {
		floor, err := f(ctx, tenantID)
		if err != nil {
			return store.TrustFloor{}, err
		}
		if err := brokenFloorRule(floor, instances); err != nil {
			return store.TrustFloor{}, unreadableFloor(tenantID, err)
		}
		return floor, nil
	}
}

// unreadableFloor is the error of a stored floor of tenantID that breaks
// the floor rule err names.
func unreadableFloor(tenantID string, err error) error {
	return fmt.Errorf("%w of tenant %s cannot be read: %v", ErrTrustFloor, tenantID, err)
}

// The §4.7.11 constraints of a policy that the tenant floor makes invalid:
// no_requirements, unknown_instance, and policy_rule for the rules a cycle
// applies above none, which a floor that raises an empty mode exposes, and
// the floor's own below_floor, missing_required_type, and
// signer_outside_floor.
const (
	ConstraintNoRequirements      = "no_requirements"
	ConstraintUnknownInstance     = "unknown_instance"
	ConstraintBelowFloor          = "below_floor"
	ConstraintMissingRequiredType = "missing_required_type"
	ConstraintSignerOutsideFloor  = "signer_outside_floor"
	ConstraintPolicyRule          = "policy_rule"
)

// FloorRefusal is a layer trust policy that does not meet the tenant floor.
// It matches ErrTrustPolicy under errors.Is, so the layer endpoints refuse
// it as any policy rule, and Constraint is the §6.10 details.constraint a
// refused cycle and the served outcome carry.
//
// Spec: §4.7.11 (Tenant trust floor, Policy that became invalid)
type FloorRefusal struct {
	Constraint string
	Message    string
}

func (e *FloorRefusal) Error() string { return ErrTrustPolicy.Error() + ": " + e.Message }

// Is reports ErrTrustPolicy.
func (e *FloorRefusal) Is(target error) bool { return target == ErrTrustPolicy }

// modeRank orders the trust modes none, warn, require. The empty mode ranks
// with none, and a value that is no mode ranks below none, so it is never
// read as meeting a floor.
func modeRank(m string) int {
	switch m {
	case "", TrustModeNone:
		return 0
	case TrustModeWarn:
		return 1
	case TrustModeRequire:
		return 2
	}
	return -1
}

// stricterMode returns the stricter of two modes, a for a tie.
func stricterMode(a, b string) string {
	if modeRank(b) > modeRank(a) {
		return b
	}
	return a
}

// CheckTrustFloor applies the §4.7.11 floor rules to f: a mode that is
// none, warn, require, or empty; required types the registry knows, each
// listed once; and entries that name an issuer, at most one owner member,
// and an instance the registry configures. It returns nil or an error
// wrapping ErrTrustFloor that names the member and the rule.
//
// Spec: §4.7.11 (Tenant trust floor)
func CheckTrustFloor(f store.TrustFloor, instances TrustInstances) error {
	if err := brokenFloorRule(f, instances); err != nil {
		return fmt.Errorf("%w: %v", ErrTrustFloor, err)
	}
	return nil
}

// brokenFloorRule returns the first §4.7.11 floor rule f breaks under
// instances, naming the member, and nil when it breaks none.
func brokenFloorRule(f store.TrustFloor, instances TrustInstances) error {
	if err := f.Validate(); err != nil {
		return err
	}
	seen := map[string]bool{}
	for i, t := range f.RequireTypes {
		if !KnownArtifactType(t) {
			return fmt.Errorf("require_types[%d] %q is not an artifact type this registry knows", i, t)
		}
		if seen[t] {
			return fmt.Errorf("require_types lists %q twice", t)
		}
		seen[t] = true
	}
	for i, e := range f.Signers {
		switch {
		case e.Issuer == "":
			return fmt.Errorf("signers[%d] names no issuer", i)
		case e.SourceRepositoryOwner != "" && e.SourceRepositoryOwnerID != "":
			return fmt.Errorf("signers[%d] names source_repository_owner and source_repository_owner_id; an entry names one of them", i)
		case !instances.known(e.Instance):
			return fmt.Errorf("signers[%d] names the Sigstore instance %q, which this registry does not configure", i, e.Instance)
		}
	}
	return nil
}

// CheckFloor applies the §4.7.11 floor of a tenant to the trust policy of
// one of its layers, with def the trust default an empty mode also
// resolves to. It returns nil when the policy meets the floor, and
// otherwise the refusal of the first rule it breaks: a resolved mode above
// none over a layer with no requirement, an explicit mode below the floor's
// mode, a required type the layer does not list, and a signer that matches
// no entry of a non-empty signer list. A stored mode the registry cannot
// read is not below the floor, because it has no place in the order; the
// trust_mode policy rule refuses it instead. Callers derive the source
// binding first, because the signer rule reads the derived members.
//
// Spec: §4.7.11 (Tenant trust floor, Policy that became invalid)
func CheckFloor(cfg store.LayerConfig, f store.TrustFloor, def string) *FloorRefusal {
	if !ValidTrustMode(f.Mode) {
		// A floor mode the registry cannot read ranks below none and would
		// admit every layer; TrustFloors.Floor refuses it, and this check
		// fails closed for a caller that holds such a floor anyway.
		return &FloorRefusal{Constraint: ConstraintBelowFloor, Message: fmt.Sprintf(
			"the tenant trust floor's mode %q is not none, warn, or require", f.Mode)}
	}
	mode := ResolveTrustMode(cfg.TrustMode, f.Mode, def)
	if modeRank(mode) > 0 && len(cfg.TrustRequirements) == 0 {
		return &FloorRefusal{Constraint: ConstraintNoRequirements, Message: noRequirementText(cfg.TrustMode, mode, f.Mode, def)}
	}
	if belowFloor(cfg.TrustMode, f.Mode) {
		return &FloorRefusal{Constraint: ConstraintBelowFloor, Message: fmt.Sprintf(
			"trust_mode %q is below the tenant trust floor's mode %s", cfg.TrustMode, f.Mode)}
	}
	if missing := missingFloorTypes(cfg, f); len(missing) > 0 {
		return &FloorRefusal{Constraint: ConstraintMissingRequiredType, Message: fmt.Sprintf(
			"trust_require_types does not list %q, which the tenant trust floor requires", missing[0])}
	}
	outside := signersOutsideFloor(cfg, f)
	if len(outside) == 0 {
		return nil
	}
	i, j := outside[0].requirement, outside[0].signer
	s := cfg.TrustRequirements[i].Signers[j]
	if IsKeySigner(s) {
		return &FloorRefusal{Constraint: ConstraintSignerOutsideFloor, Message: fmt.Sprintf(
			"trust_requirements[%d].signers[%d] is a key-based signer, which matches no signer entry of the tenant trust floor, because every entry names an issuer", i, j)}
	}
	return &FloorRefusal{Constraint: ConstraintSignerOutsideFloor, Message: fmt.Sprintf(
		"trust_requirements[%d].signers[%d] (issuer %q, identity %q) matches no signer entry of the tenant trust floor%s",
		i, j, s.Issuer, s.Identity, ownerIDHint(f.Signers, s))}
}

// FloorReason is one case in which the §4.7.11 tenant trust floor makes the
// trust policy of a layer invalid, as the §7.3.1 trust floor read reports
// it. Constraint is the details.constraint of a cycle refused on that case.
// TrustMode is the stored mode of below_floor, Type the required type of
// missing_required_type, and Requirement and Signer the zero-based
// positions of unknown_instance and signer_outside_floor. The positions are
// pointers so that position 0 is encoded.
//
// Spec: §7.3.1 (Trust floor read)
type FloorReason struct {
	Constraint  string `json:"constraint"`
	TrustMode   string `json:"trust_mode,omitempty"`
	Type        string `json:"type,omitempty"`
	Requirement *int   `json:"requirement,omitempty"`
	Signer      *int   `json:"signer,omitempty"`
}

// String describes the reason for a log line: the constraint and the
// member it names.
func (r FloorReason) String() string {
	switch {
	case r.TrustMode != "":
		return fmt.Sprintf("%s (trust_mode %q)", r.Constraint, r.TrustMode)
	case r.Type != "":
		return fmt.Sprintf("%s (type %q)", r.Constraint, r.Type)
	case r.Requirement != nil && r.Signer != nil:
		return fmt.Sprintf("%s (trust_requirements[%d].signers[%d])", r.Constraint, *r.Requirement, *r.Signer)
	}
	return r.Constraint
}

// FloorReasons returns every case in which the floor f makes the stored
// trust policy of cfg invalid, in the order a cycle checks them, and nil
// when it makes the policy invalid in none. no_requirements, each
// unknown_instance, and policy_rule apply only where the floor raises the
// layer's empty mode (floorRaisesMode). below_floor, each
// missing_required_type, and each signer_outside_floor apply in every mode.
// instances and def are the configured Sigstore instances and
// PODIUM_LAYER_TRUST_DEFAULT that the cycle reads, so for a layer the floor
// alone makes invalid the first reason is the constraint a cycle of the
// layer is refused with. f is a floor TrustFloors.Floor returned, whose
// mode the registry can read.
//
// Spec: §4.7.11 (Tenant trust floor, Policy that became invalid), §7.3.1 (Trust floor read)
func FloorReasons(cfg store.LayerConfig, f store.TrustFloor, instances TrustInstances, def string) []FloorReason {
	var out []FloorReason
	raised := floorRaisesMode(cfg.TrustMode, f.Mode, def)
	if raised {
		if len(cfg.TrustRequirements) == 0 {
			out = append(out, FloorReason{Constraint: ConstraintNoRequirements})
		}
		for _, p := range unknownInstanceSigners(cfg, instances) {
			out = append(out, FloorReason{Constraint: ConstraintUnknownInstance, Requirement: p.req(), Signer: p.sig()})
		}
	}
	if belowFloor(cfg.TrustMode, f.Mode) {
		out = append(out, FloorReason{Constraint: ConstraintBelowFloor, TrustMode: cfg.TrustMode})
	}
	for _, t := range missingFloorTypes(cfg, f) {
		out = append(out, FloorReason{Constraint: ConstraintMissingRequiredType, Type: t})
	}
	for _, p := range signersOutsideFloor(cfg, f) {
		out = append(out, FloorReason{Constraint: ConstraintSignerOutsideFloor, Requirement: p.req(), Signer: p.sig()})
	}
	// policy_rule is its own case, reported beside no_requirements and
	// unknown_instance rather than only where a cycle would reach the check.
	// CheckTrustPolicy with every instance known and an empty default skips
	// the two rules those cases report, so a refusal here is another rule.
	if raised && CheckTrustPolicy(cfg, everyInstance, "") != nil {
		out = append(out, FloorReason{Constraint: ConstraintPolicyRule})
	}
	return out
}

// everyInstance knows every Sigstore instance name, so CheckTrustPolicy
// applies no instance rule under it.
func everyInstance(string) bool { return true }

// floorRaisesMode reports whether the floor raises the layer's mode: the
// layer's trust_mode is empty, the floor's mode is warn or require, and the
// trust default is none, so the empty mode resolves above none because of
// the floor alone.
//
// Spec: §4.7.11 (Tenant trust floor)
func floorRaisesMode(own, floorMode, def string) bool {
	return own == "" && modeRank(floorMode) > 0 && (def == "" || def == TrustModeNone)
}

// belowFloor reports whether the stored mode own is an explicit mode below
// the floor's mode. An empty mode resolves to at least the floor's mode, and
// a stored mode the registry cannot read has no place in the order, so
// neither is below it.
//
// Spec: §4.7.11 (Tenant trust floor)
func belowFloor(own, floorMode string) bool {
	return own != "" && ValidTrustMode(own) && modeRank(own) < modeRank(floorMode)
}

// missingFloorTypes returns the types the floor requires that the layer's
// trust_require_types does not list, in the order of the floor.
func missingFloorTypes(cfg store.LayerConfig, f store.TrustFloor) []string {
	var out []string
	for _, t := range f.RequireTypes {
		if !slices.Contains(cfg.TrustRequireTypes, t) {
			out = append(out, t)
		}
	}
	return out
}

// signerPos is the position of a signer: its requirement in
// trust_requirements and its place in that requirement's signers.
type signerPos struct{ requirement, signer int }

func (p signerPos) req() *int { i := p.requirement; return &i }
func (p signerPos) sig() *int { j := p.signer; return &j }

// signersOutsideFloor returns the position of each signer of the policy, in
// its order, that matches no entry of the floor's signer list, a key-based
// signer included, and none when the list is empty.
func signersOutsideFloor(cfg store.LayerConfig, f store.TrustFloor) []signerPos {
	if len(f.Signers) == 0 {
		return nil
	}
	var out []signerPos
	for i, req := range cfg.TrustRequirements {
		for j, s := range req.Signers {
			if !floorAdmits(f.Signers, s) {
				out = append(out, signerPos{i, j})
			}
		}
	}
	return out
}

// unknownInstanceSigners returns the position of each certificate signer of
// the policy, in its order, whose instance the registry does not configure.
// A key-based signer names no instance, as the cycle reads it.
func unknownInstanceSigners(cfg store.LayerConfig, instances TrustInstances) []signerPos {
	var out []signerPos
	for i, req := range cfg.TrustRequirements {
		for j, s := range req.Signers {
			if !IsKeySigner(s) && !instances.known(s.Instance) {
				out = append(out, signerPos{i, j})
			}
		}
	}
	return out
}

// noRequirementText is the message of a mode above none with no
// requirement, naming what raised an empty mode.
func noRequirementText(own, mode, floorMode, def string) string {
	if own != "" {
		return fmt.Sprintf("trust_mode %s needs a requirement in trust_requirements", own)
	}
	source := "the tenant trust floor"
	if modeRank(def) > modeRank(floorMode) {
		source = "PODIUM_LAYER_TRUST_DEFAULT"
	}
	return fmt.Sprintf("trust_mode is empty and resolves to %s through %s, which needs a requirement in trust_requirements; add one or set trust_mode", mode, source)
}

// floorAdmits reports whether s matches an entry of entries.
func floorAdmits(entries []store.TrustFloorSigner, s store.TrustSigner) bool {
	for _, e := range entries {
		if FloorSignerMatches(s, e) {
			return true
		}
	}
	return false
}

// ownerIDHint names --trust-source-owner-id when an entry that the signer's
// issuer and instance meet names an owner identifier and the signer names
// none, which is the case of a derived binding under such a floor.
func ownerIDHint(entries []store.TrustFloorSigner, s store.TrustSigner) string {
	if s.SourceRepositoryOwnerID != "" {
		return ""
	}
	for _, e := range entries {
		if e.SourceRepositoryOwnerID != "" && e.Issuer == s.Issuer && instanceName(e.Instance) == instanceName(s.Instance) {
			return "; the floor names an owner identifier, which a signer names with --trust-source-owner-id (source_repository_owner_id)"
		}
	}
	return ""
}

// FloorSignerMatches reports whether the layer signer s matches the floor
// entry e: equal issuers, equal instances with an empty instance read as
// public-good, and for each member the entry names, the signer's matching
// member. An owner entry matches the signer's source_repository_owner, or a
// source_repository that is the owner followed by / and one path segment.
// A signer that sets any_source matches no entry that names an owner, an
// owner identifier, or an identity, and one that sets any_ref matches no
// entry that names a ref. The identity case holds because a shared signing
// workflow is issued one identity in every repository that calls it, so an
// any_source signer of it would admit content of any caller. Every
// comparison is byte for byte.
//
// Spec: §4.7.11 (Tenant trust floor)
func FloorSignerMatches(s store.TrustSigner, e store.TrustFloorSigner) bool {
	// A key-based signer names no issuer, and every entry names one.
	if IsKeySigner(s) || s.Issuer != e.Issuer || instanceName(s.Instance) != instanceName(e.Instance) {
		return false
	}
	if e.SourceRepositoryOwner != "" && (s.AnySource || !ownerMatches(s, e.SourceRepositoryOwner)) {
		return false
	}
	if e.SourceRepositoryOwnerID != "" && (s.AnySource || s.SourceRepositoryOwnerID != e.SourceRepositoryOwnerID) {
		return false
	}
	if e.SourceRepositoryRef != "" && (s.AnyRef || s.SourceRepositoryRef != e.SourceRepositoryRef) {
		return false
	}
	return e.Identity == "" || (!s.AnySource && s.Identity == e.Identity)
}

// ownerMatches reports whether s names owner: as its source_repository_owner,
// or through a source_repository that is owner followed by / and one path
// segment that holds no / and is neither . nor .., so a repository of
// another owner whose name begins with owner's, such as acme-tools under
// acme, does not match.
func ownerMatches(s store.TrustSigner, owner string) bool {
	if s.SourceRepositoryOwner == owner {
		return true
	}
	rest, ok := strings.CutPrefix(s.SourceRepository, owner+"/")
	return ok && rest != "" && rest != "." && rest != ".." && !strings.Contains(rest, "/")
}
