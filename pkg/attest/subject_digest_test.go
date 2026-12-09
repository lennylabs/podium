package attest_test

import (
	"crypto/sha256"
	"crypto/sha512"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/version"
)

// signerDigest2 is the /2 form of the package digest a signer's podium
// computes for files.
func signerDigest2(t *testing.T, files map[string][]byte) string {
	t.Helper()
	res := manifest.ResolvePackage(manifest.StoredDocuments(files[manifest.ArtifactFile], files[manifest.SkillFile]))
	sums, sums384 := map[string]attest.Sum{}, map[string]attest.Sum384{}
	for p, b := range files {
		sums[p], sums384[p] = sha256.Sum256(b), sha512.Sum384(b)
	}
	return attest.PackageDigest2(attest.NewPackage(res, sums).WithSHA384(sums384))
}

// signBoth returns a bundle of the fixture's default signer that lists name
// with the /1 digest and, when d2 is not empty, the sha384 member d2.
func (f *consumerFixture) signBoth(t *testing.T, name, d1, d2 string) []byte {
	t.Helper()
	sub := sigstoreharness.Subject{Name: name, SHA256: strings.TrimPrefix(d1, "sha256:"), SHA384: strings.TrimPrefix(d2, "sha384:")}
	b := f.h.DSSEBundle(sigstoreharness.Statement(t, slsaType, sub),
		sigstoreharness.WithTimestamp(sigstoreharness.TSAPrimary, sigstoreharness.WithGenTime(f.h.Clock().Add(time.Minute))))
	f.src.bundles[attest.AttestationDigest(b)] = b
	return b
}

// Spec: §4.7.11 (Subject digest, Attestation check steps 5 and 10), §7.5.3
// (Attestation members) — against a version 3 record, a subject that carries
// both forms passes and the result names the /2 form sync records; a subject
// with the /1 form alone passes with the /1 form; a subject whose sha384
// member names another value is refused with attestation_mismatch (subject);
// and a version 2 record, which yields no /2 form, matches no subject that
// carries a sha384 member.
func TestChecker_SubjectDigestRule(t *testing.T) {
	t.Parallel()
	f := newConsumerFixture(t)
	d2 := signerDigest2(t, map[string][]byte{"ARTIFACT.md": []byte(agentPlainMD)})
	if !strings.HasPrefix(d2, "sha384:") || len(d2) != len("sha384:")+96 {
		t.Fatalf("signer /2 digest = %q", d2)
	}
	v3 := f.served
	v3.Record.RecordVersion = version.DeliveryRecordV3
	c := f.checker(t, requireRule("require", "finance/**"))
	verify := func(served version.Served, bundle []byte) (attest.Result, error) {
		f.served = served
		f.setReferences(t, bundle)
		return f.verify(c, "finance/pay", "")
	}

	res, err := verify(v3, f.signBoth(t, "finance/pay@2.0.0", f.digest, d2))
	if err != nil || res.PackageDigest != d2 {
		t.Fatalf("both forms: package digest %q, err %v; want the /2 form %s", res.PackageDigest, err, d2)
	}
	res, err = verify(v3, f.signBoth(t, "finance/pay@2.0.0", f.digest, ""))
	if err != nil || res.PackageDigest != f.digest {
		t.Fatalf("/1 form alone: package digest %q, err %v; want %s", res.PackageDigest, err, f.digest)
	}
	_, err = verify(v3, f.signBoth(t, "finance/pay@2.0.0", f.digest, "sha384:"+strings.Repeat("e", 96)))
	wantFailure(t, err, attest.CodeAttestationMismatch, attest.ConstraintSubject)

	v2 := f.served
	v2.Record.RecordVersion = version.DeliveryRecordV2
	_, err = verify(v2, f.signBoth(t, "finance/pay@2.0.0", f.digest, d2))
	wantFailure(t, err, attest.CodeAttestationMismatch, attest.ConstraintSubject)
	if res, err := verify(v2, f.signBoth(t, "finance/pay@2.0.0", f.digest, "")); err != nil || res.PackageDigest != f.digest {
		t.Fatalf("version 2 record, /1 form alone: package digest %q, err %v", res.PackageDigest, err)
	}
}

