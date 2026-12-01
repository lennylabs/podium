package e2e

// End-to-end coverage for §6.3.1 SCIM-resolved group membership driving layer
// visibility. The registry resolves group membership registry-side via SCIM
// 2.0 push and maintains a (user_id -> groups) directory; the §4.6 visibility
// evaluator expands a layer's `groups:` filter by calling MembersOf on that
// directory. This test pushes a user and a group over the SCIM endpoint, then
// proves a verified caller whose token does NOT itself carry the group claim
// still sees a groups-restricted layer because SCIM membership grants it. A
// removal case (the member is taken out of the SCIM group) revokes that
// visibility.
//
// This fills the gap left by the existing SCIM endpoint tests, which assert
// CRUD status codes but annotate that membership-driven visibility "requires
// verified JWT tokens; not exercisable". The injected-session-token path makes
// it exercisable.
//
// Helpers/identifiers here are prefixed scimvis* so they do not collide with
// sibling auth tests in package e2e.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const scimvisToken = "scimvis-bearer"

// scimvisStartServer boots a standalone registry in injected-session-token
// mode with SCIM mounted (PODIUM_SCIM_TOKENS) and a single layer whose
// visibility is restricted to the named group. Setting PODIUM_SCIM_TOKENS is
// what wires WithGroupResolver(scimStore.MembersOf), so the group filter is
// resolved through the SCIM directory.
func scimvisStartServer(t *testing.T, home, groupName, pemPath string, extraEnv ...string) (*serverProc, string) {
	t.Helper()
	layerRoot := writeRegistry(t, map[string]string{
		"engineering/runbook/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: engineering runbook\n---\n\nbody\n",
	})
	cfgPath := filepath.Join(home, "registry.yaml")
	cfg := "" +
		"registry:\n" +
		"  layers:\n" +
		"    - id: eng\n" +
		"      source:\n" +
		"        local:\n" +
		"          path: " + layerRoot + "\n" +
		"      visibility:\n" +
		"        groups: [" + groupName + "]\n"
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		t.Fatalf("write registry.yaml: %v", err)
	}
	srv := startServerArgs(t, append([]string{
		"HOME=" + home,
		"PODIUM_CONFIG_FILE=" + cfgPath,
		"PODIUM_INGEST_OFFLINE=true",
		"PODIUM_IDENTITY_PROVIDER=injected-session-token",
		"PODIUM_OAUTH_AUDIENCE=" + injAudience,
		"PODIUM_RUNTIME_KEYS_PATH=" + injSeedRuntimeKeys(t, pemPath),
		"PODIUM_SCIM_TOKENS=" + scimvisToken,
	}, extraEnv...), "serve", "--standalone")
	return srv, cfgPath
}

// scimvisPushUser creates a SCIM user with the given userName and returns its
// server-assigned id. MembersOf returns userNames, and the §4.6 evaluator
// matches each against the token sub or email, so userName must equal the sub
// (or email) of the token the caller later mints.
func scimvisPushUser(t *testing.T, srv *serverProc, userName string) string {
	t.Helper()
	st, body := oidcSCIMDo(t, http.MethodPost, srv.BaseURL+"/scim/v2/Users",
		scimvisToken, "application/scim+json", oidcSCIMUserBody(userName))
	if st != http.StatusCreated {
		t.Fatalf("SCIM create user %q: HTTP %d body=%s", userName, st, body)
	}
	var resp map[string]any
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode SCIM user: %v", err)
	}
	id, _ := resp["id"].(string)
	if id == "" {
		t.Fatalf("SCIM create user %q: response missing id (body=%s)", userName, body)
	}
	return id
}

