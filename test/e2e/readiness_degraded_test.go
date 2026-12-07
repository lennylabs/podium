package e2e

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// readyzBody is the §13.9 /readyz body as a load balancer reads it.
type readyzBody struct {
	Mode     string   `json:"mode"`
	Degraded []string `json:"degraded"`
}

// readReadyz GETs /readyz on srv and returns the status, the decoded body,
// whether the body carries a degraded member, and how long the answer took.
func readReadyz(t *testing.T, base string) (int, readyzBody, bool, time.Duration) {
	t.Helper()
	start := time.Now()
	st, raw := getRaw(t, base+"/readyz")
	elapsed := time.Since(start)
	var body readyzBody
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode /readyz: %v\n%s", err, raw)
	}
	return st, body, strings.Contains(string(raw), `"degraded"`), elapsed
}

// sendWith issues method on u with the given headers and returns the
// status, the ETag header, and the body.
func sendWith(t *testing.T, method, u string, hdr map[string]string) (int, string, string) {
	t.Helper()
	req, err := http.NewRequest(method, u, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, u, err)
	}
	defer func() { _ = resp.Body.Close() }()
	var b strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		b.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return resp.StatusCode, resp.Header.Get("ETag"), b.String()
}

// Spec: §13.9 — through the built binary, an object store that fails its
// probe makes /readyz answer 200 degraded with object_store in its degraded
// list, so a load balancer keeps the replica in rotation. Meanwhile a
// search, a full load of an inline row, a HEAD revalidation, and a matching
// conditional GET of an object-held row succeed, a full load of the
// object-held row is refused with registry.unavailable, /healthz stays 200,
// and `podium status` prints the readiness line. A readable store returns
// /readyz to ready with no restart.
func TestReadiness_ObjectStoreOutageKeepsTheReplicaServing(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-000 directory, so the object-store outage cannot be simulated")
	}
	inline := "finance/close-reporting/inline-checklist"
	held := "finance/close-reporting/run-variance-analysis"
	reg := writeRegistry(t, map[string]string{
		inline + "/ARTIFACT.md": brSkillArtifact,
		inline + "/SKILL.md":    brSkillMD("inline-checklist", "Checklist for the month-end close.", "Check the ledger.\n"),
		held + "/ARTIFACT.md":   brSkillArtifact,
		held + "/SKILL.md":      brSkillMD("run-variance-analysis", brVarianceDesc, "Run the analysis.\n"),
		held + "/data/big.bin":  string(rdBinary(256*1024 + 1024)), // above the inline cutoff
	})
	objects := filepath.Join(t.TempDir(), "objects")
	srv := startServerArgs(t,
		[]string{"HOME=" + t.TempDir(), "PODIUM_FILESYSTEM_ROOT=" + objects},
		"serve", "--standalone", "--layer-path", reg)
	t.Cleanup(func() { _ = os.Chmod(objects, 0o755) })

	if st, body, hasList, _ := readReadyz(t, srv.BaseURL); st != 200 || body.Mode != "ready" || hasList {
		t.Fatalf("healthy /readyz = (%d, %+v, degraded member %v), want (200, ready, none)", st, body, hasList)
	}
	heldURL := srv.BaseURL + "/v1/load_artifact?id=" + held
	st, etag, body := sendWith(t, http.MethodGet, heldURL, nil)
	if st != 200 || etag == "" {
		t.Fatalf("object-held load before the outage = (%d, ETag %q): %s", st, etag, body)
	}

	if err := os.Chmod(objects, 0); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	st, ready, _, _ := readReadyz(t, srv.BaseURL)
	if st != 200 || ready.Mode != "degraded" || !reflect.DeepEqual(ready.Degraded, []string{"object_store"}) {
		t.Fatalf("outage /readyz = (%d, %+v), want (200, degraded [object_store])\nlog:\n%s", st, ready, srv.log())
	}
	if st := getStatus(t, srv.BaseURL+"/healthz"); st != 200 {
		t.Errorf("outage /healthz = %d, want 200", st)
	}
	if st, raw := getRaw(t, srv.BaseURL+"/v1/search_artifacts?query=variance"); st != 200 {
		t.Errorf("outage search = %d, want 200: %s", st, raw)
	}
	if st, raw := getRaw(t, srv.BaseURL+"/v1/load_artifact?id="+inline); st != 200 {
		t.Errorf("outage inline load = %d, want 200: %s", st, raw)
	}
	if st, headTag, _ := sendWith(t, http.MethodHead, heldURL, nil); st != 200 || headTag != etag {
		t.Errorf("outage HEAD = (%d, ETag %q), want (200, %q)", st, headTag, etag)
	}
	if st, _, _ := sendWith(t, http.MethodGet, heldURL, map[string]string{"If-None-Match": etag}); st != http.StatusNotModified {
		t.Errorf("outage conditional GET = %d, want 304", st)
	}
	if st, _, body := sendWith(t, http.MethodGet, heldURL, nil); st == 200 || !strings.Contains(body, "registry.unavailable") {
		t.Errorf("outage object-held load = (%d, %s), want registry.unavailable", st, body)
	}
	res := runPodium(t, "", nil, "status", "--registry", srv.BaseURL)
	if !strings.Contains(res.Stdout, "readiness:          degraded (object_store)") {
		t.Errorf("podium status during the outage lacks the degraded readiness line:\n%s\n%s", res.Stdout, res.Stderr)
	}

	if err := os.Chmod(objects, 0o755); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	if st, body, hasList, _ := readReadyz(t, srv.BaseURL); st != 200 || body.Mode != "ready" || hasList {
		t.Errorf("recovered /readyz = (%d, %+v, degraded member %v), want (200, ready, none)", st, body, hasList)
	}
	if st, _, body := sendWith(t, http.MethodGet, heldURL, nil); st != 200 {
		t.Errorf("recovered object-held load = %d, want 200: %s", st, body)
	}
}

