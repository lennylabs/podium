package e2e

// Audit schema version 2 through the binaries: a registry started on a new
// store writes audit-event.v2 records, PODIUM_AUDIT_SCHEMA takes 2 or no
// value, and the offline rewrites of podium admin re-chain under the higher
// of the file's version and the version the setting asks for.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/audit"
)

// auditFileVersions returns "v<schema_version>/<hash digits>" for each record
// of the audit file at path.
func auditFileVersions(t *testing.T, path string) []string {
	t.Helper()
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(readFile(t, path)), "\n") {
		var r struct {
			SchemaVersion int    `json:"schema_version"`
			Hash          string `json:"hash"`
		}
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("audit line %q: %v", line, err)
		}
		out = append(out, fmt.Sprintf("v%d/%d", r.SchemaVersion, len(r.Hash)))
	}
	return out
}

// auditFileVerifies fails the test when the audit file at path does not
// verify.
func auditFileVerifies(t *testing.T, path string) {
	t.Helper()
	sink, err := audit.NewFileSink(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := sink.Verify(context.Background()); err != nil {
		t.Fatalf("audit file does not verify: %v\n%s", err, readFile(t, path))
	}
}

// Spec: §8.1, §8.6 (Audit schema version) — a registry first started on a
// new store writes v2 records with 96-digit SHA-384 hashes and logs the
// version it writes.
func TestAuditSchema_NewRegistryWritesV2(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"seed/ARTIFACT.md": agentArtifact("seed")})
	logPath := filepath.Join(t.TempDir(), "audit.log")
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_SIGN=none", "PODIUM_AUDIT_LOG_PATH=" + logPath},
		"serve", "--standalone", "--layer-path", reg)
	if st := getStatus(t, srv.BaseURL+"/v1/load_artifact?id=seed"); st != 200 {
		t.Fatalf("load_artifact status %d", st)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(readFileOrEmpty(logPath), "artifact.loaded") {
		time.Sleep(20 * time.Millisecond)
	}
	versions := strings.Join(auditFileVersions(t, logPath), " ")
	if strings.Contains(versions, "v1") || !strings.Contains(versions, "v2/96") {
		t.Errorf("record versions %s, want every record v2 with 96 digits", versions)
	}
	if !strings.Contains(srv.log(), "audit records use schema version 2") {
		t.Errorf("the start did not log its audit schema version:\n%s", srv.log())
	}
	auditFileVerifies(t, logPath)
}

// Spec: §13.12 — PODIUM_AUDIT_SCHEMA set to anything but 2 refuses the start
// with config.invalid naming the variable, before the listener binds.
func TestAuditSchema_SettingRefusedAtStartup(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"1", " "} {
		out := gwExpectStartupFailure(t, "config.invalid: PODIUM_AUDIT_SCHEMA", "PODIUM_AUDIT_SCHEMA="+raw)
		if strings.Contains(out, "listening on") {
			t.Errorf("%q: the refused start bound a listener:\n%s", raw, out)
		}
	}
}

