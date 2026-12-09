package cryptoprofile

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"
)

// Spec: §13.12 (Cryptography profile)
func TestParse_ProfileValues(t *testing.T) {
	cases := []struct {
		name    string
		value   string
		set     bool
		want    Profile
		refused bool
	}{
		{"unset", "", false, Default, false},
		{"default", "default", true, Default, false},
		{"cnsa2", "cnsa2", true, CNSA2, false},
		{"empty", "", true, "", true},
		{"white space", "  ", true, "", true},
		{"upper case", "CNSA2", true, "", true},
		{"padded", " cnsa2", true, "", true},
		{"unknown", "fips", true, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, err := Parse(tc.value, tc.set, "")
			if tc.refused {
				if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "config.invalid") || !strings.Contains(err.Error(), EnvProfile) {
					t.Fatalf("Parse(%q) = %v, want a config.invalid refusal naming %s", tc.value, err, EnvProfile)
				}
				return
			}
			if err != nil || s.Profile() != tc.want {
				t.Fatalf("Parse(%q) = %v, %v; want %s", tc.value, s.Profile(), err, tc.want)
			}
		})
	}
}

// Spec: §13.12 (Cryptography profile, Surfaces, Exception levels)
func TestParse_ExceptionEntries(t *testing.T) {
	s, err := Parse("cnsa2", true, " identity:cnsa1 ,, signing,  objectstore ,")
	if err != nil {
		t.Fatal(err)
	}
	if s.Level(Identity) != CNSA1Entry || s.Level(Signing) != BareEntry || s.Level(ObjectStore) != BareEntry || s.Level(Postgres) != NoEntry {
		t.Fatalf("levels: identity %v signing %v objectstore %v postgres %v", s.Level(Identity), s.Level(Signing), s.Level(ObjectStore), s.Level(Postgres))
	}
	if got := strings.Join(s.Entries(), ","); got != "identity:cnsa1,signing,objectstore" {
		t.Fatalf("Entries = %q", got)
	}
	if got := s.Describe(); got != "profile cnsa2, exceptions identity:cnsa1,signing,objectstore" {
		t.Fatalf("Describe = %q", got)
	}
	empty, err := Parse("", false, "   ")
	if err != nil || len(empty.Entries()) != 0 || empty.Describe() != "profile default, exceptions none" {
		t.Fatalf("white-space list: %v %v %q", empty.Entries(), err, empty.Describe())
	}
	for _, bad := range []string{"identty", "signing:cnsa1", "content-pin:cnsa1", "identity:cnsa2", "identity:", "postgres,postgres:cnsa1", "webhooks,webhooks"} {
		_, err := Parse("cnsa2", true, bad)
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), EnvExceptions) || !strings.Contains(err.Error(), "registry-client") {
			t.Errorf("Parse(exceptions %q) = %v, want config.invalid naming %s and listing the surfaces", bad, err, EnvExceptions)
		}
	}
	// Spec: §13.12 — the six ASCII white-space characters are trimmed and
	// no other character is, so each SDK reads one value as Go does.
	trimmed, err := Parse("cnsa2", true, " \t\n\v\f\rsigning \t\n\v\f\r")
	if err != nil || trimmed.Level(Signing) != BareEntry {
		t.Fatalf("ASCII white space around an entry: %v %v", trimmed.Level(Signing), err)
	}
	for _, kept := range []string{"\x1fsigning", "\ufeffsigning", "signing\u00a0", "\u0085signing", "\u2003signing"} {
		if _, err := Parse("cnsa2", true, kept); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "names no surface") {
			t.Errorf("Parse(exceptions %q) = %v, want the entry refused as naming no surface", kept, err)
		}
	}
	// Spec: §13.12 — the list is checked under both profiles.
	if _, err := Parse("", false, "nonsense"); err == nil {
		t.Error("an unknown surface under default was accepted")
	}
}

