package cryptoprofile

import (
	"errors"
	"sort"
	"strings"
)

// Codes of the §6.10 errors the profile adds.
const (
	CodeConfigViolation      = "config.crypto_profile_violation"
	CodeMaterializeViolation = "materialize.crypto_profile_violation"
)

// ErrViolation marks a startup refusal of the profile, so errors.Is tells it
// from every other start refusal.
var ErrViolation = errors.New(CodeConfigViolation)

// Violation is one use of cryptography that the profile refuses in a
// process's own configuration.
type Violation struct {
	// Surface is the surface the use belongs to.
	Surface Surface
	// Setting names the setting or the file that holds the use, such as
	// PODIUM_SIGN_KEY_PATH or a declared layer.
	Setting string
	// Detail states what the profile refuses, such as "holds an Ed25519
	// signing key".
	Detail string
	// Entry is the exception entry that admits the use, such as signing or
	// identity:cnsa1.
	Entry string
}

// Violations collects every violation a startup evaluation finds.
type Violations []Violation

// Check appends a violation when the settings do not admit class c on the
// violation's surface. Entry defaults to the entry that admits c: the bare
// surface name, or surface:cnsa1 for a CNSA 1.0 algorithm on a surface that
// takes that level.
func (v *Violations) Check(s Settings, c Class, violation Violation) {
	if s.Admits(violation.Surface, c) {
		return
	}
	if violation.Entry == "" {
		violation.Entry = string(violation.Surface)
		if c == ClassCNSA1 && violation.Surface.AllowsCNSA1() {
			violation.Entry += ":cnsa1"
		}
	}
	*v = append(*v, violation)
}

// Surfaces lists the surfaces of the violations once each, in the order of
// the §13.12 table, which is the details.surfaces of the §6.10 envelope.
func (v Violations) Surfaces() []Surface {
	seen := map[Surface]bool{}
	var out []Surface
	for _, x := range v {
		if !seen[x.Surface] {
			seen[x.Surface] = true
			out = append(out, x.Surface)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].index() < out[j].index() })
	return out
}

// Err returns the config.crypto_profile_violation refusal that lists every
// violation, or nil when there is none. The message names, for each
// violation, its surface, the setting or file that holds it, what the
// profile refuses, and the entry that admits it.
//
// Spec: §6.10 (config.crypto_profile_violation), §13.12 (Evaluation)
func (v Violations) Err() error {
	if len(v) == 0 {
		return nil
	}
	ordered := append(Violations(nil), v...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Surface.index() < ordered[j].Surface.index() })
	parts := make([]string, len(ordered))
	for i, x := range ordered {
		parts[i] = string(x.Surface) + ": " + x.Setting + " " + x.Detail + " (entry: " + x.Entry + ")"
	}
	return &ViolationError{Violations: ordered, message: CodeConfigViolation + ": the cnsa2 profile refuses this configuration: " + strings.Join(parts, "; ") + "; change each use to a CNSA 2.0 algorithm, or add the named entries to " + EnvExceptions}
}

// ViolationError is the config.crypto_profile_violation refusal. It wraps
// ErrViolation.
type ViolationError struct {
	Violations Violations
	message    string
}

// Error returns the refusal message.
func (e *ViolationError) Error() string { return e.message }

// Unwrap returns ErrViolation.
func (e *ViolationError) Unwrap() error { return ErrViolation }

// SurfaceError is a refusal of the cnsa2 profile at use, which names its
// surface. Every use refusal implements it, so a consumer reports any of
// them as materialize.crypto_profile_violation with details.surface.
type SurfaceError interface {
	error
	ProfileSurface() Surface
}

// UseError is a refusal of the cnsa2 profile at use other than a TLS
// session: a delivery record version, a content pin, or an attestation
// bundle.
//
// Spec: §6.10 (materialize.crypto_profile_violation), §13.12 (Evaluation)
type UseError struct {
	Surface Surface
	// Detail states what the profile refused and the entry that admits it.
	Detail string
}

// Error leads with the materialize.crypto_profile_violation code.
func (e *UseError) Error() string { return CodeMaterializeViolation + ": " + e.Detail }

// ProfileSurface returns the surface of the refusal.
func (e *UseError) ProfileSurface() Surface { return e.Surface }

// UseSurface returns the surface of the use refusal in err's chain.
func UseSurface(err error) (Surface, bool) {
	var se SurfaceError
	if errors.As(err, &se) {
		return se.ProfileSurface(), true
	}
	return "", false
}