// Spec: §8.4, §8.5, §8.6 (Audit schema version) — the offline erasure of a v1
// file keeps v1 without the setting; with PODIUM_AUDIT_SCHEMA=2 the erasure
// and the retention pass re-chain every record under v2; a setting other
// than 2 refuses the command.
func TestAuditSchema_OfflineRewrites(t *testing.T) {
	t.Parallel()
	seed := func(t *testing.T) string {
		path := filepath.Join(t.TempDir(), "audit.log")
		s, err := audit.OpenFile(path, audit.OpenOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for _, caller := range []string{"alice@acme.com", "bob@acme.com"} {
			if err := s.Append(context.Background(), audit.Event{Type: audit.EventArtifactsSearched, Caller: caller, Timestamp: time.Now().UTC().Add(-48 * time.Hour)}); err != nil {
				t.Fatal(err)
			}
		}
		return path
	}
	erase := []string{"admin", "erase", "--salt", "tenant-salt", "--operator", "carol@acme.com", "--audit-path"}

	v1 := seed(t)
	res := runPodium(t, "", nil, append(erase, v1, "alice@acme.com")...)
	cliWantExit(t, res, 0, "erase without the setting")
	auditFileVerifies(t, v1)

	v2 := seed(t)
	res = runPodium(t, "", []string{"PODIUM_AUDIT_SCHEMA=2"}, append(erase, v2, "alice@acme.com")...)
	cliWantExit(t, res, 0, "erase with the setting")
	auditFileVerifies(t, v2)

	kept := seed(t)
	res = runPodium(t, "", []string{"PODIUM_AUDIT_SCHEMA=2"}, "admin", "retention", "--audit-path", kept, "--policy", "artifacts.searched=24h")
	cliWantExit(t, res, 0, "retention with the setting")
	auditFileVerifies(t, kept)

	refused := seed(t)
	before := readFile(t, refused)
	res = runPodium(t, "", []string{"PODIUM_AUDIT_SCHEMA=1"}, append(erase, refused, "alice@acme.com")...)
	cliWantExit(t, res, 1, "erase with PODIUM_AUDIT_SCHEMA=1")
	cliContains(t, res.Stderr, "config.invalid: PODIUM_AUDIT_SCHEMA", "refusal names the setting")

	got := fmt.Sprintf("v1 %s; v2 %s; retention %s; refused unchanged=%v",
		strings.Join(auditFileVersions(t, v1), " "), strings.Join(auditFileVersions(t, v2), " "),
		strings.Join(auditFileVersions(t, kept), " "), readFile(t, refused) == before)
	want := "v1 v1/64 v1/64 v1/64; v2 v2/96 v2/96 v2/96; retention v2/96; refused unchanged=true"
	if got != want {
		t.Errorf("%s\nwant %s", got, want)
	}
}

// Spec: §6.2, §8.6 (Audit schema version) — podium-mcp writes v1 to a new
// local file with no setting, v2 under PODIUM_AUDIT_SCHEMA=2, and v2 when it
// appends to a file whose last record is v2; a setting other than 2 refuses
// the start only while PODIUM_AUDIT_SINK enables the local stream.
func TestAuditSchema_MCPLocalStream(t *testing.T) {
	t.Parallel()
	session := func(t *testing.T, logPath string, extra ...string) cliResult {
		env := mcpEnv(t, append([]string{"PODIUM_AUDIT_SINK=" + logPath}, extra...)...)
		return mcpExec(t, env, searchCall(1, "q-schema"))
	}
	plain := filepath.Join(t.TempDir(), "mcp.log")
	cliWantExit(t, session(t, plain), 0, "podium-mcp with no setting")
	set := filepath.Join(t.TempDir(), "mcp.log")
	cliWantExit(t, session(t, set, "PODIUM_AUDIT_SCHEMA=2"), 0, "podium-mcp with the setting")
	// The file now ends with a v2 record, so a session without the setting
	// raises to v2.
	cliWantExit(t, session(t, set), 0, "podium-mcp on a v2 file")
	auditFileVerifies(t, set)

	refused := session(t, filepath.Join(t.TempDir(), "mcp.log"), "PODIUM_AUDIT_SCHEMA=1")
	cliWantNonZero(t, refused, "podium-mcp with PODIUM_AUDIT_SCHEMA=1")
	cliContains(t, refused.Stderr, "config.invalid: PODIUM_AUDIT_SCHEMA", "refusal names the setting")
	unchecked := mcpExec(t, mcpEnv(t, "PODIUM_AUDIT_SCHEMA=1"), searchCall(1, "q-schema"))

	got := fmt.Sprintf("plain %s; set then raised %s; unchecked exit %d",
		strings.Join(auditFileVersions(t, plain), " "), strings.Join(auditFileVersions(t, set), " "), unchecked.Exit)
	if want := "plain v1/64; set then raised v2/96 v2/96; unchecked exit 0"; got != want {
		t.Errorf("%s\nwant %s", got, want)
	}
}

// readFileOrEmpty returns the file's content, or "" when it cannot be read.
func readFileOrEmpty(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(data)
}