// scimvisLayerIDs reads GET /v1/layers with the given token and reports the
// listed layer IDs. The read is narrowed to the caller's §4.6 view, and the
// registry configures an identity provider, so the admin callback refuses this
// caller and the group filter on the seeded layer is expanded through the SCIM
// directory. That expansion reaches the endpoint only through the boot path's
// group-resolver wiring, which no in-process fixture installs.
//
// Spec: §4.6, §6.3.1, §7.3.1
func scimvisLayerIDs(t *testing.T, srv *serverProc, token string) []string {
	t.Helper()
	status, body := injGet(t, srv.BaseURL+"/v1/layers", token)
	if status != http.StatusOK {
		t.Fatalf("layer read = %d, want 200\nbody: %s", status, body)
	}
	var resp struct {
		Layers []struct{ ID string }
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode layer list: %v (body=%s)", err, body)
	}
	ids := make([]string, 0, len(resp.Layers))
	for _, l := range resp.Layers {
		ids = append(ids, l.ID)
	}
	return ids
}

// scimvisListsLayer reports whether ids holds the named layer.
func scimvisListsLayer(ids []string, id string) bool {
	for _, got := range ids {
		if got == id {
			return true
		}
	}
	return false
}

// Spec: §6.3.1 — group membership is resolved registry-side via SCIM 2.0 push;
// the §4.6 visibility evaluator expands the layer `groups:` filter through that
// directory. A verified caller whose token carries no group claim still sees a
// groups-restricted layer when SCIM places the user in the group. Removing the
// user from the group revokes the visibility.
func TestAuthSCIMVisibility_MembershipDrivesVisibility(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	priv, pemPath := injKeyPair(t)

	const groupName = "engineering"
	srv, _ := scimvisStartServer(t, home, groupName, pemPath)

	// alice is provisioned over SCIM; bob is not. The token sub equals the
	// SCIM userName so MembersOf -> userName matches the verified identity.
	aliceID := scimvisPushUser(t, srv, "alice@acme.com")
	_ = scimvisPushUser(t, srv, "bob@acme.com")

	// A group with alice as its only member. displayName must equal the
	// layer's visibility.groups entry because MembersOf matches on DisplayName.
	st, body := oidcSCIMDo(t, http.MethodPost, srv.BaseURL+"/scim/v2/Groups",
		scimvisToken, "application/scim+json", oidcSCIMGroupBody(groupName, []string{aliceID}))
	if st != http.StatusCreated {
		t.Fatalf("SCIM create group: HTTP %d body=%s", st, body)
	}
	var groupResp map[string]any
	if err := json.Unmarshal(body, &groupResp); err != nil {
		t.Fatalf("decode SCIM group: %v", err)
	}
	groupID, _ := groupResp["id"].(string)
	if groupID == "" {
		t.Fatalf("SCIM create group: response missing id (body=%s)", body)
	}

	const artifactURL = "/v1/load_artifact?id=engineering/runbook"

	// alice's token deliberately carries NO groups claim. Visibility is granted
	// only because SCIM membership resolves engineering -> [alice@acme.com],
	// which the evaluator matches against the verified sub. This isolates the
	// SCIM directory path from the direct JWT-group-claim path.
	aliceClaims := injClaims("alice@acme.com")
	if _, present := aliceClaims["groups"]; present {
		t.Fatal("injClaims unexpectedly carries a groups claim")
	}
	aliceToken := injSignJWT(t, priv, aliceClaims)
	if status, b := injGet(t, srv.BaseURL+artifactURL, aliceToken); status != http.StatusOK {
		t.Fatalf("SCIM-member alice load = %d, want 200 (SCIM membership should grant visibility)\nbody: %s\nlog:\n%s", status, b, srv.log())
	}
	// §7.3.1: the layer read reports the same view, so the groups-restricted
	// layer is listed for the SCIM-resolved member.
	if ids := scimvisLayerIDs(t, srv, aliceToken); !scimvisListsLayer(ids, "eng") {
		t.Errorf("SCIM-member alice layer read = %v, want the groups-restricted layer listed", ids)
	}

	// bob is a provisioned user but not in the group; the layer is invisible.
	bobToken := injSignJWT(t, priv, injClaims("bob@acme.com"))
	if status, _ := injGet(t, srv.BaseURL+artifactURL, bobToken); status != http.StatusNotFound {
		t.Errorf("non-member bob load = %d, want 404 (no leak)", status)
	}

	// Removal case: take alice out of the SCIM group (PUT with empty members).
	// MembersOf then resolves engineering -> [], so alice loses visibility even
	// though her verified identity is unchanged.
	st, body = oidcSCIMDo(t, http.MethodPut, fmt.Sprintf("%s/scim/v2/Groups/%s", srv.BaseURL, groupID),
		scimvisToken, "application/scim+json", oidcSCIMGroupBody(groupName, nil))
	if st != http.StatusOK {
		t.Fatalf("SCIM group membership removal: HTTP %d body=%s", st, body)
	}
	if status, b := injGet(t, srv.BaseURL+artifactURL, aliceToken); status != http.StatusNotFound {
		t.Errorf("removed-member alice load = %d, want 404 (membership revoked)\nbody: %s", status, b)
	}
	if ids := scimvisLayerIDs(t, srv, aliceToken); scimvisListsLayer(ids, "eng") {
		t.Errorf("removed-member alice layer read = %v, want the groups-restricted layer withheld", ids)
	}
}

