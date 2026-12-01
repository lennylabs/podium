package scim_test

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/scim"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §6.3.1, §6.10 (Internal failures) — a read of a user, a group, or a
// list of either that the metadata store fails is answered 500 with no error
// type and a detail that does not describe the store. Before the fix the list
// reads echoed the driver's error, and a get answered 404 with it.
func TestHandler_ReadFailureDoesNotDescribeTheStore(t *testing.T) {
	t.Parallel()
	st, err := store.OpenSQLite(filepath.Join(t.TempDir(), "scim.db"))
	if err != nil {
		t.Fatal(err)
	}
	dir := scim.NewDirectory(st)
	u, err := dir.CreateUser(t.Context(), testTenant, scim.User{UserName: "alice@acme.com", Active: true})
	if err != nil {
		t.Fatal(err)
	}
	g, err := dir.CreateGroup(t.Context(), testTenant, scim.Group{DisplayName: "engineering"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	ts := idServer(t, dir)
	for _, path := range []string{"/scim/v2/Users", "/scim/v2/Groups", "/scim/v2/Users/" + u.ID, "/scim/v2/Groups/" + g.ID} {
		code, body := rawDo(t, http.MethodGet, ts.URL+path, nil)
		got := fmt.Sprintf("%d %v %v", code, body["detail"], body["scimType"])
		if want := "500 scim: the directory could not be read <nil>"; got != want {
			t.Errorf("GET %s = %s, want %s", path, got, want)
		}
		if raw := fmt.Sprint(body); strings.Contains(raw, "sql") || strings.Contains(raw, "closed") {
			t.Errorf("GET %s body %v describes the store", path, body)
		}
	}
}