// Spec: §4.7.11 (Attestation check, step 5) — a version 3 record yields the
// /2 form of each candidate from its SHA-384 document digests and resource
// content digests, equal to the form the signer computes from the files; a
// version 2 record and a record with a malformed resource content digest
// yield none.
func TestPackageDigestPairs_SecondForm(t *testing.T) {
	t.Parallel()
	body := []byte("notes\n")
	files := map[string][]byte{"ARTIFACT.md": []byte(agentPlainMD), "notes.md": body}
	rec := version.DeliveryRecord{ID: "finance/pay", Version: "2.0.0", Type: "agent", Sensitivity: "low",
		Frontmatter: agentPlainMD, ManifestBody: "Pay.\n", RecordVersion: version.DeliveryRecordV3,
		Resources:       map[string]string{"notes.md": attest.FileDigest(body)},
		ResourceDigests: map[string]string{"notes.md": version.ResourceContentDigest(body)}}
	pairs, err := attest.PackageDigestPairs(rec, attest.Lifecycle{})
	if err != nil || len(pairs) != 1 {
		t.Fatalf("pairs = %+v, %v", pairs, err)
	}
	if pairs[0].Digest != signerDigest(t, files) || pairs[0].Digest2 != signerDigest2(t, files) {
		t.Errorf("pair = %+v, want %s and %s", pairs[0], signerDigest(t, files), signerDigest2(t, files))
	}
	for name, mutate := range map[string]func(*version.DeliveryRecord){
		"version 2 record":       func(r *version.DeliveryRecord) { r.RecordVersion = version.DeliveryRecordV2 },
		"absent resource digest": func(r *version.DeliveryRecord) { r.ResourceDigests = nil },
		"uppercase resource digest": func(r *version.DeliveryRecord) {
			r.ResourceDigests = map[string]string{"notes.md": strings.ToUpper(version.ResourceContentDigest(body))}
		},
	} {
		r := rec
		mutate(&r)
		got, err := attest.PackageDigestPairs(r, attest.Lifecycle{})
		if err != nil || len(got) != 1 || got[0].Digest != pairs[0].Digest || got[0].Digest2 != "" {
			t.Errorf("%s: pairs = %+v, %v; want the /1 form alone", name, got, err)
		}
	}
}

// Spec: §4.7.6 (SHA-384 forms) — a package or layer with no SHA-384 digest
// for one of its files, or a subject with no /2 form, has no /2 form.
func TestDigest2_NeedsEverySecondFormInput(t *testing.T) {
	t.Parallel()
	res := manifest.ResolvePackage(manifest.StoredDocuments([]byte(agentPlainMD), nil))
	sums := map[string]attest.Sum{"ARTIFACT.md": sha256.Sum256([]byte(agentPlainMD)), "a.md": sha256.Sum256(nil)}
	partial := map[string]attest.Sum384{"ARTIFACT.md": sha512.Sum384([]byte(agentPlainMD))}
	if d := attest.PackageDigest2(attest.NewPackage(res, sums)); d != "" {
		t.Errorf("a package with no SHA-384 entries has the /2 form %s", d)
	}
	if d := attest.PackageDigest2(attest.NewPackage(res, sums).WithSHA384(partial)); d != "" {
		t.Errorf("a package missing a SHA-384 entry has the /2 form %s", d)
	}
	l := attest.Layer{Subjects: []attest.Subject{{Name: "a@1.0.0", Digest: "sha256:x"}}}
	if d := attest.LayerDigest2(l); d != "" {
		t.Errorf("a layer whose subject has no /2 form has the /2 form %s", d)
	}
	l = attest.Layer{Files: map[string]attest.Sum{"DOMAIN.md": {}}}
	if d := attest.LayerDigest2(l); d != "" {
		t.Errorf("a layer file with no SHA-384 digest gives the /2 form %s", d)
	}
}

// Spec: §7.3.5 (Importing bundles, pruning), §4.7.11 (Subject digest) — a
// subject matches a current subject when its sha256 member equals the /1
// form and its sha384 member, when it carries one, equals the /2 form, so
// a bundle whose only subject carries another sha384 value matches nothing
// and is pruned.
func TestCurrentSubjects_MatchUnderTheSubjectDigestRule(t *testing.T) {
	t.Parallel()
	d1, d2 := "sha256:"+strings.Repeat("a", 64), "sha384:"+strings.Repeat("b", 96)
	cur := attest.NewCurrentSubjects(attest.Subject{Name: ".podium/layer", Digest: d1, Digest2: d2},
		[]attest.Subject{{Name: "x@1.0.0", Digest: d1, Digest2: d2}})
	st := func(sha384 string) sign.AttestationStatement {
		digest := map[string]string{"sha256": strings.Repeat("a", 64)}
		if sha384 != "" {
			digest["sha384"] = sha384
		}
		return sign.AttestationStatement{Subjects: []sign.AttestationSubject{{Name: "x@1.0.0", Digest: digest}}}
	}
	for name, c := range map[string]struct {
		st   sign.AttestationStatement
		want int
	}{
		"both forms":        {st(strings.Repeat("b", 96)), 1},
		"the /1 form alone": {st(""), 1},
		"another sha384":    {st(strings.Repeat("c", 96)), 0},
	} {
		if got := cur.Matching(c.st); len(got) != c.want {
			t.Errorf("%s: matching = %v, want %d", name, got, c.want)
		}
		reason := attest.Prune(sign.BundleSummary{Statement: c.st}, nil, cur)
		if (reason == attest.PruneNoCurrentSubject) != (c.want == 0) {
			t.Errorf("%s: prune reason = %q", name, reason)
		}
	}
}
