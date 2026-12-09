package e2e

// End-to-end tests for both language SDKs against a registry whose signing
// key is an ML-DSA-87 key (§4.7.9, §4.7.10, §7.6.3): the registry, started
// from the compiled binary with a key that podium admin signing-key generate
// --algorithm ml-dsa-87 wrote, serves delivery record version 4, and each SDK
// given the registry's public key either verifies the record or, on a runtime
// without ML-DSA-87 (Node 22, or cryptography earlier than 48), refuses
// before its first request with config.signature_provider_unavailable.

import (
	"encoding/base64"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/version"
)

// mldsaRegistry starts a standalone registry that signs under a generated
// ML-DSA-87 key and returns it with the key's base64 public key.
func mldsaRegistry(t *testing.T) (*serverProc, string) {
	t.Helper()
	home := t.TempDir()
	keyPath := filepath.Join(home, "registry-signing.key")
	if res := signingKeyTool(t, nil, "generate", "--key-file", keyPath, "--algorithm", "ml-dsa-87"); res.Exit != 0 {
		t.Fatalf("signing-key generate --algorithm ml-dsa-87 exited %d\nstderr:\n%s", res.Exit, res.Stderr)
	}
	pub := base64.StdEncoding.EncodeToString(readKeyFile(t, keyPath).Public)
	srv := startServerArgs(t, rotationEnv(home, keyPath), "serve", "--standalone", "--layer-path", rehashRegistry(t))
	return srv, pub
}

// sdkMLDSAOutcome checks the line an SDK script prints: on a runtime that
// verifies ML-DSA-87, "LOAD 4 <layer>" naming the layer the registry's version
// 4 record frames; on any other runtime, the construction refusal with the
// runtime requirement and no offer of the never policy.
func sdkMLDSAOutcome(t *testing.T, res cliResult, capable bool, layer, requirement string) {
	t.Helper()
	if res.Exit != 0 {
		t.Fatalf("exit=%d\nstdout:\n%s\nstderr:\n%s", res.Exit, res.Stdout, res.Stderr)
	}
	// The log names the branch the runtime took, so a -v run shows whether the
	// lane verified or refused.
	t.Logf("SDK output: %s", strings.TrimSpace(res.Stdout))
	if capable {
		if want := "LOAD 4 " + layer; !strings.Contains(res.Stdout, want) {
			t.Errorf("stdout = %q, want %q\nstderr:\n%s", res.Stdout, want, res.Stderr)
		}
		return
	}
	if !strings.Contains(res.Stdout, "REFUSED config.signature_provider_unavailable") || !strings.Contains(res.Stdout, requirement) {
		t.Errorf("stdout = %q, want the refusal naming %q", res.Stdout, requirement)
	}
	if strings.Contains(res.Stdout, "never") {
		t.Errorf("the refusal offers the never policy: %q", res.Stdout)
	}
}

// Spec: §4.7.9 (Key formats), §4.7.10 (Record version 4, Delivery signature
// envelope), §7.6.3 — both SDKs given the ML-DSA-87 public key of a registry
// that signs under it name version 4, verify the version 4 record's ML-DSA-87
// delivery signature, and report the layer it frames; on a runtime without
// ML-DSA-87 each refuses with config.signature_provider_unavailable and names
// the runtime requirement.
// Matrix: §6.10 (config.signature_provider_unavailable)
func TestSDKs_VerifyRecordVersion4UnderAnMLDSA87Key(t *testing.T) {
	t.Parallel()
	srv, pub := mldsaRegistry(t)
	served := rawLoad(t, srv.BaseURL, rehashSkillID, "4")
	if served.Record.RecordVersion != version.DeliveryRecordV4 {
		t.Fatalf("the ML-DSA-87 registry served version %d, want 4", served.Record.RecordVersion)
	}
	layer := served.Record.Layer

	t.Run("python", func(t *testing.T) {
		py, verify := ddPython(t)
		if !verify {
			csSkip(t, "no interpreter carries the cryptography package the Python SDK verifies with")
		}
		res := csRunPy(t, py, srv.BaseURL,
			"from podium import Client, RegistryError, _delivery\n"+
				"print('CAPABLE', _delivery.mldsa_available())\n"+
				"try:\n"+
				"    c = Client(registry=__import__('os').environ['PODIUM_REGISTRY'], verify_keys="+strconv.Quote(pub)+")\n"+
				"    a = c.load_artifact('"+rehashSkillID+"')\n"+
				"    print('LOAD', a.delivery_record, a.layer)\n"+
				"except RegistryError as e:\n"+
				"    print('REFUSED', e.code, e.message)\n",
			"HOME="+t.TempDir())
		sdkMLDSAOutcome(t, res, strings.Contains(res.Stdout, "CAPABLE True"), layer, "cryptography 48 or later")
	})

	t.Run("typescript", func(t *testing.T) {
		node := csNode(t)
		delivery := strconv.Quote(filepath.Join(repoRoot(t), "sdks", "podium-ts", "src", "delivery.ts"))
		res := csRunTS(t, node, srv.BaseURL,
			"import { Client, RegistryError } from "+csTSImport(t)+";\n"+
				"import { mldsaAvailable } from "+delivery+";\n"+
				"console.log('CAPABLE', await mldsaAvailable());\n"+
				"try {\n"+
				"  const c = new Client({ registry: process.env.PODIUM_REGISTRY, verifyKeys: "+strconv.Quote(pub)+" });\n"+
				"  const a = await c.loadArtifact('"+rehashSkillID+"');\n"+
				"  console.log('LOAD', a.deliveryRecord, a.layer);\n"+
				"} catch (e) {\n"+
				"  if (!(e instanceof RegistryError)) throw e;\n"+
				"  console.log('REFUSED', e.code, e.message);\n"+
				"}\n",
			"HOME="+t.TempDir())
		sdkMLDSAOutcome(t, res, strings.Contains(res.Stdout, "CAPABLE true"), layer, "Node 24.15.0")
	})
}