// Spec: §13.12 (Cryptography profile)
func TestFromEnv(t *testing.T) {
	env := map[string]string{EnvProfile: "cnsa2", EnvExceptions: "tracing:cnsa1"}
	s, err := FromEnv(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if err != nil || !s.CNSA2() || s.Level(Tracing) != CNSA1Entry {
		t.Fatalf("FromEnv: %v %v", s.Describe(), err)
	}
	var zero Settings
	if zero.Profile() != Default || zero.CNSA2() {
		t.Fatal("the zero Settings is not default")
	}
}

// Spec: §13.12 (Exception levels)
func TestAdmits(t *testing.T) {
	def, _ := Parse("", false, "")
	for _, c := range []Class{ClassOther, ClassCNSA1, ClassCNSA2} {
		if !def.Admits(Signing, c) {
			t.Errorf("default refused %v", c)
		}
	}
	s, _ := Parse("cnsa2", true, "identity:cnsa1,postgres")
	cases := []struct {
		surface Surface
		class   Class
		want    bool
	}{
		{Signing, ClassCNSA2, true},
		{Signing, ClassCNSA1, false},
		{Signing, ClassOther, false},
		{Identity, ClassCNSA1, true},
		{Identity, ClassOther, false},
		{Postgres, ClassCNSA1, true},
		{Postgres, ClassOther, true},
	}
	for _, tc := range cases {
		if got := s.Admits(tc.surface, tc.class); got != tc.want {
			t.Errorf("Admits(%s, %v) = %v, want %v", tc.surface, tc.class, got, tc.want)
		}
	}
	if Signing.AllowsCNSA1() || ContentPin.AllowsCNSA1() || !Identity.AllowsCNSA1() {
		t.Error("AllowsCNSA1 does not follow the levels column")
	}
	for _, l := range []Level{NoEntry, CNSA1Entry, BareEntry} {
		if l.String() == "" {
			t.Error("empty level name")
		}
	}
	for _, c := range []Class{ClassOther, ClassCNSA1, ClassCNSA2} {
		if c.String() == "" {
			t.Error("empty class name")
		}
	}
}

// Spec: §13.12 (Client certificates, Posture)
func TestPublicKeyClass(t *testing.T) {
	ml, _ := mldsa.GenerateKey(mldsa.MLDSA87())
	ml65, _ := mldsa.GenerateKey(mldsa.MLDSA65())
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	p256, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	edPub, _, _ := ed25519.GenerateKey(rand.Reader)
	rk, _ := rsa.GenerateKey(rand.Reader, 2048)
	cases := []struct {
		pub     any
		class   Class
		curve   bool
		describ string
	}{
		{ml.PublicKey(), ClassCNSA2, false, "ML-DSA-87"},
		{ml65.PublicKey(), ClassOther, false, "ML-DSA-65"},
		{&p384.PublicKey, ClassCNSA1, false, "ECDSA P-384"},
		{&p256.PublicKey, ClassOther, true, "ECDSA P-256"},
		{edPub, ClassOther, true, "Ed25519"},
		{&rk.PublicKey, ClassOther, false, "RSA-2048"},
		{"other", ClassOther, false, "string"},
	}
	for _, tc := range cases {
		if got := PublicKeyClass(tc.pub); got != tc.class {
			t.Errorf("PublicKeyClass(%T) = %v, want %v", tc.pub, got, tc.class)
		}
		if got := Curve256(tc.pub); got != tc.curve {
			t.Errorf("Curve256(%T) = %v", tc.pub, got)
		}
		if got := DescribePublicKey(tc.pub); got != tc.describ {
			t.Errorf("DescribePublicKey = %q, want %q", got, tc.describ)
		}
	}
}

// Spec: §13.12 (Client certificates)
func TestCertificatePublicKey(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "alice"}, NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	data := append(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte{1}}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	pub, err := CertificatePublicKey(data)
	if err != nil || PublicKeyClass(pub) != ClassCNSA1 {
		t.Fatalf("CertificatePublicKey: %v %v", pub, err)
	}
	if _, err := CertificatePublicKey([]byte("nothing")); err == nil {
		t.Error("no PEM block was accepted")
	}
	if _, err := CertificatePublicKey(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte{1, 2}})); err == nil {
		t.Error("a malformed certificate was accepted")
	}
}

// Spec: §6.10 (config.crypto_profile_violation), §13.12 (Evaluation)
func TestViolations_Err(t *testing.T) {
	s, _ := Parse("cnsa2", true, "")
	var v Violations
	v.Check(s, ClassOther, Violation{Surface: Postgres, Setting: "PODIUM_POSTGRES_DSN", Detail: "uses sslmode=prefer"})
	v.Check(s, ClassCNSA1, Violation{Surface: Identity, Setting: "PODIUM_RUNTIME_KEYS_PATH", Detail: "holds an ES384 record"})
	v.Check(s, ClassCNSA2, Violation{Surface: Signing, Setting: "PODIUM_SIGN_KEY_PATH", Detail: "holds an ML-DSA-87 key"})
	v.Check(s, ClassOther, Violation{Surface: Signing, Setting: "PODIUM_SIGN_KEY_PATH", Detail: "holds an Ed25519 signing key"})
	v.Check(s, ClassOther, Violation{Surface: Signing, Setting: "PODIUM_AUDIT_SIGNING_KEY_PATH", Detail: "holds an Ed25519 anchor key"})
	err := v.Err()
	if !errors.Is(err, ErrViolation) {
		t.Fatalf("Err = %v, want ErrViolation", err)
	}
	msg := err.Error()
	for _, want := range []string{"config.crypto_profile_violation:", "signing: PODIUM_SIGN_KEY_PATH holds an Ed25519 signing key (entry: signing)", "identity: PODIUM_RUNTIME_KEYS_PATH holds an ES384 record (entry: identity:cnsa1)", "postgres: PODIUM_POSTGRES_DSN uses sslmode=prefer (entry: postgres)", EnvExceptions} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q lacks %q", msg, want)
		}
	}
	if strings.Contains(msg, "ML-DSA-87 key") {
		t.Error("an admitted key was listed")
	}
	if strings.Index(msg, "signing:") > strings.Index(msg, "identity:") {
		t.Error("violations are not in the order of the surface table")
	}
	var ve *ViolationError
	if !errors.As(err, &ve) || len(ve.Violations) != 4 {
		t.Fatalf("ViolationError: %+v", ve)
	}
	got := v.Surfaces()
	if len(got) != 3 || got[0] != Signing || got[1] != Identity || got[2] != Postgres {
		t.Fatalf("Surfaces = %v", got)
	}
	if (Violations{}).Err() != nil {
		t.Error("no violation gave an error")
	}
}

