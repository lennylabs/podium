package integration

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/internal/testharness/cmdharness"
	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/version"
)

// mcpResult decodes one tools/call response: the §6.1.1 CallToolResult
// envelope plus the meta-tool domain object it carries in structuredContent.
type mcpResult struct {
	Result struct {
		IsError           bool      `json:"isError"`
		StructuredContent mcpDomain `json:"structuredContent"`
	} `json:"result"`
}

// mcpDomain is the meta-tool domain object (the load_artifact result fields)
// carried in the CallToolResult's structuredContent.
type mcpDomain struct {
	ID             string   `json:"id"`
	Error          string   `json:"error"`
	Code           string   `json:"code"`
	MaterializedAt []string `json:"materialized_at"`
}

// Spec: §6.6 step 2 / §4.7.10 — end to end through the real bridge: a
// registry response whose served bytes do not reproduce its delivery_hash (a
// tamper or non-TLS MITM) is rejected with materialize.content_hash_mismatch
// and nothing is written to disk.
func TestPodiumMCP_ContentHashMismatchRejected(t *testing.T) {
	t.Parallel()
	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/load_artifact" {
			// content_hash is inconsistent with the served frontmatter.
			_, _ = w.Write([]byte(`{"delivery_record":3,"id":"finance/a","version":"1.0.0","type":"agent",` +
				`"content_hash":"sha256:` + strings.Repeat("0", 64) + `",` +
				`"frontmatter":"---\ntype: agent\n---\n"}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(reg.Close)

	target := t.TempDir()
	bin := buildMCP(t)
	cmd := exec.Command(bin, cmdharness.MCPSeamArgs(t)...)
	cmd.Dir = cmdharness.IsolatedHome(t)
	cmd.Env = append(cmd.Env,
		"PODIUM_VERIFY_SIGNATURES=never",
		"PODIUM_REGISTRY="+reg.URL,
		"PODIUM_HARNESS=none",
		"PODIUM_MATERIALIZE_ROOT="+target,
		"PODIUM_CACHE_DIR="+t.TempDir(),
	)
	cmd.Stdin = bytes.NewReader(newlineDelimitedRequests([]rpcCall{
		{Method: "tools/call", ID: 1, Params: map[string]any{
			"name": "load_artifact", "arguments": map[string]any{"id": "finance/a"}}},
	}))
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		t.Fatalf("run mcp: %v\nstdout:\n%s", err, stdout.String())
	}
	var resp mcpResult
	if err := json.NewDecoder(&stdout).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v\nstdout: %s", err, stdout.String())
	}
	if !resp.Result.IsError {
		t.Errorf("rejected load must set isError on the CallToolResult: %+v", resp.Result)
	}
	if !strings.Contains(resp.Result.StructuredContent.Error, "materialize.content_hash_mismatch") {
		t.Errorf("error = %q, want materialize.content_hash_mismatch", resp.Result.StructuredContent.Error)
	}
	if files := testharness.ReadTree(t, target); len(files) != 0 {
		t.Errorf("tampered artifact was materialized: %v", keysOf(files))
	}
}

// Spec: §6.6 step 2 / §4.7.10 — end to end: a skill's delivery record frames
// the verbatim SKILL.md the registry ships in skill_raw, so a consistent skill
// passes the delivery check and materializes its SKILL.md verbatim.
func TestPodiumMCP_SkillContentHashVerifies(t *testing.T) {
	t.Parallel()
	fm := "---\ntype: skill\n---\n"
	skillRaw := "---\nname: demo\ndescription: a demo skill\n---\nskill prose\n"
	hash := "sha256:" + version.CanonicalContentHash([]byte(fm), []byte(skillRaw), nil)
	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/load_artifact" {
			b, _ := json.Marshal(testharness.SealDelivery(map[string]any{
				"id": "team/demo", "version": "1.0.0", "type": "skill",
				"content_hash": hash, "frontmatter": fm,
				"skill_raw": skillRaw, "manifest_body": "skill prose\n",
			}))
			_, _ = w.Write(b)
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(reg.Close)

	target := t.TempDir()
	resp := runMCPLoad(t, reg.URL, target, "team/demo")
	if resp.Result.StructuredContent.Error != "" {
		t.Fatalf("valid skill load failed: %s", resp.Result.StructuredContent.Error)
	}
	if files := testharness.ReadTree(t, target); files["team/demo/SKILL.md"] != skillRaw {
		t.Errorf("SKILL.md not materialized verbatim; tree: %v", keysOf(files))
	}
}

// Spec: §6.6 step 2, §4.7.10 — end to end: a skill whose served SKILL.md was
// altered while delivery_hash was kept is rejected before any write.
func TestPodiumMCP_SkillTamperedSkillRawRejected(t *testing.T) {
	t.Parallel()
	fm := "---\ntype: skill\n---\n"
	skillRaw := "---\nname: demo\ndescription: a demo skill\n---\nskill prose\n"
	hash := "sha256:" + version.CanonicalContentHash([]byte(fm), []byte(skillRaw), nil)
	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/load_artifact" {
			fields := testharness.SealDelivery(map[string]any{
				"id": "team/demo", "version": "1.0.0", "type": "skill",
				"content_hash": hash, "frontmatter": fm,
				"skill_raw": skillRaw, "manifest_body": "skill prose\n",
			})
			// skill_raw altered after the hash was fixed.
			fields["skill_raw"] = skillRaw + "\ninjected"
			b, _ := json.Marshal(fields)
			_, _ = w.Write(b)
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(reg.Close)

	target := t.TempDir()
	resp := runMCPLoad(t, reg.URL, target, "team/demo")
	if !strings.Contains(resp.Result.StructuredContent.Error, "materialize.content_hash_mismatch") {
		t.Errorf("error = %q, want materialize.content_hash_mismatch", resp.Result.StructuredContent.Error)
	}
	if files := testharness.ReadTree(t, target); len(files) != 0 {
		t.Errorf("tampered skill was materialized: %v", keysOf(files))
	}
}

// Spec: §6.6 step 2 / §4.7.10 — end to end: a skill with no ARTIFACT.md is
// served the §4.3.4 synthesized document while its content hash frames a
// zero-length ARTIFACT.md. Its delivery record frames the served synthesized
// frontmatter, so the consistent record materializes the skill (its SKILL.md,
// and no synthesized ARTIFACT.md, which the none adapter omits per §6.7) and
// the same record with one served byte altered is rejected before any write.
func TestPodiumMCP_SynthesizedSkillDeliveryHashVerifies(t *testing.T) {
	t.Parallel()
	skillRaw := "---\nname: x\ndescription: a plain skill\n---\nskill prose\n"
	synthesized, err := manifest.SynthesizedSkillDocument("1.0.0")
	if err != nil {
		t.Fatalf("SynthesizedSkillDocument: %v", err)
	}
	served := string(synthesized)
	fields := testharness.SealDelivery(map[string]any{
		"id": "team/x", "version": "1.0.0", "type": "skill",
		"content_hash": "sha256:" + version.CanonicalContentHash(nil, []byte(skillRaw), nil),
		"frontmatter":  served, "skill_raw": skillRaw, "manifest_body": "skill prose\n",
	})
	serve := func(frontmatter string) string {
		reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/load_artifact" {
				out := map[string]any{}
				for k, v := range fields {
					out[k] = v
				}
				out["frontmatter"] = frontmatter
				b, _ := json.Marshal(out)
				_, _ = w.Write(b)
				return
			}
			_, _ = w.Write([]byte(`{}`))
		}))
		t.Cleanup(reg.Close)
		return reg.URL
	}

	target := t.TempDir()
	resp := runMCPLoad(t, serve(served), target, "team/x")
	if resp.Result.StructuredContent.Error != "" {
		t.Fatalf("valid synthesized-skill load failed: %s", resp.Result.StructuredContent.Error)
	}
	files := testharness.ReadTree(t, target)
	if files["team/x/SKILL.md"] != skillRaw {
		t.Errorf("SKILL.md not materialized verbatim; tree: %v", keysOf(files))
	}
	if _, ok := files["team/x/ARTIFACT.md"]; ok {
		t.Errorf("the synthesized ARTIFACT.md was materialized; tree: %v", keysOf(files))
	}

	tamperedTarget := t.TempDir()
	resp = runMCPLoad(t, serve(served+"\ninjected: true"), tamperedTarget, "team/x")
	if !strings.Contains(resp.Result.StructuredContent.Error, "materialize.content_hash_mismatch") {
		t.Errorf("error = %q, want materialize.content_hash_mismatch", resp.Result.StructuredContent.Error)
	}
	if files := testharness.ReadTree(t, tamperedTarget); len(files) != 0 {
		t.Errorf("tampered synthesized document was materialized: %v", keysOf(files))
	}
}

// runMCPLoad drives the real bridge subprocess through one load_artifact call
// against reg, materializing into target, and returns the decoded result. The
// test owns the subprocess lifecycle (bounded stdin, cmd.Run to completion).
func runMCPLoad(t *testing.T, regURL, target, id string) mcpResult {
	t.Helper()
	bin := buildMCP(t)
	cmd := exec.Command(bin, cmdharness.MCPSeamArgs(t)...)
	cmd.Dir = cmdharness.IsolatedHome(t)
	cmd.Env = append(cmd.Env,
		"PODIUM_VERIFY_SIGNATURES=never",
		"PODIUM_REGISTRY="+regURL,
		"PODIUM_HARNESS=none",
		"PODIUM_MATERIALIZE_ROOT="+target,
		"PODIUM_CACHE_DIR="+t.TempDir(),
	)
	cmd.Stdin = bytes.NewReader(newlineDelimitedRequests([]rpcCall{
		{Method: "tools/call", ID: 1, Params: map[string]any{
			"name": "load_artifact", "arguments": map[string]any{"id": id}}},
	}))
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		t.Fatalf("run mcp: %v\nstdout:\n%s", err, stdout.String())
	}
	var resp mcpResult
	if err := json.NewDecoder(&stdout).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v\nstdout: %s", err, stdout.String())
	}
	return resp
}

// Spec: §6.6 step 1 / §13.11 — end to end: the bridge fetches a
// large_resource with the same session token it used for load_artifact, so an
// authenticated object route serves it; the decoded bytes materialize and the
// delivery hash (which frames the fetched resource's link digest) verifies.
func TestPodiumMCP_LargeResourceFetchSendsToken(t *testing.T) {
	t.Parallel()
	blob := []byte(strings.Repeat("X", 4096))
	sum := sha256.Sum256(blob)
	resourceHash := "sha256:" + hex.EncodeToString(sum[:])

	var mu sync.Mutex
	var gotAuth string
	obj := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotAuth = r.Header.Get("Authorization")
		mu.Unlock()
		if r.Header.Get("Authorization") == "" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write(blob)
	}))
	t.Cleanup(obj.Close)

	fm := "---\ntype: agent\n---\n"
	// Artifact-level hash over frontmatter + the (sorted) bundled resource,
	// matching the registry's canonicalization.
	artHash := "sha256:" + version.CanonicalContentHash([]byte(fm), nil, map[string][]byte{"data/big.bin": blob})
	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/load_artifact" {
			b, _ := json.Marshal(testharness.SealDelivery(map[string]any{
				"id": "finance/a", "version": "1.0.0", "type": "agent",
				"content_hash": artHash, "frontmatter": fm,
				"large_resources": map[string]any{
					"data/big.bin": map[string]any{
						"presigned_url": obj.URL, "content_hash": resourceHash, "size": len(blob),
					},
				},
			}))
			_, _ = w.Write(b)
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(reg.Close)

	tokFile := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tokFile, []byte("sektok"), 0o600); err != nil {
		t.Fatalf("write token: %v", err)
	}
	target := t.TempDir()
	bin := buildMCP(t)
	cmd := exec.Command(bin, cmdharness.MCPSeamArgs(t)...)
	cmd.Dir = cmdharness.IsolatedHome(t)
	cmd.Env = append(cmd.Env,
		"PODIUM_VERIFY_SIGNATURES=never",
		"PODIUM_REGISTRY="+reg.URL,
		"PODIUM_HARNESS=none",
		"PODIUM_MATERIALIZE_ROOT="+target,
		"PODIUM_CACHE_DIR="+t.TempDir(),
		"PODIUM_IDENTITY_PROVIDER=injected-session-token",
		"PODIUM_SESSION_TOKEN_FILE="+tokFile,
	)
	cmd.Stdin = bytes.NewReader(newlineDelimitedRequests([]rpcCall{
		{Method: "tools/call", ID: 1, Params: map[string]any{
			"name": "load_artifact", "arguments": map[string]any{"id": "finance/a"}}},
	}))
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		t.Fatalf("run mcp: %v\nstdout:\n%s", err, stdout.String())
	}
	var resp mcpResult
	if err := json.NewDecoder(&stdout).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v\nstdout: %s", err, stdout.String())
	}
	if resp.Result.StructuredContent.Error != "" {
		t.Fatalf("load failed: %s", resp.Result.StructuredContent.Error)
	}
	mu.Lock()
	auth := gotAuth
	mu.Unlock()
	if auth != "Bearer sektok" {
		t.Errorf("object route saw Authorization = %q, want Bearer sektok", auth)
	}
	files := testharness.ReadTree(t, target)
	if files["finance/a/data/big.bin"] != string(blob) {
		t.Errorf("large resource not materialized with decoded bytes; got tree: %v", keysOf(files))
	}
}

// Spec: §6.6 step 2 / §4.7.10 — end to end through the real bridge: the
// step-2 gate recomputes the delivery hash with the shared
// version.DeliveryHash, so a multi-resource bundle whose served bytes are
// intact materializes, and the same bundle with one altered resource byte is
// rejected with materialize.content_hash_mismatch before any write.
func TestPodiumMCP_MultiResourceContentHashRoundTrip(t *testing.T) {
	t.Parallel()
	fm := "---\ntype: agent\n---\nbody\n"
	resources := map[string]string{
		"data/b.txt":  "second",
		"data/a.txt":  "first",
		"docs/c.md":   "third",
		"data/aa.txt": "fourth",
	}
	hashed := make(map[string][]byte, len(resources))
	for k, v := range resources {
		hashed[k] = []byte(v)
	}
	hash := "sha256:" + version.CanonicalContentHash([]byte(fm), nil, hashed)
	sealed := testharness.SealDelivery(map[string]any{
		"id": "team/bundle", "version": "1.0.0", "type": "agent",
		"content_hash": hash, "frontmatter": fm, "resources": resources,
	})

	serve := func(served map[string]string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/load_artifact" {
				b, _ := json.Marshal(map[string]any{
					"id": "team/bundle", "version": "1.0.0", "type": "agent", "delivery_record": 3,
					"content_hash": hash, "frontmatter": fm, "resources": served,
					"artifact_revision": sealed["artifact_revision"],
					"delivery_hash":     sealed["delivery_hash"],
				})
				_, _ = w.Write(b)
				return
			}
			_, _ = w.Write([]byte(`{}`))
		}))
	}

	reg := serve(resources)
	t.Cleanup(reg.Close)
	target := t.TempDir()
	resp := runMCPLoad(t, reg.URL, target, "team/bundle")
	if resp.Result.StructuredContent.Error != "" {
		t.Fatalf("untampered bundle load failed: %s", resp.Result.StructuredContent.Error)
	}
	files := testharness.ReadTree(t, target)
	for path, want := range resources {
		if got := files["team/bundle/"+path]; got != want {
			t.Errorf("%s = %q, want %q; tree: %v", path, got, want, keysOf(files))
		}
	}

	tampered := make(map[string]string, len(resources))
	for k, v := range resources {
		tampered[k] = v
	}
	tampered["docs/c.md"] = "thirD" // one byte altered after the hash was fixed
	tamperedReg := serve(tampered)
	t.Cleanup(tamperedReg.Close)
	tamperedTarget := t.TempDir()
	resp = runMCPLoad(t, tamperedReg.URL, tamperedTarget, "team/bundle")
	if !strings.Contains(resp.Result.StructuredContent.Error, "materialize.content_hash_mismatch") {
		t.Errorf("error = %q, want materialize.content_hash_mismatch", resp.Result.StructuredContent.Error)
	}
	if files := testharness.ReadTree(t, tamperedTarget); len(files) != 0 {
		t.Errorf("tampered bundle was materialized: %v", keysOf(files))
	}
}
