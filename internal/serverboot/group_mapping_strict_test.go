package serverboot

import (
	"net/http"
	"testing"

	"github.com/lennylabs/podium/pkg/identity"
)

// Spec: §6.3.1, §13.12 — under PODIUM_IDP_GROUP_MAPPING_STRICT, the table
// LoadConfig builds drops a group claim value with no entry before §4.6
// visibility evaluation, so an oidc-jwt token whose raw group claim equals a
// mapped group name does not reach that group's layer, while the mapped claim
// value does. Without the setting the raw value passes through and admits.
func TestGroupMappingStrict_UnmappedClaimDoesNotAdmit(t *testing.T) {
	idp := newJWKSIdP(t)
	verifier := identity.NewOIDCVerifier(idp.issuer(), gwAudiences, 0)
	load := func(mapping *identity.IdpGroupMapping, group string) int {
		ts := gatewayServer(t, oidcJWTVerifier(verifier, "", mapping, false))
		code, _ := loadArtifact(t, ts.URL, "eng/secret", bearer(idp.sign(t, gwClaims(idp.issuer(), "eve", []string{group}))))
		return code
	}

	passThrough := gmConfig(t, "00gENGINEERINGOID=engineering", true).idpGroupMapping
	if code := load(passThrough, "engineering"); code != http.StatusOK {
		t.Fatalf("pass-through table: raw engineering claim load = %d, want 200", code)
	}

	t.Setenv("PODIUM_IDP_GROUP_MAPPING_STRICT", "true")
	strict := gmConfig(t, "00gENGINEERINGOID=engineering", true).idpGroupMapping
	if code := load(strict, "engineering"); code != http.StatusNotFound {
		t.Errorf("strict table: raw engineering claim load = %d, want 404", code)
	}
	if code := load(strict, "00gENGINEERINGOID"); code != http.StatusOK {
		t.Errorf("strict table: mapped claim load = %d, want 200", code)
	}
}

// Spec: §6.3.1, §13.12 — a strict mapping with no entries fails closed at the
// verifier: the verifier applies it and every claim value is dropped, so a
// raw claim naming the layer's group does not admit.
func TestGroupMappingStrict_NoEntriesFailsClosedAtTheVerifier(t *testing.T) {
	t.Parallel()
	idp := newJWKSIdP(t)
	verifier := identity.NewOIDCVerifier(idp.issuer(), gwAudiences, 0)
	var none *identity.IdpGroupMapping
	ts := gatewayServer(t, oidcJWTVerifier(verifier, "", none.WithStrict(true), false))
	token := bearer(idp.sign(t, gwClaims(idp.issuer(), "eve", []string{"engineering"})))
	if code, _ := loadArtifact(t, ts.URL, "eng/secret", token); code != http.StatusNotFound {
		t.Errorf("strict mapping with no entries: raw engineering claim load = %d, want 404", code)
	}
}
