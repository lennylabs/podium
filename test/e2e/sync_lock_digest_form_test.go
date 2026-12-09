package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/registry/filesystem"
)

// signE2ELayerForms signs the layer at dir with one bundle whose subjects
// carry the /1 form of each digest and, when both is true, the /2 form in
// their sha384 member, and replaces the layer's attestation directory with
// it.
func signE2ELayerForms(t *testing.T, h *sh.Harness, dir string, both bool) {
	t.Helper()
	content, err := filesystem.LayerContent(filesystem.Layer{ID: "team", Path: dir})
	if err != nil {
		t.Fatal(err)
	}
	second := func(d string) string {
		if !both {
			return ""
		}
		return strings.TrimPrefix(d, "sha384:")
	}
	subjects := []sh.Subject{{Name: ".podium/layer", SHA256: strings.TrimPrefix(attest.LayerDigest(content), "sha256:"),
		SHA384: second(attest.LayerDigest2(content))}}
	for _, s := range content.Subjects {
		subjects = append(subjects, sh.Subject{Name: s.Name, SHA256: strings.TrimPrefix(s.Digest, "sha256:"), SHA384: second(s.Digest2)})
	}
	bundle := h.DSSEBundle(sh.Statement(t, "https://slsa.dev/provenance/v1", subjects...),
		sh.WithTimestamp(sh.TSAPrimary, sh.WithGenTime(h.Clock().Add(time.Minute))))
	attDir := filepath.Join(dir, ".podium", "attestations")
	if err := os.RemoveAll(attDir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(attDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(attDir, attest.BundleFileName(bundle)), bundle, 0o644); err != nil {
		t.Fatal(err)
	}
}

// Spec: §7.5.3 (Attestation members), §13.11.3, §11 — a filesystem-source
// sync and a server-source sync of one layer directory record the same
// package_digest for each artifact: the /2 form, sha384:, when the accepted
// bundle's subjects carry it, and the /1 form, sha256:, when they list the
// /1 form alone. The lock stays version 2 in both cases.
func TestSyncAttestation_LockRecordsTheSecondDigestForm(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		both   bool
		prefix string
	}{{"both forms", true, "sha384:"}, {"the /1 form alone", false, "sha256:"}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := sh.New(t)
			reg := filepath.Join(t.TempDir(), "team")
			if err := os.MkdirAll(reg, 0o755); err != nil {
				t.Fatal(err)
			}
			for p, body := range map[string]string{
				"finance/ap/pay/ARTIFACT.md":      agentArtifact("pay"),
				"finance/close/books/ARTIFACT.md": agentArtifact("books"),
			} {
				writeE2EFile(t, mkdirE2E(t, filepath.Join(reg, filepath.Dir(p))), filepath.Base(p), []byte(body))
			}
			signE2ELayerForms(t, h, reg, c.both)
			policy := consumerPolicyE2E(t, h, consumerRuleE2E("require", sh.DefaultSAN, "finance/**"))

			fsHome, fsTarget := t.TempDir(), t.TempDir()
			res := runPodium(t, "", []string{"HOME=" + fsHome, "USERPROFILE=" + fsHome, "PODIUM_ATTESTATION_POLICY_FILE=" + policy},
				"sync", "--registry", reg, "--target", fsTarget, "--harness", "none")
			cliWantExit(t, res, 0, "filesystem-source sync")

			home := t.TempDir()
			rootFile := writeE2EFile(t, home, "github.json", h.TrustedRootJSON(sh.GitHubStyleRoot()...))
			cfgPath := writeE2EFile(t, home, "registry.yaml", []byte("registry:\n  sigstore:\n    instances:\n      - name: github\n        trusted_root: "+rootFile+"\n"))
			srv := startServerArgs(t, []string{"HOME=" + home, "PODIUM_CONFIG_FILE=" + cfgPath, "PODIUM_INGEST_OFFLINE=true"}, "serve", "--standalone")
			env := brEnv(srv.BaseURL)
			cliWantExit(t, runPodium(t, "", env, "layer", "register", "--id", "team", "--local", reg, "--trust", "require",
				"--trust-signer", sh.DefaultIssuer+"="+sh.DefaultSAN, "--trust-instance", "github"), 0, "register")
			cliWantExit(t, runPodium(t, "", env, "layer", "reingest", "team"), 0, "reingest")
			clientHome, srvTarget := t.TempDir(), t.TempDir()
			res = runPodium(t, "", append([]string{"HOME=" + clientHome, "USERPROFILE=" + clientHome, "PODIUM_ATTESTATION_POLICY_FILE=" + policy}, env...),
				"sync", "--target", srvTarget, "--harness", "none")
			cliWantExit(t, res, 0, "server-source sync")

			fsLock, srvLock := readE2ELock(t, fsTarget), readE2ELock(t, srvTarget)
			if fsLock.Version != 2 || srvLock.Version != 2 || len(fsLock.Artifacts) != 2 || len(srvLock.Artifacts) != 2 {
				t.Fatalf("locks = %+v and %+v", fsLock, srvLock)
			}
			for i, a := range fsLock.Artifacts {
				b := srvLock.Artifacts[i]
				if a.ID != b.ID || a.PackageDigest != b.PackageDigest || !strings.HasPrefix(a.PackageDigest, c.prefix) {
					t.Errorf("entry %d: filesystem %s %s, server %s %s; want one %s value", i, a.ID, a.PackageDigest, b.ID, b.PackageDigest, c.prefix)
				}
			}
		})
	}
}