// Spec: §6.3.1 — deleting a SCIM user scrubs the user from every group's
// membership, so the registry directory no longer resolves that user into the
// group and a groups-restricted layer becomes invisible to it. This is the
// deactivation/removal counterpart driven through user lifecycle rather than
// group edits.
func TestAuthSCIMVisibility_UserDeletionRevokesVisibility(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	priv, pemPath := injKeyPair(t)

	const groupName = "engineering"
	srv, _ := scimvisStartServer(t, home, groupName, pemPath)

	aliceID := scimvisPushUser(t, srv, "alice@acme.com")
	st, body := oidcSCIMDo(t, http.MethodPost, srv.BaseURL+"/scim/v2/Groups",
		scimvisToken, "application/scim+json", oidcSCIMGroupBody(groupName, []string{aliceID}))
	if st != http.StatusCreated {
		t.Fatalf("SCIM create group: HTTP %d body=%s", st, body)
	}

	const artifactURL = "/v1/load_artifact?id=engineering/runbook"
	aliceToken := injSignJWT(t, priv, injClaims("alice@acme.com"))

	// Baseline: SCIM membership grants visibility.
	if status, b := injGet(t, srv.BaseURL+artifactURL, aliceToken); status != http.StatusOK {
		t.Fatalf("pre-deletion alice load = %d, want 200\nbody: %s\nlog:\n%s", status, b, srv.log())
	}

	// Deprovision alice over SCIM. DeleteUser removes the user and scrubs it
	// from every group, so MembersOf can no longer resolve her into the group.
	st, _ = oidcSCIMDo(t, http.MethodDelete, fmt.Sprintf("%s/scim/v2/Users/%s", srv.BaseURL, aliceID),
		scimvisToken, "", nil)
	if st != http.StatusNoContent {
		t.Fatalf("SCIM delete user: HTTP %d, want 204", st)
	}

	if status, b := injGet(t, srv.BaseURL+artifactURL, aliceToken); status != http.StatusNotFound {
		t.Errorf("post-deletion alice load = %d, want 404 (deprovisioned)\nbody: %s", status, b)
	}
}

// scimvisPatch sends an RFC 7644 PatchOp body with the given operations and
// fails the test unless the receiver answers 200.
func scimvisPatch(t *testing.T, srv *serverProc, path, ops string) {
	t.Helper()
	body := `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[` + ops + `]}`
	st, b := oidcSCIMDo(t, http.MethodPatch, srv.BaseURL+path, scimvisToken, "application/scim+json", []byte(body))
	if st != http.StatusOK {
		t.Fatalf("SCIM PATCH %s: HTTP %d body=%s", path, st, b)
	}
}

