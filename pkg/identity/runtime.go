package identity

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/rsa"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode"

	"github.com/golang-jwt/jwt/v5"
)

// RuntimeKey is one (issuer, public key) pair registered with the
// registry per §6.3.2. The Algorithm field names the JWS algorithm the
// runtime signs with, one of RS256, RS384, RS512, ES256, ES384, ES512, EdDSA,
// and ML-DSA-87.
type RuntimeKey struct {
	Issuer    string
	Algorithm string
	Key       any // *rsa.PublicKey | *ecdsa.PublicKey | ed25519.PublicKey | *mldsa.PublicKey
}

// UntrustedRuntimeError reports that an injected session token failed
// verification (§6.3.2). It wraps ErrUntrustedRuntime so existing
// errors.Is checks keep working, and carries the token's issuer so the
// HTTP boundary can populate the §6.10 envelope's details.runtime_iss.
// Issuer is "" when the token was malformed before the issuer could be
// read.
type UntrustedRuntimeError struct {
	Issuer string
	Reason string
}

func (e *UntrustedRuntimeError) Error() string {
	if e.Issuer != "" {
		return fmt.Sprintf("identity: untrusted_runtime: %s: %s", e.Issuer, e.Reason)
	}
	return "identity: untrusted_runtime: " + e.Reason
}

// Unwrap lets errors.Is(err, ErrUntrustedRuntime) match an
// *UntrustedRuntimeError.
func (e *UntrustedRuntimeError) Unwrap() error { return ErrUntrustedRuntime }

// untrusted builds an *UntrustedRuntimeError for issuer with reason.
func untrusted(issuer, reason string) error {
	return &UntrustedRuntimeError{Issuer: issuer, Reason: reason}
}

// RuntimeKeyRegistry maps an issuer to its registered signing key.
// The registry consults this on every call to verify the injected
// JWT (§6.3.2).
type RuntimeKeyRegistry struct {
	mu   sync.RWMutex
	keys map[string]RuntimeKey
}

// NewRuntimeKeyRegistry returns an empty registry.
func NewRuntimeKeyRegistry() *RuntimeKeyRegistry {
	return &RuntimeKeyRegistry{keys: map[string]RuntimeKey{}}
}

// RuntimeKeyVerifierStore is the runtime-key registry surface the server
// boot consumes once the trusted key set has been loaded from operator
// configuration (§6.3.2): the request-time JWT verifier, plus the key set
// the boot guard inspects to decide whether the deployment can verify any
// runtime. Registration stays on the concrete registry types, because the
// key set is populated by the CLI writer and the file loader rather than
// at request time. Both the in-memory RuntimeKeyRegistry and the
// file-persisted variant satisfy it.
type RuntimeKeyVerifierStore interface {
	All() []RuntimeKey
	JWTVerifier(audiences []string, clock func() jwt.NumericDate, opts ...ClaimOption) func(string) (Identity, error)
}

// Register adds or replaces a runtime's key.
func (r *RuntimeKeyRegistry) Register(rk RuntimeKey) error {
	if rk.Issuer == "" {
		return errors.New("runtime: issuer required")
	}
	if rk.Algorithm == "" {
		return errors.New("runtime: algorithm required")
	}
	if rk.Key == nil {
		return errors.New("runtime: key required")
	}
	switch rk.Key.(type) {
	case *rsa.PublicKey, *ecdsa.PublicKey, ed25519.PublicKey, *mldsa.PublicKey:
	default:
		return fmt.Errorf("runtime: unsupported key type %T", rk.Key)
	}
	// Spec: §6.3.2 (Runtime key algorithms) — a key below the identity key
	// minimum never enters the trusted set, whichever path registers it.
	if err := CheckKeyMinimum(rk.Algorithm, rk.Key); err != nil {
		return fmt.Errorf("runtime: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.keys[rk.Issuer] = rk
	return nil
}

// All returns every registered runtime key in deterministic
// insertion-order-independent order (sorted by issuer).
func (r *RuntimeKeyRegistry) All() []RuntimeKey {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]RuntimeKey, 0, len(r.keys))
	issuers := make([]string, 0, len(r.keys))
	for iss := range r.keys {
		issuers = append(issuers, iss)
	}
	// stable order for tests
	for i := 0; i < len(issuers)-1; i++ {
		for j := i + 1; j < len(issuers); j++ {
			if issuers[j] < issuers[i] {
				issuers[i], issuers[j] = issuers[j], issuers[i]
			}
		}
	}
	for _, iss := range issuers {
		out = append(out, r.keys[iss])
	}
	return out
}