// Spec: §13.12 (Posture)
func TestPostureStatesAndLines(t *testing.T) {
	def, _ := Parse("", false, "")
	if def.ConnectionState(Webhooks) != "" || def.KeyState(Signing, ClassOther) != "" {
		t.Fatal("default reports a cnsa2 state")
	}
	s, _ := Parse("cnsa2", true, "webhooks:cnsa1,tracing,signing,attestation:cnsa1")
	if s.ConnectionState(Embedding) != StateCNSA2 || s.ConnectionState(Webhooks) != StateExceptedCNSA1 || s.ConnectionState(Tracing) != StateExcepted {
		t.Fatal("connection states do not follow the entries")
	}
	if s.KeyState(Signing, ClassCNSA2) != StateCNSA2 || s.KeyState(Signing, ClassOther) != StateExcepted || s.KeyState(Attestation, ClassCNSA1) != StateExceptedCNSA1 || s.KeyState(Signing, ClassCNSA1) != StateExcepted {
		t.Fatal("key states do not follow the class and the entry")
	}
	table := Table{Settings: s, Rows: []Row{
		{Name: "signing", State: StateCNSA2, Setting: "ML-DSA-87 key 0011", NoStartupViolation: true},
		{Name: "inbound", State: StateOutside},
		{Name: "audit chain", Setting: "audit-event.v1, SHA-256 links", Warnings: []string{"the chain is audit-event.v1"}},
	}}
	got := strings.Join(table.Lines(), "\n")
	for _, want := range []string{
		"posture: cryptography profile cnsa2, exceptions webhooks:cnsa1,tracing,signing,attestation:cnsa1",
		"posture: signing: cnsa2, ML-DSA-87 key 0011 (the entry covers no startup violation)",
		"posture: inbound: outside Podium",
		"posture: audit chain: audit-event.v1, SHA-256 links",
		"posture: WARNING: audit chain: the chain is audit-event.v1",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("lines lack %q:\n%s", want, got)
		}
	}
}

// Spec: §13.12 (Posture)
func TestWeakerAndWithoutExceptions(t *testing.T) {
	if Weaker(StateCNSA2, StateExcepted) != StateExcepted || Weaker(StateExceptedCNSA1, StateCNSA2) != StateExceptedCNSA1 {
		t.Fatal("Weaker does not pick the weaker state")
	}
	if Weaker("", StateCNSA2) != StateCNSA2 || Weaker(StateCNSA2, StateNoCrypto) != StateCNSA2 {
		t.Fatal("an unranked state does not yield")
	}
	s, _ := Parse("cnsa2", true, "signing")
	w := s.WithoutExceptions()
	if !w.CNSA2() || w.Level(Signing) != NoEntry || len(w.Entries()) != 0 {
		t.Fatal("WithoutExceptions kept an entry or dropped the profile")
	}
}

// Spec: §13.12 (Evaluation) — a surface is strict under cnsa2 unless it has
// a bare entry, and a refusal at use carries its surface through a wrap.
func TestStrictAndUseError(t *testing.T) {
	def, _ := Parse("default", true, "")
	s, _ := Parse("cnsa2", true, "webhooks,content-pin,identity:cnsa1")
	cases := []struct {
		s       Settings
		surface Surface
		want    bool
	}{
		{def, Signing, false},
		{s, Signing, true},
		{s, Webhooks, false},
		{s, ContentPin, false},
		{s, Identity, true},
	}
	for _, tc := range cases {
		if got := tc.s.Strict(tc.surface); got != tc.want {
			t.Errorf("%s Strict(%s) = %v, want %v", tc.s.Profile(), tc.surface, got, tc.want)
		}
	}
	err := fmtWrap(&UseError{Surface: ContentPin, Detail: "refused"})
	if got := err.Error(); got != "load: "+CodeMaterializeViolation+": refused" {
		t.Errorf("Error = %q", got)
	}
	if surface, ok := UseSurface(err); !ok || surface != ContentPin {
		t.Errorf("UseSurface = %q, %v", surface, ok)
	}
	if _, ok := UseSurface(errors.New("other")); ok {
		t.Error("UseSurface admitted an error without a surface")
	}
}

// fmtWrap wraps err the way a caller adds an operation prefix.
func fmtWrap(err error) error { return &wrapped{err} }

type wrapped struct{ err error }

func (w *wrapped) Error() string { return "load: " + w.err.Error() }
func (w *wrapped) Unwrap() error { return w.err }
