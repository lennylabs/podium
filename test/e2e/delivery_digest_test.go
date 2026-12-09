package e2e

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/objectstore"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/version"
)

// ddID is the artifact whose manifest document and one bundled resource
// exceed the inline cutoff, so a load serves both through presigned links.
const ddID = "team/bigskill"

var (
	ddSkill = "---\nname: bigskill\ndescription: Big skill.\n---\n\n" + strings.Repeat("skill line\n", objectstore.InlineCutoff/11+100)
	ddBig   = strings.Repeat("y", objectstore.InlineCutoff+4096)
)

// ddServer boots a standalone registry that signs delivery hashes with its
// registry-managed key and serves ddID over its filesystem object store. The
// manifest token cap is raised so ingest admits the above-cutoff SKILL.md.
func ddServer(t *testing.T) (*serverProc, string) {
	t.Helper()
	reg := writeRegistry(t, map[string]string{
		ddID + "/ARTIFACT.md":    "---\ntype: skill\nversion: 1.0.0\ndescription: Big skill.\n---\n",
		ddID + "/SKILL.md":       ddSkill,
		ddID + "/data/big.bin":   ddBig,
		ddID + "/data/small.txt": "tiny\n",
		ddID + "/data/empty.txt": "",
	})
	// The cases read record versions 3 and 2, which an Ed25519 key serves, and
	// drive the SDKs on runtimes that may not verify ML-DSA-87.
	home := t.TempDir()
	writeEd25519StandaloneKey(t, home)
	srv := startServerArgs(t, []string{"HOME=" + home, "PODIUM_LINT_MANIFEST_ERROR_TOKENS=10000000"},
		"serve", "--standalone", "--layer-path", reg)
	kf, err := sign.ReadKeyFile(homeKeyFile(srv.Home))
	if err != nil {
		t.Fatalf("read the registry key: %v", err)
	}
	return srv, base64.StdEncoding.EncodeToString(kf.Public)
}

// ddGet issues GET url with the given header pairs and returns the body of a
// 200 answer.
func ddGet(t *testing.T, url string, header ...string) []byte {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d %s", url, resp.StatusCode, b)
	}
	return b
}