// Lookup returns the key for issuer or false when unregistered.
func (r *RuntimeKeyRegistry) Lookup(issuer string) (RuntimeKey, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	k, ok := r.keys[issuer]
	return k, ok
}

// JWTVerifier returns the verifier closure for InjectedSessionToken.
//
// audiences is the accepted-audience set the registry answers to, formed by
// NormalizeAudiences, and a token verifies when its aud claim carries at
// least one member (§6.3.3). clock is optional; when nil the verifier uses
// the system clock. claimOpts set the claim-recording rules, such as
// AcceptUnverifiedEmail.
func (r *RuntimeKeyRegistry) JWTVerifier(audiences []string, clock func() jwt.NumericDate, claimOpts ...ClaimOption) func(string) (Identity, error) {
	accepted := NormalizeAudiences(audiences)
	return func(raw string) (Identity, error) {
		if raw == "" {
			return Identity{}, untrusted("", "empty token")
		}
		// First parse without verification to discover the issuer.
		parsed, _, err := jwt.NewParser().ParseUnverified(raw, jwt.MapClaims{})
		if err != nil {
			return Identity{}, untrusted("", err.Error())
		}
		claims, ok := parsed.Claims.(jwt.MapClaims)
		if !ok {
			return Identity{}, untrusted("", "claims missing")
		}
		issuer, _ := claims["iss"].(string)
		if issuer == "" {
			return Identity{}, untrusted("", "iss missing")
		}
		runtime, ok := r.Lookup(issuer)
		if !ok {
			// §6.3.2 / §6.9: "Without a registered signing key, the registry
			// rejects with auth.untrusted_runtime."
			return Identity{}, untrusted(issuer, "issuer is not a registered runtime")
		}

		// §6.3.2 lists aud ("registry endpoint") among the claims the registry
		// verifies on every call. The audience is the registry's own endpoint,
		// so without one configured the verifier cannot validate aud and must
		// fail closed: a runtime signing key is a shared trust anchor, so an
		// unvalidated aud is a cross-registry token-confusion surface. This
		// rejection is load-bearing rather than defense in depth:
		// jwt.WithAudience over an empty slice leaves the validator's expected
		// set empty, and the validator then skips the aud check entirely, so a
		// verifier with no configured audience would accept a token carrying no
		// aud at all. The §13.12 config.injected_token_audience_unset startup
		// guard should already have refused boot; this rejection is what keeps
		// the claim verified if one ever gets past it. With the set non-empty,
		// jwt.WithAudience requires the aud claim to be present and to carry at
		// least one accepted value (a missing aud is rejected as a
		// required-claim error). (spec: §6.3.2, §6.3.3)
		if len(accepted) == 0 {
			return Identity{}, untrusted(issuer, "registry audience is not configured; the required aud claim cannot be verified")
		}
		opts := []jwt.ParserOption{
			jwt.WithIssuer(issuer),
			jwt.WithValidMethods([]string{runtime.Algorithm}),
			jwt.WithExpirationRequired(),
			jwt.WithAudience(accepted...),
		}
		if clock != nil {
			opts = append(opts, jwt.WithTimeFunc(func() (out jwtTime) {
				nd := clock()
				return jwtTime(nd.Time)
			}))
		}
		_, err = jwt.NewParser(opts...).Parse(raw, func(token *jwt.Token) (any, error) {
			if token.Method.Alg() != runtime.Algorithm {
				return nil, fmt.Errorf("alg %q != registered %q",
					token.Method.Alg(), runtime.Algorithm)
			}
			return runtime.Key, nil
		})
		if err != nil {
			if errors.Is(err, jwt.ErrTokenExpired) {
				return Identity{}, fmt.Errorf("%w: %v", ErrTokenExpired, err)
			}
			return Identity{}, untrusted(issuer, err.Error())
		}

		// act and sub are required per §6.3.2. §6.3.2 describes act as
		// "actor (the runtime itself)", and iss as the "runtime identifier
		// (must match a registered runtime)", so a conforming token names
		// the same runtime in both. Reject a token whose act does not
		// identify the verified runtime. The RFC 8693 nested object form
		// ({"act": {"sub": <runtime>}}) and the bare-string form are both
		// accepted. (spec: §6.3.2)
		if err := validateActor(claims["act"], issuer); err != nil {
			return Identity{}, untrusted(issuer, err.Error())
		}
		var names claimNames
		for _, opt := range claimOpts {
			opt(&names)
		}
		id, err := claimIdentity(claims, names)
		if err != nil {
			return Identity{}, untrusted(issuer, err.Error())
		}
		return id, nil
	}
}

