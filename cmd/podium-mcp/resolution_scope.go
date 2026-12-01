package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/lennylabs/podium/internal/revmark"
	"github.com/lennylabs/podium/pkg/identity"
)

// anonymousScope is the credential scope of a call that presents no
// credential.
const anonymousScope = "anonymous"

// refreshVolatileClaims are the JWT claims that change when an identity
// provider refreshes a token for the same identity. They are left out of the
// credential scope, so a refreshed token keeps its resolutions; every other
// claim enters it.
//
// Spec: §6.5 (Resolution cache)
var refreshVolatileClaims = []string{"exp", "iat", "nbf", "jti", "auth_time", "nonce", "at_hash", "c_hash", "uti", "rh", "aio"}

// credentialScope names the identity tok presents. A JWT is named by the
// digest of its claim set without refreshVolatileClaims, read without
// verification: the MCP server never verifies its own credential, and the
// registry may decide on any claim, such as a read scope, the email, the
// groups, or a configured subject claim, so every stable claim separates two
// identities. A forged token gains nothing a party with access to the cache
// directory does not already hold, because such a party reads the content
// cache directly. Any other credential is named by its own digest, and no
// credential is anonymousScope.
//
// Spec: §6.5 (Resolution cache)
func credentialScope(tok string) string {
	if tok == "" {
		return anonymousScope
	}
	if payload, ok := decodeJWTPayload(tok); ok {
		var claims map[string]any
		if json.Unmarshal(payload, &claims) == nil && claims != nil {
			for _, c := range refreshVolatileClaims {
				delete(claims, c)
			}
			// json.Marshal writes map keys in sorted order at every level,
			// so the encoding is canonical for a given claim set.
			canonical, err := json.Marshal(claims)
			if err == nil {
				sum := sha256.Sum256(canonical)
				return "jwt\x00" + hex.EncodeToString(sum[:])
			}
		}
	}
	sum := sha256.Sum256([]byte(tok))
	return "opaque\x00" + hex.EncodeToString(sum[:])
}

