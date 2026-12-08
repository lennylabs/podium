package e2e

// End-to-end tests for the algorithm of a newly generated registry key
// (§4.7.9, §13.10, §13.12): through the compiled binaries, a standalone
// registry's first start writes an ML-DSA-87 key and serves record version 4,
// `podium admin signing-key generate` defaults to ML-DSA-87, a registry that
// regenerates a lost key gets an ML-DSA-87 key, and the documented Ed25519 key
// written before the first start keeps the registry on record version 3 with
// the startup warning. An SDK on the registry's host reads the generated key
// by default, so it verifies version 4 on a runtime with ML-DSA-87 and
// otherwise refuses with config.signature_provider_unavailable.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/lennylabs/podium/internal/testharness/cmdharness"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/version"
)

// deliveryKeysPage is the operator page that documents key generation.
const deliveryKeysPage = "docs/signing-and-attestation/registry/delivery-keys.md"

// Spec: §4.7.9 (Signing), §13.10, §13.12 (Signing) — a standalone registry with
// no key file generates an ML-DSA-87 key at the default path on its first
// start, logs no Ed25519 warning, and serves record version 4 to a request
// that names 3, 4, or no version. podium-mcp under the default policy, reading
// the key file, loads the artifact.
func TestDefaultKey_FirstStartGeneratesMLDSA87(t *testing.T) {
	t.Parallel()
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir()}, "serve", "--standalone", "--layer-path", rehashRegistry(t))
	kf := readKeyFile(t, homeKeyFile(srv.Home))
	if kf.Private.Algorithm() != sign.AlgorithmMLDSA87 || !kf.Private.Public().Equal(kf.Public) {
		t.Fatalf("the first start generated a %s key, want an ML-DSA-87 keypair", kf.Private.Algorithm())
	}
	if log := srv.log(); strings.Contains(log, "is an Ed25519 key") {
		t.Errorf("a registry with a generated key logged the Ed25519 warning:\n%s", log)
	}
	for _, header := range []string{"3", "4", ""} {
		served := rawLoad(t, srv.BaseURL, rehashSkillID, header)
		if served.Record.RecordVersion != version.DeliveryRecordV4 || !strings.Contains(served.Signature, `"key_id":"`+kf.Public.KeyID()+`"`) {
			t.Errorf("header %q: served version %d, want version 4 under %s", header, served.Record.RecordVersion, kf.Public.KeyID())
		}
	}
	if errStr, res := bridgeLoad(t, srv.BaseURL, rehashSkillID, srvSyncEnv(srv)...); errStr != "" {
		t.Errorf("podium-mcp load under the generated key = %q\nstderr: %s", errStr, res.Stderr)
	}
}

// Spec: §13.12 (Signing) — `podium admin signing-key generate` without
// --algorithm writes an ML-DSA-87 keypair and prints no warning; the Ed25519
// warning belongs to rotate.
func TestDefaultKey_GenerateDefaultsToMLDSA87(t *testing.T) {
	t.Parallel()
	keyPath := filepath.Join(t.TempDir(), "registry-signing.key")
	res := generateKeyFile(t, keyPath)
	kf := readKeyFile(t, keyPath)
	if kf.Private.Algorithm() != sign.AlgorithmMLDSA87 || kf.Public.Algorithm() != sign.AlgorithmMLDSA87 {
		t.Errorf("generate wrote a %s key, want ml-dsa-87", kf.Private.Algorithm())
	}
	if res.Stderr != "" {
		t.Errorf("generate wrote to standard error: %q", res.Stderr)
	}
}

// Spec: §13.12 (Signing) — a registry whose Ed25519 key file is lost
// generates a fresh ML-DSA-87 key on its next start, whatever the algorithm of
// the lost key, and serves record version 4 from that start; the row the lost
// key signed is refused at stored-row admission.
// Matrix: §6.10 (materialize.signature_invalid)
func TestDefaultKey_LostKeyRegeneratesMLDSA87(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	keyPath := writeEd25519StandaloneKey(t, home)
	reg := rehashRegistry(t)
	first := startServerArgs(t, []string{"HOME=" + home}, "serve", "--standalone", "--layer-path", reg)
	if v := rawLoad(t, first.BaseURL, rehashSkillID, "4").Record.RecordVersion; v != version.DeliveryRecordV3 {
		t.Fatalf("the Ed25519 registry served version %d, want 3", v)
	}
	stopProc(first.cmd)
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}

	second := startServerArgs(t, []string{"HOME=" + home}, "serve", "--standalone", "--layer-path", reg)
	if kf := readKeyFile(t, keyPath); kf.Private.Algorithm() != sign.AlgorithmMLDSA87 {
		t.Fatalf("the regenerated key is %s, want ml-dsa-87", kf.Private.Algorithm())
	}
	if errStr, res := bridgeLoad(t, second.BaseURL, rehashSkillID, srvSyncEnv(second)...); !strings.HasPrefix(errStr, "materialize.signature_invalid") {
		t.Errorf("load of the row the lost key signed = %q, want materialize.signature_invalid\nstderr: %s", errStr, res.Stderr)
	}
	if !strings.Contains(second.log(), "registry signing key: key_id") || strings.Contains(second.log(), "is an Ed25519 key") {
		t.Errorf("the regenerated key's start log names no ML-DSA-87 signing key:\n%s", second.log())
	}
}