// Spec: §4.7.10, §7.2 (Record fields), §4.7.9 — the compiled registry serves
// a version 3 load of an artifact whose manifest document and one resource
// travel through presigned links with a sha384: delivery hash, a content
// digest, and each link's content digest, which the consumer procedure
// reproduces from the fetched bytes and whose signature verifies; the version
// 2 load of the same artifact carries no content_digest and a sha256: hash.
func TestDeliveryDigest_RegistryServesVersion3Digests(t *testing.T) {
	t.Parallel()
	srv, pub := ddServer(t)
	body := ddGet(t, srv.BaseURL+"/v1/load_artifact?id="+ddID, "X-Podium-Delivery-Record", "3")
	s, err := version.ParseLoadResponse(body)
	if err != nil {
		t.Fatalf("ParseLoadResponse: %v", err)
	}
	if s.ManifestLink == nil || s.Links["data/big.bin"].URL == "" {
		t.Fatalf("the manifest document and data/big.bin must travel through links: %s", body)
	}
	if !strings.HasPrefix(s.Record.ContentDigest, "sha384:") || s.ManifestLink.ContentDigest == "" || s.Links["data/big.bin"].ContentDigest == "" {
		t.Fatalf("version 3 response carries no digests: %s", body)
	}
	doc := ddGet(t, s.ManifestLink.URL)
	if err := version.CheckLinked(doc, s.ManifestLink.ContentHash, s.ManifestLink.ContentDigest); err != nil {
		t.Fatalf("manifest document: %v", err)
	}
	derived, _ := manifest.ManifestBodyOf(doc)
	s.PlaceManifestDocument(doc, derived)
	big := ddGet(t, s.Links["data/big.bin"].URL)
	if err := version.CheckLinked(big, s.Links["data/big.bin"].ContentHash, s.Links["data/big.bin"].ContentDigest); err != nil {
		t.Fatalf("data/big.bin: %v", err)
	}
	if got := version.DeliveryHash(s.Record); got != s.Hash || !strings.HasPrefix(got, "sha384:") {
		t.Fatalf("recomputed delivery hash %s, served %s", got, s.Hash)
	}
	verifier, err := sign.ResolveVerifier(sign.PolicyAlways, pub, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := (sign.DeliveryCheck{Policy: sign.PolicyAlways, Verifier: verifier}).Verify(t.Context(), s.Record, s.Hash, s.Signature); err != nil {
		t.Fatalf("delivery signature over the sha384: hash: %v", err)
	}

	// Spec: §7.2 (Delivery record version) — a request that names no
	// version, as a 0.7.0 client sends, receives the same version 3 record.
	bare := ddGet(t, srv.BaseURL+"/v1/load_artifact?id="+ddID)
	var bareBody struct {
		DeliveryRecord int    `json:"delivery_record"`
		DeliveryHash   string `json:"delivery_hash"`
		ContentDigest  string `json:"content_digest"`
	}
	if err := json.Unmarshal(bare, &bareBody); err != nil {
		t.Fatal(err)
	}
	if bareBody.DeliveryRecord != version.DeliveryRecordV3 || bareBody.ContentDigest == "" || bareBody.DeliveryHash != s.Hash {
		t.Errorf("a request naming no version = %.400s, want the version 3 record", bare)
	}
}

// Spec: §4.7.10, §6.5 (Content cache), §6.6 — podium-mcp loads the artifact
// over a version 3 record under always, fetching and checking the presigned
// manifest document and resource, and caches the record with its content
// digest; a later offline-only load, after the registry has stopped,
// delivers the same record from the cache and passes its delivery check.
func TestDeliveryDigest_MCPLoadAndOfflineOnlyCache(t *testing.T) {
	t.Parallel()
	srv, pub := ddServer(t)
	cache := t.TempDir()
	load := func(root string, extra ...string) {
		t.Helper()
		env := append([]string{
			"PODIUM_REGISTRY=" + srv.BaseURL,
			"PODIUM_CACHE_DIR=" + cache,
			"PODIUM_HARNESS=none",
			"PODIUM_MATERIALIZE_ROOT=" + root,
			"PODIUM_SIGNATURE_VERIFY_KEY=" + pub,
			"PODIUM_VERIFY_SIGNATURES=always",
		}, extra...)
		res := mcpExec(t, env, toolCall(1, "load_artifact", map[string]any{"id": ddID, "version": "1.0.0"}))
		if errStr, _ := rpcResult(t, res.Stdout, 1)["error"].(string); errStr != "" {
			t.Fatalf("load_artifact %v = %q\nstderr: %s", extra, errStr, res.Stderr)
		}
		got, err := os.ReadFile(filepath.Join(root, ddID, "data", "big.bin"))
		if err != nil || string(got) != ddBig {
			t.Fatalf("materialized data/big.bin (%d bytes, %v) differs from the served resource", len(got), err)
		}
	}
	load(t.TempDir())
	if digest := ddCachedContentDigest(t, cache); !strings.HasPrefix(digest, "sha384:") {
		t.Fatalf("cached content digest = %q, want a sha384: value", digest)
	}
	stopProc(srv.cmd)
	load(t.TempDir(), "PODIUM_CACHE_MODE=offline-only")
}

// ddCachedContentDigest returns the content_digest file of the one delivery
// record the content cache holds.
func ddCachedContentDigest(t *testing.T, cache string) string {
	t.Helper()
	var found []string
	_ = filepath.WalkDir(cache, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "content_digest" && !strings.Contains(path, ".staging-") {
			found = append(found, path)
		}
		return nil
	})
	if len(found) != 1 {
		t.Fatalf("content cache holds %d content_digest files, want 1: %v", len(found), found)
	}
	b, err := os.ReadFile(found[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Spec: §4.7.10, §7.5, §4.7.9 — server-source podium sync and podium verify
// read the version 3 record, check the presigned manifest document and
// resource against both digests, and verify the delivery signature over the
// sha384: hash; podium verify --content-hash refuses an uppercase digit and
// an unknown tag, and podium sign --content-hash signs nothing for them.
func TestDeliveryDigest_SyncAndVerify(t *testing.T) {
	t.Parallel()
	srv, _ := ddServer(t)
	env := srvSyncEnv(srv)

	tgt := t.TempDir()
	res := runPodium(t, "", env, syncArgs(srv.BaseURL, tgt)...)
	cliWantExit(t, res, 0, "sync over a version 3 record")
	if got, err := os.ReadFile(filepath.Join(tgt, ddID, "data", "big.bin")); err != nil || string(got) != ddBig {
		t.Fatalf("synced data/big.bin (%d bytes, %v) differs from the served resource", len(got), err)
	}
	if got, err := os.ReadFile(filepath.Join(tgt, ddID, "SKILL.md")); err != nil || string(got) != ddSkill {
		t.Fatalf("synced SKILL.md differs from the linked document (%v)", err)
	}

	res = runPodium(t, "", env, "verify", "--registry", srv.BaseURL, ddID)
	cliWantExit(t, res, 0, "podium verify over a version 3 record")
	cliContains(t, res.Stderr, "verify ok", "podium verify")

	hash := "sha256:" + strings.Repeat("ab", 32)
	res = runPodium(t, "", env, "sign", "--content-hash", hash)
	cliWantExit(t, res, 0, "podium sign --content-hash")
	envelope := strings.TrimSpace(res.Stdout)
	res = runPodium(t, "", env, "verify", "--content-hash", hash, "--signature", envelope)
	cliWantExit(t, res, 0, "podium verify --content-hash")
	for _, refused := range []string{"sha256:" + strings.Repeat("AB", 32), "sha3-256:" + strings.Repeat("ab", 32)} {
		res = runPodium(t, "", env, "verify", "--content-hash", refused, "--signature", envelope)
		cliWantExit(t, res, 1, "podium verify --content-hash "+refused)
		cliContains(t, res.Stderr, "signature", "podium verify --content-hash "+refused)
		res = runPodium(t, "", env, "sign", "--content-hash", refused)
		if res.Exit == 0 {
			t.Errorf("podium sign --content-hash %s exited 0 and printed %q", refused, res.Stdout)
		}
	}
}

// ddPython returns an interpreter that imports the Python SDK with its verify
// extra, so the SDK verifies delivery signatures, and false when only one
// without the extra is present.
func ddPython(t *testing.T) (string, bool) {
	t.Helper()
	for _, cand := range []string{"python3.13", "python3.12", "python3.11", "python3.10", "python3"} {
		bin, err := exec.LookPath(cand)
		if err != nil {
			continue
		}
		res := runBin(t, bin, "", []string{"PYTHONPATH=" + csPyDir(t)}, nil, 30*time.Second,
			"-c", "import sys; assert sys.version_info[:2] >= (3,10); import podium, cryptography")
		if res.Exit == 0 {
			return bin, true
		}
	}
	return csPython(t), false
}

// Spec: §4.7.10, §7.6.3 — both SDKs load and materialize the artifact over a
// version 3 record whose manifest document and one resource travel through
// presigned links, checking both digests and the delivery signature.
func TestDeliveryDigest_SDKsLoadAndMaterialize(t *testing.T) {
	t.Parallel()
	srv, pub := ddServer(t)
	t.Run("python", func(t *testing.T) {
		py, verify := ddPython(t)
		policy := []string{"PODIUM_SIGNATURE_VERIFY_KEY=" + pub, "PODIUM_VERIFY_SIGNATURES=always"}
		if !verify {
			if csRequireSDKs() {
				t.Fatal("PODIUM_E2E_REQUIRE_SDKS is set and no interpreter carries the cryptography package")
			}
			t.Logf("no interpreter carries the cryptography package; the Python SDK checks the digests under never")
			policy = []string{"PODIUM_VERIFY_SIGNATURES=never"}
		}
		res := csRunPy(t, py, srv.BaseURL,
			"import os, tempfile\nfrom podium import Client\nc = Client.from_env()\na = c.load_artifact('"+ddID+"')\n"+
				"d = tempfile.mkdtemp()\na.materialize(d, harness='none')\n"+
				"big = open(os.path.join(d, 'team', 'bigskill', 'data', 'big.bin')).read()\n"+
				"print('HASH', a.delivery_hash[:7], 'BIG', len(big))\n",
			append(policy, "HOME="+t.TempDir())...)
		csWantStdout(t, res, "HASH sha384: BIG "+strconv.Itoa(len(ddBig)))
	})
	t.Run("typescript", func(t *testing.T) {
		node := csNode(t)
		dir := t.TempDir()
		res := csRunTS(t, node, srv.BaseURL,
			"import { readFileSync } from 'node:fs';\nimport { join } from 'node:path';\nimport { Client } from "+csTSImport(t)+";\n"+
				"const c = new Client({ registry: process.env.PODIUM_REGISTRY, verifyKeys: "+strconv.Quote(pub)+" });\n"+
				"const a = await c.loadArtifact('"+ddID+"');\nawait a.materialize("+strconv.Quote(dir)+");\n"+
				"const big = readFileSync(join("+strconv.Quote(dir)+", 'team', 'bigskill', 'data', 'big.bin'), 'utf8');\n"+
				"console.log('HASH', a.delivery_hash.slice(0, 7), 'BIG', big.length);\n",
			"HOME="+t.TempDir())
		csWantStdout(t, res, "HASH sha384: BIG "+strconv.Itoa(len(ddBig)))
	})
}