// Spec: §6.3.1 — the receiver applies the PATCH requests Okta and Entra ID
// send for membership changes and deactivations, and a deactivated member
// grants nothing through a group. Before the fix the receiver answered every
// PATCH with 405, so a member the IdP removed or deactivated kept the
// groups-restricted layer, and a user deactivated by PUT kept it too.
func TestAuthSCIMVisibility_PatchAndDeactivationRevokeVisibility(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	priv, pemPath := injKeyPair(t)

	const groupName = "engineering"
	srv, _ := scimvisStartServer(t, home, groupName, pemPath)
	aliceID := scimvisPushUser(t, srv, "alice@acme.com")
	bobID := scimvisPushUser(t, srv, "bob@acme.com")
	carolID := scimvisPushUser(t, srv, "carol@acme.com")
	st, body := oidcSCIMDo(t, http.MethodPost, srv.BaseURL+"/scim/v2/Groups",
		scimvisToken, "application/scim+json", oidcSCIMGroupBody(groupName, []string{aliceID, bobID}))
	if st != http.StatusCreated {
		t.Fatalf("SCIM create group: HTTP %d body=%s", st, body)
	}
	var group struct{ ID string }
	if err := json.Unmarshal(body, &group); err != nil || group.ID == "" {
		t.Fatalf("decode SCIM group: %v (body=%s)", err, body)
	}

	const artifactURL = "/v1/load_artifact?id=engineering/runbook"
	token := map[string]string{}
	for _, name := range []string{"alice", "bob", "carol"} {
		token[name] = injSignJWT(t, priv, injClaims(name+"@acme.com"))
	}
	expect := func(step string, want map[string]int) {
		t.Helper()
		for name, code := range want {
			if status, b := injGet(t, srv.BaseURL+artifactURL, token[name]); status != code {
				t.Errorf("%s: %s load = %d, want %d\nbody: %s", step, name, status, code, b)
			}
		}
	}
	expect("baseline", map[string]int{"alice": 200, "bob": 200, "carol": 404})

	// Okta removes a member with a path filter.
	scimvisPatch(t, srv, "/scim/v2/Groups/"+group.ID,
		`{"op":"remove","path":"members[value eq \"`+aliceID+`\"]"}`)
	// Entra ID adds a member with a value list.
	scimvisPatch(t, srv, "/scim/v2/Groups/"+group.ID,
		`{"op":"Add","path":"members","value":[{"value":"`+carolID+`"}]}`)
	expect("after member PATCHes", map[string]int{"alice": 404, "bob": 200, "carol": 200})

	// Entra ID deactivates with a string value; Okta with a value object.
	// Entra sends the changed attributes of its default mapping, such as the
	// work phone and address, in the same request as the deactivation.
	scimvisPatch(t, srv, "/scim/v2/Users/"+bobID, `{"op":"Replace","path":"active","value":"False"},`+
		`{"op":"Add","path":"phoneNumbers[type eq \"work\"].value","value":"+1 555 0100"},`+
		`{"op":"Add","path":"addresses[type eq \"work\"].formatted","value":"1 Main St"}`)
	scimvisPatch(t, srv, "/scim/v2/Users/"+carolID, `{"op":"replace","value":{"active":false}}`)
	expect("after deactivation", map[string]int{"bob": 404, "carol": 404})

	// Reactivating restores the grant the membership still carries.
	scimvisPatch(t, srv, "/scim/v2/Users/"+carolID, `{"op":"replace","value":{"active":true}}`)
	expect("after reactivation", map[string]int{"carol": 200})

	// A PUT that sets active to false revokes the grant as well.
	st, body = oidcSCIMDo(t, http.MethodPut, srv.BaseURL+"/scim/v2/Users/"+carolID, scimvisToken,
		"application/scim+json", []byte(`{"userName":"carol@acme.com","active":false}`))
	if st != http.StatusOK {
		t.Fatalf("SCIM PUT carol inactive: HTTP %d body=%s", st, body)
	}
	expect("after PUT deactivation", map[string]int{"carol": 404})
	if ids := scimvisLayerIDs(t, srv, token["carol"]); scimvisListsLayer(ids, "eng") {
		t.Errorf("deactivated carol layer read = %v, want the groups-restricted layer withheld", ids)
	}
}

