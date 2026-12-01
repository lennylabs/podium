package e2e

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Spec: §6.10 (Internal failures) — through the podium binary, a request
// that fails because a dependency of the registry failed is answered with the
// code's fixed message and a trace ID, the response carries no text of the
// dependency's error, and the server log records that error on a line with
// the same trace ID. The dependency here is the standalone filesystem object
// store, whose stored object is made unreadable after ingest. Before the fix
// both responses carried the operating system's error, which names the
// object's path under the registry's home directory.
func TestInternalFailure_ObjectStoreErrorStaysInTheLog(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file whatever its mode")
	}
	t.Parallel()
	payload := strings.Repeat("z", 300*1024)
	reg := writeRegistry(t, map[string]string{
		"finance/big/ARTIFACT.md":     agentArtifact("An artifact with a large bundled resource."),
		"finance/big/scripts/big.txt": payload,
	})
	srv := startServer(t, reg)
	loadURL := srv.BaseURL + "/v1/load_artifact?id=finance/big"
	status, body := getRaw(t, loadURL)
	if status != 200 {
		t.Fatalf("load_artifact = %d %s", status, body)
	}
	var load struct {
		LargeResources map[string]struct {
			URL string `json:"presigned_url"`
		} `json:"large_resources"`
	}
	if err := json.Unmarshal(body, &load); err != nil {
		t.Fatal(err)
	}
	objURL := load.LargeResources["scripts/big.txt"].URL
	i := strings.Index(objURL, "/objects/")
	if i < 0 {
		t.Fatalf("large resource URL %q is not the /objects route: %s", objURL, body)
	}
	object := storedObject(t, srv.Home, len(payload))
	if err := os.Chmod(object, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(object, 0o644) })

	traceID := regexp.MustCompile(`^[0-9a-f]{32}$`)
	// The object route logs the object store's error under the trace ID. The
	// load's stored-row admission logs the object store's error on its own
	// line and returns an error that names the artifact, which the registry
	// logs under the trace ID.
	for u, logged := range map[string]string{srv.BaseURL + objURL[i:]: "permission denied", loadURL: "finance/big"} {
		status, raw := getRaw(t, u)
		if status != 500 {
			t.Errorf("GET %s = %d %s, want 500", u, status, raw)
			continue
		}
		for _, leak := range []string{"permission denied", srv.Home, object} {
			if strings.Contains(string(raw), leak) {
				t.Errorf("GET %s carries %q: %s", u, leak, raw)
			}
		}
		var env struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			TraceID string `json:"trace_id"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatal(err)
		}
		if env.Code != "registry.unavailable" || env.Message != "The registry could not complete the request because of an internal failure." || !traceID.MatchString(env.TraceID) {
			t.Errorf("GET %s envelope = %+v, want registry.unavailable, the fixed message, and a trace ID", u, env)
			continue
		}
		if !logLineWith(srv.log(), "trace_id="+env.TraceID, logged) {
			t.Errorf("GET %s: no server log line carries trace_id=%s and %q:\n%s", u, env.TraceID, logged, srv.log())
		}
	}
}

// storedObject returns the one file under home's .podium directory whose size
// is size, which is the object the filesystem object store holds for the
// large resource.
func storedObject(t *testing.T, home string, size int) string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(filepath.Join(home, ".podium"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if info, ierr := d.Info(); ierr == nil && info.Size() == int64(size) {
			found = append(found, p)
		}
		return nil
	})
	if err != nil || len(found) != 1 {
		t.Fatalf("stored object of %d bytes under %s: %v %v", size, home, found, err)
	}
	return found[0]
}

// logLineWith reports whether one line of log carries every fragment.
func logLineWith(log string, fragments ...string) bool {
	for _, line := range strings.Split(log, "\n") {
		all := true
		for _, f := range fragments {
			all = all && strings.Contains(line, f)
		}
		if all {
			return true
		}
	}
	return false
}