// claimNames names the claims the caller's subject and group membership are
// read from (§6.3.1). An empty field selects the default key: "sub" for the
// subject and "groups" for group membership. The oidc-jwt verifier fills both
// from configuration (§6.3.3); the §6.3.2 runtime verifier passes the zero
// value, so it reads the default keys. AcceptUnverifiedEmail records the email
// claim whatever email_verified holds (§13.12 PODIUM_ACCEPT_UNVERIFIED_EMAIL);
// both verifiers set it through ClaimOption.
type claimNames struct {
	Subject               string
	Groups                string
	AcceptUnverifiedEmail bool
}

// ClaimOption sets a rule a request-time JWT verifier applies when it records
// the caller's claims. The oidc-jwt verifier takes it through
// WithClaimOptions and the §6.3.2 runtime verifier through JWTVerifier.
type ClaimOption func(*claimNames)

// AcceptUnverifiedEmail makes the verifier record the token's email claim as
// the caller's verified email whatever its email_verified claim holds (§4.6,
// §13.12 PODIUM_ACCEPT_UNVERIFIED_EMAIL). Without it, an email the identity
// provider did not mark verified is not recorded, so it matches no users:
// entry and no SCIM member name.
func AcceptUnverifiedEmail(accept bool) ClaimOption {
	return func(n *claimNames) { n.AcceptUnverifiedEmail = accept }
}

// EmailVerified reports whether the email_verified claim marks the email
// verified (§4.6): the JSON boolean true, or the string "true" that some
// identity providers emit. Every other value, an absent claim included, is
// unverified. It is exported so a client that shows a decoded token, such as
// `podium login`, applies the rule the registry applies.
func EmailVerified(v any) bool {
	switch b := v.(type) {
	case bool:
		return b
	case string:
		return b == "true"
	default:
		return false
	}
}

// claimIdentity builds the §6.3.1 caller Identity from the standard claim set
// shared by the runtime-key verifier (§6.3.2) and the oidc-jwt verifier
// (§6.3.3): the required subject claim named by names.Subject (default "sub"),
// plus email, org_id, the group claim named by names.Groups (default "groups"),
// and the fine-grained "podium:*" scope claims (both the RFC 6749
// space-delimited "scope" and the Azure-style "scp", in string or array form).
// The email is recorded only when email_verified marks it verified, unless
// names.AcceptUnverifiedEmail is set (§4.6). The subject claim is read exactly, with no fallback to another key, so a
// token that does not carry the named claim is rejected. The group claim is
// read in the array form, where each string element is one group, and in the
// single-string form an IdP emits for a caller in exactly one group, where the
// whole value is one group name and is not split on any separator.
// claimIdentity returns an error naming the missing claim so each verifier
// wraps it in its provider-specific untrusted error (auth.untrusted_runtime or
// auth.untrusted_token).
func claimIdentity(claims jwt.MapClaims, names claimNames) (Identity, error) {
	subKey := DefaultSubjectClaim
	if names.Subject != "" {
		subKey = names.Subject
	}
	sub, _ := claims[subKey].(string)
	if sub == "" {
		return Identity{}, fmt.Errorf("%s claim missing", subKey)
	}
	id := Identity{Sub: sub, IsAuthenticated: true}
	// Spec: §4.6 — the email counts toward users: and SCIM member matching
	// only when the identity provider verified it, because an unverified
	// address is one its holder has not shown they control.
	if email, ok := claims["email"].(string); ok && (names.AcceptUnverifiedEmail || EmailVerified(claims["email_verified"])) {
		id.Email = email
	}
	if org, ok := claims["org_id"].(string); ok {
		id.OrgID = org
	}
	groupsKey := DefaultGroupsClaim
	if names.Groups != "" {
		groupsKey = names.Groups
	}
	id.Groups = GroupsFromClaim(claims[groupsKey])
	id.Scopes = scopesFromClaims(claims)
	return id, nil
}

