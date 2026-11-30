package e2e

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// oidcEmailServer boots the oidc-jwt fixture with extraEnv and puts the SCIM
// user alice@acme.com into the engineering group, so the engineering layer is
// reachable through the caller's email alone.
func oidcEmailServer(t *testing.T, idp *oidcTestIdP, extraEnv ...string) *serverProc {
	t.Helper()
	const scimToken = "oidcjwt-email-scim"
	srv := gwOIDCServer(t, idp, []string{oidcAudience}, append([]string{"PODIUM_SCIM_TOKENS=" + scimToken}, extraEnv...)...)
	st, body := oidcSCIMDo(t, http.MethodPost, srv.BaseURL+"/scim/v2/Users",
		scimToken, "application/scim+json", oidcSCIMUserBody("alice@acme.com"))
	if st != http.StatusCreated {
		t.Fatalf("SCIM create user = %d, want 201\nbody: %s\nlog:\n%s", st, body, srv.log())
	}
	var user struct{ ID string }
	if err := json.Unmarshal(body, &user); err != nil {
		t.Fatalf("decode SCIM user: %v (body=%s)", err, body)
	}
	st, body = oidcSCIMDo(t, http.MethodPost, srv.BaseURL+"/scim/v2/Groups",
		scimToken, "application/scim+json", oidcSCIMGroupBody("engineering", []string{user.ID}))
	if st != http.StatusCreated {
		t.Fatalf("SCIM create group = %d, want 201\nbody: %s", st, body)
	}
	return srv
}

// Spec: §4.6, §13.12 — under oidc-jwt, the spawned registry matches a token's
// email against SCIM member names only when the token marks it verified, and
// PODIUM_ACCEPT_UNVERIFIED_EMAIL=true, read by the boot sequence, records it
// whatever email_verified holds. The token's subject names no member, so the
// email is the only route to the engineering layer.
func TestOIDCJWT_AcceptUnverifiedEmail(t *testing.T) {
	requireCustomTrustStore(t)
	idp := startOIDCTestIdP(t, "")
	unverified := idp.token(t, jwt.MapClaims{
		"iss":   idp.srv.URL,
		"aud":   oidcAudience,
		"sub":   "auth0|alice",
		"email": "alice@acme.com",
		"exp":   time.Now().Add(time.Hour).Unix(),
	})

	strict := oidcEmailServer(t, idp)
	if st, body := gwHeaderGet(t, strict.BaseURL+"/v1/load_artifact?id=secret", bearer(unverified)); st != 404 {
		t.Errorf("default registry: unverified email load engineering secret = %d, want 404\nbody: %s", st, body)
	}

	lenient := oidcEmailServer(t, idp, "PODIUM_ACCEPT_UNVERIFIED_EMAIL=true")
	if st, body := gwHeaderGet(t, lenient.BaseURL+"/v1/load_artifact?id=secret", bearer(unverified)); st != 200 {
		t.Errorf("PODIUM_ACCEPT_UNVERIFIED_EMAIL=true: unverified email load engineering secret = %d, want 200\nbody: %s\nlog:\n%s", st, body, lenient.log())
	}
}
