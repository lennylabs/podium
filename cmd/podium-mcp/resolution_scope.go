package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/lennylabs/podium/internal/revmark"
)

// anonymousScope is the credential scope of a call that presents no
// credential.
const anonymousScope = "anonymous"

// credentialClaims are the claims of a JWT credential that name the identity
// the registry resolves from it.
type credentialClaims struct {
	Iss   string `json:"iss"`
	Sub   string `json:"sub"`
	OrgID string `json:"org_id"`
}

// tokenClaims reads the issuer, subject, and organization claims of a JWT
// without verifying it. The MCP server never verifies its own credential; the
// registry does. The claims only scope the resolution cache, so a forged token
// gains nothing a party with access to the cache directory does not already
// hold: such a party reads the content cache directly.
func tokenClaims(tok string) (credentialClaims, bool) {
	payload, ok := decodeJWTPayload(tok)
	if !ok {
		return credentialClaims{}, false
	}
	var c credentialClaims
	if err := json.Unmarshal(payload, &c); err != nil || c.Sub == "" {
		return credentialClaims{}, false
	}
	return c, true
}

// credentialScope names the identity tok presents. A JWT with a subject is
// named by its issuer, subject, and organization, so a refreshed token for the
// same identity keeps its scope. Any other credential is named by its own
// digest, and no credential is anonymousScope.
//
// Spec: §6.5 (Resolution cache)
func credentialScope(tok string) string {
	if tok == "" {
		return anonymousScope
	}
	if c, ok := tokenClaims(tok); ok {
		return "jwt\x00" + c.Iss + "\x00" + c.Sub + "\x00" + c.OrgID
	}
	sum := sha256.Sum256([]byte(tok))
	return "opaque\x00" + hex.EncodeToString(sum[:])
}

// resolutionScope returns the §6.5 resolution-cache scope of the current call:
// a digest of the normalized registry URL, the PODIUM_TENANT_ID header the
// bridge sends, and the identity of the credential it presents. A resolution
// recorded under another scope is a miss, so one identity's resolutions never
// answer another's load, in any cache mode or in the degraded-network
// fallback, even when both use one cache directory.
//
// Spec: §6.5 (Resolution cache)
func (s *mcpServer) resolutionScope() string {
	h := sha256.New()
	for _, part := range []string{
		revmark.NormalizeRegistry(s.cfg.registry), s.cfg.tenantID, credentialScope(s.storedCredential()),
	} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// storedCredential returns the credential the next registry call would
// present, without acquiring one: the injected token, or the keychain token of
// oauth-device-code even when it has expired, because its claims still name
// the account. It never starts the device flow or a refresh, so a cache-only
// load stays offline.
func (s *mcpServer) storedCredential() string {
	if (s.cfg.identityProvider == "oauth-device-code" || s.cfg.identityProvider == "") && s.cfg.oauthAuthEndpoint != "" {
		if s.tokens == nil {
			return ""
		}
		tok, err := s.tokens.Load(s.cfg.registry)
		if err != nil {
			return ""
		}
		return tok
	}
	return s.currentToken()
}