// scopeForCredential returns the §6.5 resolution-cache scope of a call that
// presents tok: a digest of the normalized registry URL, the PODIUM_TENANT_ID
// header the bridge sends, and credentialScope(tok).
//
// Spec: §6.5 (Resolution cache)
func (s *mcpServer) scopeForCredential(tok string) string {
	h := sha256.New()
	for _, part := range []string{revmark.NormalizeRegistry(s.cfg.registry), s.cfg.tenantID, credentialScope(tok)} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// loginVolatileClaims are the JWT claims that describe one sign-in or one
// request rather than the end user, so they change when the same end user
// logs in again: the session ID (sid, and Keycloak's session_state), the
// authentication context and methods (acr, amr, and AD FS's authmethod),
// Cognito's per-authentication event_id and origin_jti, and Entra ID's
// signin_state and the client IP address ipaddr. The revision-mark account
// leaves them out beside refreshVolatileClaims, so a token from a new login
// keeps the user's marks. None of them can name the subject the registry
// reads (§6.3.3).
//
// Spec: §6.5 (Revision marks)
var loginVolatileClaims = []string{"sid", "session_state", "acr", "amr", "event_id", "origin_jti", "signin_state", "ipaddr", "authmethod"}

// markAccount names the account tok presents for the §6.5 revision marks. A
// JWT is named by the digest of its claims without refreshVolatileClaims and
// loginVolatileClaims, read without verification. Every other claim enters
// the digest, so the account covers whichever claim the registry reads as the
// caller's subject, `sub` or the claim PODIUM_OAUTH_SUBJECT_CLAIM names, which
// the MCP server cannot know; two callers the registry tells apart therefore
// never share marks. Any other credential is its credentialScope. A
// credential copying another end user's claims reaches that user's marks only
// through an MCP server whose configuration and cache directory the party
// controls.
//
// Spec: §6.5 (Revision marks)
func markAccount(tok string) string {
	if payload, ok := decodeJWTPayload(tok); ok {
		var claims map[string]any
		if json.Unmarshal(payload, &claims) == nil && claims != nil {
			for _, c := range refreshVolatileClaims {
				delete(claims, c)
			}
			for _, c := range loginVolatileClaims {
				delete(claims, c)
			}
			// json.Marshal writes map keys in sorted order at every level,
			// so the encoding is canonical for a given claim set.
			canonical, err := json.Marshal(claims)
			if err == nil {
				sum := sha256.Sum256(canonical)
				return "account\x00" + hex.EncodeToString(sum[:])
			}
		}
	}
	return credentialScope(tok)
}

// opaqueScopePrefix and accountScopePrefix lead a revision-mark scope, so
// the cap can delete the marks of opaque credentials first.
const (
	opaqueScopePrefix  = "o"
	accountScopePrefix = "a"
)

// opaqueMarkScope reports whether scope is the revision-mark scope of an
// opaque credential.
func opaqueMarkScope(scope string) bool {
	return strings.HasPrefix(scope, opaqueScopePrefix)
}

// markScopeForCredential returns the §6.5 revision-mark scope of a call that
// presents tok: opaqueScopePrefix for an opaque credential, whose every value
// is a new account, and accountScopePrefix otherwise, followed by a digest of
// the normalized registry URL, the PODIUM_TENANT_ID header the bridge sends,
// and markAccount(tok).
//
// Spec: §6.5 (Revision marks)
func (s *mcpServer) markScopeForCredential(tok string) string {
	account := markAccount(tok)
	kind := accountScopePrefix
	if strings.HasPrefix(account, "opaque\x00") {
		kind = opaqueScopePrefix
	}
	h := sha256.New()
	for _, part := range []string{revmark.NormalizeRegistry(s.cfg.registry), s.cfg.tenantID, account} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return kind + hex.EncodeToString(h.Sum(nil)[:16])
}

// callScope is the pair of §6.5 scopes of one registry call, both computed
// from the credential the call sent: cache keys the resolution index, and
// mark keys the revision mark and the session reference.
type callScope struct {
	cache string
	mark  string
}

// scopesOf returns the scopes of req from the credential it carries.
func (s *mcpServer) scopesOf(req *http.Request) callScope {
	cred := sentCredential(req)
	return callScope{cache: s.resolutions.writeScope(cred), mark: s.resolutions.markScope(cred)}
}

// lookupScope returns the scope a lookup reads under: that of the credential
// the next registry call would present. It reports false when that credential
// cannot be read, and the lookup then misses rather than read another scope.
//
// Spec: §6.5 (Resolution cache)
func (s *mcpServer) lookupScope() (string, bool) {
	tok, ok := s.storedCredential()
	if !ok {
		return "", false
	}
	return s.scopeForCredential(tok), true
}

// sentCredential returns the bearer credential req carries, "" for none.
func sentCredential(req *http.Request) string {
	return strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
}

// storedCredential returns the credential the next registry call would
// present, without acquiring one: the injected token, or the keychain token of
// oauth-device-code even when it has expired, because its claims still name
// the account. It never starts the device flow or a refresh, so a cache-only
// load stays offline. It reports false when the keychain refuses the read; a
// missing entry is no credential, which is the anonymous scope.
func (s *mcpServer) storedCredential() (string, bool) {
	if (s.cfg.identityProvider == "oauth-device-code" || s.cfg.identityProvider == "") && s.cfg.oauthAuthEndpoint != "" {
		if s.tokens == nil {
			return "", true
		}
		tok, err := s.tokens.Load(s.cfg.registry)
		switch {
		case errors.Is(err, identity.ErrTokenNotFound):
			return "", true
		case err != nil:
			return "", false
		}
		return tok, true
	}
	return s.currentToken(), true
}