// GroupsFromClaim reads a decoded group claim value as group names: the
// array form, where each string element is one group, and the single-string
// form an IdP emits for a caller in exactly one group, where the whole value
// is one group name and is not split on any separator. It drops an element
// that is not a string and a value usableGroup rejects, and returns nil for
// any other type. It is exported so a client that shows a decoded token, such
// as `podium login`, reads groups the way the registry's verifiers do.
//
// Spec: §6.3.1, §6.3.3, §7.7
func GroupsFromClaim(v any) []string {
	var groups []string
	switch g := v.(type) {
	case string:
		if usableGroup(g) {
			groups = append(groups, g)
		}
	case []any:
		for _, e := range g {
			if s, ok := e.(string); ok && usableGroup(s) {
				groups = append(groups, s)
			}
		}
	}
	return groups
}

// usableGroup reports whether a group value may enter an Identity: it is not
// empty and holds no control character. A visibility entry cannot name a
// group with a control character, so such a value grants nothing a stored
// layer could grant, and dropping it keeps a caller from holding a name the
// registry reserves for internal use.
//
// Spec: §6.3.3
func usableGroup(g string) bool {
	return g != "" && strings.IndexFunc(g, unicode.IsControl) < 0
}

// validateActor checks that the act claim identifies the runtime named by
// issuer (§6.3.2: act is "the runtime itself"). It accepts the bare-string
// form (act: "<runtime>") and the RFC 8693 nested form
// (act: {"sub": "<runtime>"}). A missing or mismatched actor is an error.
func validateActor(act any, issuer string) error {
	switch v := act.(type) {
	case nil:
		return errors.New("act claim missing")
	case string:
		if v == "" {
			return errors.New("act claim missing")
		}
		if v != issuer {
			return fmt.Errorf("act %q does not identify the runtime %q", v, issuer)
		}
		return nil
	case map[string]any:
		// RFC 8693 actor object: the actor's identifier is its sub.
		sub, _ := v["sub"].(string)
		if sub == "" {
			return errors.New("act object missing sub")
		}
		if sub != issuer {
			return fmt.Errorf("act sub %q does not identify the runtime %q", sub, issuer)
		}
		return nil
	default:
		return fmt.Errorf("act claim has unexpected type %T", act)
	}
}

// scopesFromClaims collects OAuth scope grants from the "scope" (RFC 6749,
// space-delimited string) and "scp" (Azure-style) claims, accepting either
// the string or array encoding. Order is preserved and duplicates are kept;
// callers parse "podium:*" entries (§6.3.1).
func scopesFromClaims(claims jwt.MapClaims) []string {
	var out []string
	add := func(raw any) {
		switch v := raw.(type) {
		case string:
			out = append(out, strings.Fields(v)...)
		case []any:
			// Spec: §6.3.1 — an array element is split on white space as
			// the string form is, so a podium: scope inside an element that
			// carries several space-delimited scopes, or leading white
			// space, still narrows the caller.
			for _, e := range v {
				if s, ok := e.(string); ok {
					out = append(out, strings.Fields(s)...)
				}
			}
		}
	}
	add(claims["scope"])
	add(claims["scp"])
	return out
}
