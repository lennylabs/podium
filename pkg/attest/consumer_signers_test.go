package attest_test

import (
	"crypto"
	"crypto/mldsa"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/sign"
)

// Spec: §4.7.11 (Key-based signers, Attestation check) — a consumer accepts
// a bundle signed with an ECDSA P-384 key over SHA-384 or an ML-DSA-87 key
// under the empty context for a key-based signer of that key, reported with
// the key's identifier, and refuses a P-384 signature over SHA-256 with the
// reason signature.
func TestChecker_KeySignerAlgorithms(t *testing.T) {
	t.Parallel()
	for name, key := range map[string]crypto.Signer{
		"P-384":     sh.NewP384SigningKey(t),
		"ML-DSA-87": sh.NewMLDSASigningKey(t, mldsa.MLDSA87()),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newConsumerFixture(t)
			pem, _ := json.Marshal(sh.PublicKeyPEM(t, key.Public()))
			rule := `{"ids":["finance/**"],"mode":"require","requirements":[{"signers":[{"public_key":` + string(pem) + `}]}]}`
			subject := sh.Subject{Name: "finance/pay@2.0.0", SHA256: strings.TrimPrefix(f.digest, "sha256:")}
			b := f.h.DSSEBundle(sh.Statement(t, slsaType, subject), sh.WithSigningKey(key))
			f.src.bundles[attest.AttestationDigest(b)] = b
			f.setReferences(t, b)
			c := f.checker(t, rule)
			res, err := f.verify(c, "finance/pay", "")
			if err != nil {
				t.Fatal(err)
			}
			if a := res.Accepted[0]; a.Identity != sh.KeyIdentifier(t, key.Public()) {
				t.Fatalf("accepted = %+v", a)
			}
		})
	}
	f := newConsumerFixture(t)
	key := sh.NewP384SigningKey(t)
	pem, _ := json.Marshal(sh.PublicKeyPEM(t, key.Public()))
	rule := `{"ids":["finance/**"],"mode":"require","requirements":[{"signers":[{"public_key":` + string(pem) + `}]}]}`
	subject := sh.Subject{Name: "finance/pay@2.0.0", SHA256: strings.TrimPrefix(f.digest, "sha256:")}
	b := f.h.DSSEBundle(sh.Statement(t, slsaType, subject), sh.WithSigningKey(key), sh.WithSigningHash(crypto.SHA256))
	f.src.bundles[attest.AttestationDigest(b)] = b
	f.setReferences(t, b)
	_, err := f.verify(f.checker(t, rule), "finance/pay", "")
	wantFailure(t, err, attest.CodeAttestationInvalid, string(sign.ReasonSignature))
}