// startS3Server boots a standalone registry with no layer whose S3 object
// store points at endpoint.
func startS3Server(t *testing.T, endpoint string) *serverProc {
	t.Helper()
	return startServerArgs(t, []string{
		"HOME=" + t.TempDir(),
		"PODIUM_OBJECT_STORE=s3",
		"PODIUM_S3_BUCKET=podium",
		"PODIUM_S3_REGION=us-east-1",
		"PODIUM_S3_ENDPOINT=" + endpoint,
		"PODIUM_S3_ACCESS_KEY_ID=alice",
		"PODIUM_S3_SECRET_ACCESS_KEY=alice-secret",
	}, "serve", "--standalone")
}

// Spec: §13.9 (Probes) — an object store that accepts the connection and
// never answers fails its probe at the 2-second deadline, so /readyz answers
// 200 degraded within the deadline plus slack, inside the chart's 3-second
// probe timeout.
func TestReadiness_HungObjectStoreAnswersDegradedWithinTheDeadline(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		var held []net.Conn
		defer func() {
			for _, c := range held {
				_ = c.Close()
			}
		}()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			held = append(held, c) // accepted and never answered
		}
	}()
	srv := startS3Server(t, "http://"+ln.Addr().String())

	st, body, _, elapsed := readReadyz(t, srv.BaseURL)
	if st != 200 || body.Mode != "degraded" || !reflect.DeepEqual(body.Degraded, []string{"object_store"}) {
		t.Fatalf("/readyz = (%d, %+v), want (200, degraded [object_store])", st, body)
	}
	if elapsed > 2900*time.Millisecond {
		t.Errorf("/readyz took %v; the chart's 3-second probe timeout would give up first", elapsed)
	}
}

// Spec: §13.9 — an object store whose endpoint refuses the connection
// reports degraded; a registry with no object store reports ready with no
// degraded member, because there is no object store to probe.
func TestReadiness_RefusedAndAbsentObjectStore(t *testing.T) {
	t.Parallel()
	refused := startS3Server(t, "http://127.0.0.1:1")
	if st, body, _, _ := readReadyz(t, refused.BaseURL); st != 200 || body.Mode != "degraded" ||
		!reflect.DeepEqual(body.Degraded, []string{"object_store"}) {
		t.Errorf("refused object store /readyz = (%d, %+v), want (200, degraded [object_store])", st, body)
	}

	none := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_OBJECT_STORE=none"}, "serve", "--standalone")
	if st, body, hasList, _ := readReadyz(t, none.BaseURL); st != 200 || body.Mode != "ready" || hasList {
		t.Errorf("no object store /readyz = (%d, %+v, degraded member %v), want (200, ready, none)", st, body, hasList)
	}
}