// Spec: §13.12 (Signing), §4.7.10 — the documented command that writes an
// Ed25519 key file before the first start, run verbatim, gives a registry
// that signs under that key, serves record version 3 to a request that names
// 4, and logs the Ed25519 warning.
func TestDefaultKey_DocumentedEd25519KeyBeforeTheFirstStart(t *testing.T) {
	t.Parallel()
	block := docBashBlock(t, deliveryKeysPage, "--algorithm ed25519")
	home := t.TempDir()
	binDir := filepath.Dir(cmdharness.Bin(t, "podium"))
	res := runDocBlock(t, []string{"HOME=" + home, "PATH=" + binDir + string(os.PathListSeparator) + os.Getenv("PATH")}, block)
	if res.Exit != 0 {
		t.Fatalf("documented Ed25519 key generation exit=%d\nstdout=%s\nstderr=%s", res.Exit, res.Stdout, res.Stderr)
	}
	kf := readKeyFile(t, homeKeyFile(home))
	if kf.Private.Algorithm() != sign.AlgorithmEd25519 {
		t.Fatalf("the documented command wrote a %s key, want ed25519", kf.Private.Algorithm())
	}
	srv := startServerArgs(t, []string{"HOME=" + home}, "serve", "--standalone", "--layer-path", rehashRegistry(t))
	if v := rawLoad(t, srv.BaseURL, rehashSkillID, "4").Record.RecordVersion; v != version.DeliveryRecordV3 {
		t.Errorf("the registry on the documented Ed25519 key served version %d, want 3", v)
	}
	if log := srv.log(); !strings.Contains(log, "registry signing key "+kf.Public.KeyID()+" is an Ed25519 key") {
		t.Errorf("the registry on the documented Ed25519 key logged no warning:\n%s", log)
	}
}

// Spec: §4.7.9, §7.6.3, §13.12 (Signing) — both SDKs on the registry's host,
// given no key list, read the generated key file: on a runtime that verifies
// ML-DSA-87 each verifies the version 4 record, and on any other runtime each
// refuses before its first request with config.signature_provider_unavailable
// naming the runtime requirement.
// Matrix: §6.10 (config.signature_provider_unavailable)
func TestDefaultKey_SDKsReadTheGeneratedKey(t *testing.T) {
	t.Parallel()
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir()}, "serve", "--standalone", "--layer-path", rehashRegistry(t))
	layer := rawLoad(t, srv.BaseURL, rehashSkillID, "4").Record.Layer
	env := append(srvSyncEnv(srv), "HOME="+t.TempDir())

	t.Run("python", func(t *testing.T) {
		py, verify := ddPython(t)
		if !verify {
			csSkip(t, "no interpreter carries the cryptography package the Python SDK verifies with")
		}
		res := csRunPy(t, py, srv.BaseURL,
			"from podium import Client, RegistryError, _delivery\n"+
				"print('CAPABLE', _delivery.mldsa_available())\n"+
				"try:\n"+
				"    a = Client.from_env().load_artifact('"+rehashSkillID+"')\n"+
				"    print('LOAD', a.delivery_record, a.layer)\n"+
				"except RegistryError as e:\n"+
				"    print('REFUSED', e.code, e.message)\n",
			env...)
		sdkMLDSAOutcome(t, res, strings.Contains(res.Stdout, "CAPABLE True"), layer, "cryptography 48 or later")
	})

	t.Run("typescript", func(t *testing.T) {
		node := csNode(t)
		delivery := filepath.Join(repoRoot(t), "sdks", "podium-ts", "src", "delivery.ts")
		res := csRunTS(t, node, srv.BaseURL,
			"import { Client, RegistryError } from "+csTSImport(t)+";\n"+
				"import { mldsaAvailable } from "+strconv.Quote(delivery)+";\n"+
				"console.log('CAPABLE', await mldsaAvailable());\n"+
				"try {\n"+
				"  const a = await new Client({ registry: process.env.PODIUM_REGISTRY }).loadArtifact('"+rehashSkillID+"');\n"+
				"  console.log('LOAD', a.deliveryRecord, a.layer);\n"+
				"} catch (e) {\n"+
				"  if (!(e instanceof RegistryError)) throw e;\n"+
				"  console.log('REFUSED', e.code, e.message);\n"+
				"}\n",
			env...)
		sdkMLDSAOutcome(t, res, strings.Contains(res.Stdout, "CAPABLE true"), layer, "Node 24.15.0")
	})
}