// Spec: §4.7.11 (Consumer trust policy) — a policy file takes the
// public_good member with timestamp, and an instance object takes
// timestamp, each optional or required; another value, another member of
// public_good, and a public_good that is not an object refuse the file.
func TestParsePolicyDocument_TimestampOption(t *testing.T) {
	t.Parallel()
	inst := `{"name":"acme","trusted_root_file":"r.json","transparency_log":"required","timestamp":"required"}`
	doc, err := attest.ParsePolicyDocument([]byte(`{"version":1,"public_good":{"timestamp":"required"},"instances":[` + inst + `],"rules":[]}`))
	if err != nil || !doc.PublicGoodTimestampRequired || !doc.Instances[0].TimestampRequired {
		t.Fatalf("doc %+v, %v", doc, err)
	}
	doc, err = attest.ParsePolicyDocument([]byte(`{"version":1,"public_good":{"timestamp":"optional"},"instances":[` + strings.Replace(inst, "required\"}", "optional\"}", 1) + `],"rules":[]}`))
	if err != nil || doc.PublicGoodTimestampRequired || doc.Instances[0].TimestampRequired {
		t.Fatalf("optional doc %+v, %v", doc, err)
	}
	doc, err = attest.ParsePolicyDocument([]byte(`{"version":1,"public_good":{},"rules":[]}`))
	if err != nil || doc.PublicGoodTimestampRequired {
		t.Fatalf("empty public_good %+v, %v", doc, err)
	}
	for name, text := range map[string]string{
		"value":          `{"version":1,"public_good":{"timestamp":"always"},"rules":[]}`,
		"not a string":   `{"version":1,"public_good":{"timestamp":true},"rules":[]}`,
		"other member":   `{"version":1,"public_good":{"timestamps":"required"},"rules":[]}`,
		"not an object":  `{"version":1,"public_good":"required","rules":[]}`,
		"instance value": `{"version":1,"instances":[` + strings.Replace(inst, `"timestamp":"required"`, `"timestamp":"Required"`, 1) + `],"rules":[]}`,
		"member twice":   `{"version":1,"public_good":{"timestamp":"required","timestamp":"optional"},"rules":[]}`,
	} {
		_, err := attest.ParsePolicyDocument([]byte(text))
		if f, ok := attest.FailureOf(err); !ok || f.Code != attest.CodePolicyUnavailable {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// tlogPublicGood is a public-good instance whose root lists the harness's
// logs, as the public-good root does.
func tlogPublicGood(t *testing.T, h *sh.Harness) sign.AttestationInstance {
	t.Helper()
	root, err := sign.ParseAttestationRoot(h.TrustedRootJSON(sh.WithCTLogKey()))
	if err != nil {
		t.Fatal(err)
	}
	return sign.AttestationInstance{Root: root, TransparencyLog: true, CertificateTransparency: true}
}

// Spec: §4.7.11 (Timestamp option, Policy sources, Attestation check) — a
// consumer refuses, with the reason time, a public-good bundle whose only
// time is a signed entry timestamp once any policy file it loads sets
// public_good.timestamp to required, a repository-source file included,
// and accepts it otherwise; a bundle with an RFC 3161 timestamp passes
// under required.
func TestChecker_PublicGoodTimestampOption(t *testing.T) {
	t.Parallel()
	pgRule := `{"ids":["finance/**"],"mode":"require","requirements":[{"predicate_type":"` + slsaType + `","signers":[` + emailSignerJSON + `]}]}`
	pgRule = strings.Replace(pgRule, `,"instance":"github"`, "", 1)
	run := func(t *testing.T, repoRequires bool, opts ...sh.BundleOpt) error {
		f := newConsumerFixture(t)
		pg := tlogPublicGood(t, f.h)
		all := append([]sh.BundleOpt{sh.WithSCT(), sh.WithRekorV1Entry()}, opts...)
		b := f.h.DSSEBundle(sh.Statement(t, slsaType, sh.Subject{Name: "finance/pay@2.0.0", SHA256: strings.TrimPrefix(f.digest, "sha256:")}), all...)
		f.src.bundles[attest.AttestationDigest(b)] = b
		f.setReferences(t, b)
		user := writePolicy(t, f.h, `{"version":1,"rules":[`+pgRule+`]}`, pg)
		repoText := `{"version":1,"rules":[]}`
		if repoRequires {
			repoText = `{"version":1,"public_good":{"timestamp":"required"},"rules":[]}`
		}
		repo := writePolicy(t, f.h, repoText, pg)
		p, err := attest.NewPolicy(attest.Source{Class: attest.UserSource, Files: []*attest.PolicyFile{user}},
			attest.Source{Class: attest.RepositorySource, Files: []*attest.PolicyFile{repo}})
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.verify(&attest.Checker{Policy: p, Bundles: f.src}, "finance/pay", "")
		return err
	}
	if err := run(t, false); err != nil {
		t.Fatalf("optional: %v", err)
	}
	wantFailure(t, run(t, true), attest.CodeAttestationInvalid, string(sign.ReasonTime))
	if err := run(t, true, sh.WithTimestamp(sh.TSAPrimary)); err != nil {
		t.Fatalf("required with an RFC 3161 timestamp: %v", err)
	}
}

// Spec: §4.7.11 (Consumer trust policy, Policy sources) — the timestamp
// option of a file instance applies to the instance of that file alone.
func TestLoadPolicyFile_InstanceTimestampOption(t *testing.T) {
	t.Parallel()
	h := sh.New(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "r.json"), h.TrustedRootJSON(sh.WithCTLogKey()), 0o600); err != nil {
		t.Fatal(err)
	}
	load := func(name, ts string) *attest.PolicyFile {
		p := filepath.Join(dir, name)
		text := `{"version":1,"instances":[{"name":"acme","trusted_root_file":"r.json","transparency_log":"required"` + ts + `}],"rules":[]}`
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		f, err := attest.LoadPolicyFile(p, sign.AttestationInstance{}, time.Unix(0, 0))
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	a, b := load("a.json", `,"timestamp":"required"`), load("b.json", "")
	if _, err := attest.NewPolicy(attest.Source{Class: attest.UserSource, Files: []*attest.PolicyFile{a, b}}); err != nil {
		t.Fatal(err)
	}
	ia, _ := a.Instance("acme")
	ib, _ := b.Instance("acme")
	if !ia.TimestampRequired || ib.TimestampRequired {
		t.Fatalf("a %v, b %v", ia.TimestampRequired, ib.TimestampRequired)
	}
}