// Spec: §6.3.1, §13.12 — PODIUM_SCIM_MAX_BODY_BYTES bounds the body the SCIM
// receiver reads, and a larger body is answered 413 with nothing stored.
func TestAuthSCIM_BodyLimitFromEnvironment(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"seed/ARTIFACT.md": agentArtifact("seed")})
	srv := startServerArgs(t, []string{
		"HOME=" + t.TempDir(),
		"PODIUM_SCIM_TOKENS=" + scimvisToken,
		"PODIUM_SCIM_MAX_BODY_BYTES=1024",
	}, "serve", "--standalone", "--layer-path", reg)
	big := []byte(`{"userName":"` + strings.Repeat("a", 2048) + `@acme.com","active":true}`)
	if st, body := oidcSCIMDo(t, http.MethodPost, srv.BaseURL+"/scim/v2/Users", scimvisToken, "application/scim+json", big); st != http.StatusRequestEntityTooLarge {
		t.Fatalf("2 KiB POST = %d %s, want 413\nlog:\n%s", st, body, srv.log())
	}
	if st, body := oidcSCIMDo(t, http.MethodPost, srv.BaseURL+"/scim/v2/Users", scimvisToken, "application/scim+json", oidcSCIMUserBody("alice@acme.com")); st != http.StatusCreated {
		t.Fatalf("small POST = %d %s, want 201", st, body)
	}
	st, body := oidcSCIMDo(t, http.MethodGet, srv.BaseURL+"/scim/v2/Users", scimvisToken, "", nil)
	if st != http.StatusOK || strings.Count(string(body), `"userName"`) != 1 {
		t.Fatalf("users after the refused POST = %d %s, want only alice", st, body)
	}
}

// Spec: §6.3.1 — the SCIM directory lives in the metadata store, so two
// registry processes on one store serve one directory: a push that replica
// A accepts grants the groups-restricted layer on replica B, and a removal
// pushed to B revokes it on A. Before the fix each process kept its own
// directory in memory, so B never saw A's push.
func TestAuthSCIMVisibility_ReplicasShareDirectory(t *testing.T) {
	t.Parallel()
	priv, pemPath := injKeyPair(t)
	db := filepath.Join(t.TempDir(), "shared", "podium.db")
	a, _ := scimvisStartServer(t, t.TempDir(), "engineering", pemPath, "PODIUM_SQLITE_PATH="+db, "PODIUM_SIGN=none")
	b, _ := scimvisStartServer(t, t.TempDir(), "engineering", pemPath, "PODIUM_SQLITE_PATH="+db, "PODIUM_SIGN=none")

	aliceID := scimvisPushUser(t, a, "alice@acme.com")
	st, body := oidcSCIMDo(t, http.MethodPost, a.BaseURL+"/scim/v2/Groups",
		scimvisToken, "application/scim+json", oidcSCIMGroupBody("engineering", []string{aliceID}))
	if st != http.StatusCreated {
		t.Fatalf("create group on A: HTTP %d body=%s", st, body)
	}
	var group struct{ ID string }
	if err := json.Unmarshal(body, &group); err != nil || group.ID == "" {
		t.Fatalf("decode group: %v (body=%s)", err, body)
	}
	const artifactURL = "/v1/load_artifact?id=engineering/runbook"
	alice := injSignJWT(t, priv, injClaims("alice@acme.com"))
	if status, got := injGet(t, b.BaseURL+artifactURL, alice); status != http.StatusOK {
		t.Fatalf("alice on replica B after the push to A = %d, want 200\nbody: %s\nlog B:\n%s", status, got, b.log())
	}
	if st, body := oidcSCIMDo(t, http.MethodGet, b.BaseURL+"/scim/v2/Users/"+aliceID, scimvisToken, "", nil); st != http.StatusOK {
		t.Fatalf("GET alice on replica B = %d %s, want 200", st, body)
	}
	scimvisPatch(t, b, "/scim/v2/Groups/"+group.ID, `{"op":"remove","path":"members[value eq \"`+aliceID+`\"]"}`)
	if status, _ := injGet(t, a.BaseURL+artifactURL, alice); status != http.StatusNotFound {
		t.Errorf("alice on replica A after the removal on B = %d, want 404", status)
	}
}
