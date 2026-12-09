package outbound

import (
	"bufio"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/cryptoprofile"
)

// settings parses the profile and the exceptions or fails the test.
func settings(t *testing.T, profile, exceptions string) cryptoprofile.Settings {
	t.Helper()
	s, err := cryptoprofile.Parse(profile, profile != "", exceptions)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// testCert is a certificate with its key.
type testCert struct {
	cert *x509.Certificate
	key  crypto.Signer
}

// newKey generates a key of kind: "mldsa", "p384", "p256", or "rsa2048".
func newKey(t *testing.T, kind string) crypto.Signer {
	t.Helper()
	switch kind {
	case "mldsa":
		k, err := mldsa.GenerateKey(mldsa.MLDSA87())
		if err != nil {
			t.Fatal(err)
		}
		return k
	case "p384":
		k, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
		return k
	case "p256":
		k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		return k
	}
	k, _ := rsa.GenerateKey(rand.Reader, 2048)
	return k
}

// issue creates a certificate for key, signed by parent or self-signed,
// with the signer's default signature algorithm or the one alg names.
func issue(t *testing.T, name string, key crypto.Signer, parent *testCert, ca bool, alg ...x509.SignatureAlgorithm) *testCert {
	t.Helper()
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: name},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		DNSNames:     []string{"127.0.0.1", "localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	if len(alg) > 0 {
		tmpl.SignatureAlgorithm = alg[0]
	}
	if ca {
		tmpl.IsCA, tmpl.BasicConstraintsValid, tmpl.KeyUsage = true, true, x509.KeyUsageCertSign
	}
	signerCert, signerKey := tmpl, key
	if parent != nil {
		signerCert, signerKey = parent.cert, parent.key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, signerCert, key.Public(), signerKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &testCert{cert: cert, key: key}
}

// state is a connection state that meets every check, with a leaf and a
// chain the caller replaces.
func state(leaf *testCert, chain ...*testCert) tls.ConnectionState {
	cs := tls.ConnectionState{
		Version:          tls.VersionTLS13,
		CurveID:          tls.SecP384r1MLKEM1024,
		CipherSuite:      tls.TLS_AES_256_GCM_SHA384,
		ServerName:       "db.acme.com",
		PeerCertificates: []*x509.Certificate{leaf.cert},
	}
	if len(chain) > 0 {
		v := []*x509.Certificate{leaf.cert}
		for _, c := range chain {
			v = append(v, c.cert)
		}
		cs.VerifiedChains = [][]*x509.Certificate{v}
	}
	return cs
}

// Spec: §13.12 (TLS under cnsa2) — the session checks, at no entry and at
// :cnsa1, each refusing with a materialize.crypto_profile_violation error
// that names the surface, the host, and the check.
func TestVerifier_SessionChecks(t *testing.T) {
	mlCA := issue(t, "ml-ca", newKey(t, "mldsa"), nil, true)
	mlLeaf := issue(t, "ml-leaf", newKey(t, "mldsa"), mlCA, false)
	p384CA := issue(t, "p384-ca", newKey(t, "p384"), nil, true)
	p384Leaf := issue(t, "p384-leaf", newKey(t, "p384"), p384CA, false)
	p256CA := issue(t, "p256-ca", newKey(t, "p256"), nil, true)
	p256Leaf := issue(t, "p256-leaf", newKey(t, "p256"), p256CA, false)
	rsaLeaf := issue(t, "rsa-leaf", newKey(t, "rsa"), mlCA, false)
	// A P-384 leaf whose P-256 issuer signs with SHA-384.
	p384UnderP256 := issue(t, "p384-under-p256", newKey(t, "p384"), p256CA, false, x509.ECDSAWithSHA384)

	var logged []string
	strict := New(settings(t, "cnsa2", ""), WithRefusalLog(func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }))
	cnsa1 := New(settings(t, "cnsa2", "embedding:cnsa1"))
	verify := strict.TLSConfig(cryptoprofile.Embedding).VerifyConnection
	verify1 := cnsa1.TLSConfig(cryptoprofile.Embedding).VerifyConnection

	mutate := func(f func(*tls.ConnectionState)) tls.ConnectionState {
		cs := state(mlLeaf, mlCA)
		f(&cs)
		return cs
	}
	cases := []struct {
		name          string
		cs            tls.ConnectionState
		strict, cnsa1 string // the check each refuses with, "" when admitted
	}{
		{"ML-DSA-87 chain", state(mlLeaf, mlCA), "", ""},
		{"TLS 1.2", mutate(func(c *tls.ConnectionState) { c.Version = tls.VersionTLS12 }), "TLS 1.2", "TLS 1.2"},
		{"X25519", mutate(func(c *tls.ConnectionState) { c.CurveID = tls.X25519 }), "X25519", "X25519"},
		{"P-384 group", mutate(func(c *tls.ConnectionState) { c.CurveID = tls.CurveP384 }), "CurveP384", ""},
		{"MLKEM1024 group", mutate(func(c *tls.ConnectionState) { c.CurveID = tls.MLKEM1024 }), "", ""},
		{"AES-128", mutate(func(c *tls.ConnectionState) { c.CipherSuite = tls.TLS_AES_128_GCM_SHA256 }), "TLS_AES_128_GCM_SHA256", "TLS_AES_128_GCM_SHA256"},
		{"P-384 chain", state(p384Leaf, p384CA), "ECDSA P-384 key", ""},
		{"P-256 leaf", state(p256Leaf, p256CA), "ECDSA P-256 key", "ECDSA P-256 key"},
		{"RSA leaf", state(rsaLeaf, mlCA), "RSA-2048 key", "RSA-2048 key"},
		{"P-256 CA signing with SHA-384", state(p384UnderP256, p256CA), "ECDSA P-384 key", `certificate authority "p256-ca"`},
		{"no chain verified", state(mlLeaf), "", ""},
	}
	for _, tc := range cases {
		for _, run := range []struct {
			name, want string
			verify     func(tls.ConnectionState) error
		}{{"strict", tc.strict, verify}, {"cnsa1", tc.cnsa1, verify1}} {
			err := run.verify(tc.cs)
			if run.want == "" {
				if err != nil {
					t.Errorf("%s %s: refused %v", tc.name, run.name, err)
				}
				continue
			}
			r, ok := AsRefusal(err)
			if !ok || !strings.Contains(r.Check, run.want) || r.Surface != cryptoprofile.Embedding || r.Host != "db.acme.com" {
				t.Errorf("%s %s: err = %v, want a refusal naming %q", tc.name, run.name, err, run.want)
				continue
			}
			if !strings.HasPrefix(err.Error(), "materialize.crypto_profile_violation: the cnsa2 profile refused the TLS session with db.acme.com on the embedding surface: ") {
				t.Errorf("message = %q", err.Error())
			}
		}
	}
	if len(logged) == 0 || !strings.HasPrefix(logged[0], "cnsa2: refused the TLS session with db.acme.com on the embedding surface: ") {
		t.Errorf("refusal log = %q", logged)
	}
	if _, ok := AsRefusal(errors.New("other")); ok {
		t.Error("an unrelated error read as a refusal")
	}
	// A chain the profile admits beside one it refuses passes.
	cs := state(mlLeaf, mlCA)
	cs.VerifiedChains = append([][]*x509.Certificate{{mlLeaf.cert, p256CA.cert}}, cs.VerifiedChains...)
	if err := verify(cs); err != nil {
		t.Errorf("an admitted second chain: %v", err)
	}
	// An RSA certificate authority of 3072 bits is admitted at :cnsa1.
	rsaCA := issue(t, "rsa-ca", func() crypto.Signer { k, _ := rsa.GenerateKey(rand.Reader, 3072); return k }(), nil, true)
	if caKeyAdmitted(rsaCA.cert.PublicKey, false) || !caKeyAdmitted(rsaCA.cert.PublicKey, true) {
		t.Error("an RSA-3072 certificate authority")
	}
	for alg, want := range map[x509.SignatureAlgorithm][2]bool{
		x509.MLDSA87:         {true, true},
		x509.ECDSAWithSHA384: {false, true},
		x509.SHA512WithRSA:   {false, true},
		x509.ECDSAWithSHA256: {false, false},
		x509.SHA256WithRSA:   {false, false},
	} {
		if signatureAdmitted(alg, false) != want[0] || signatureAdmitted(alg, true) != want[1] {
			t.Errorf("signatureAdmitted(%s)", alg)
		}
	}
}

// Spec: §13.12 (TLS under default, TLS under cnsa2) — under default and
// with a bare entry the policy returns the clients of default; under cnsa2
// each surface has one transport of its own with the strict configuration.
func TestPolicy_ClientsAndTransports(t *testing.T) {
	def := New(settings(t, "", ""))
	if def.TLSConfig(cryptoprofile.Webhooks) != nil || def.Transport(cryptoprofile.Webhooks) != http.DefaultTransport || def.Client(cryptoprofile.Webhooks) != http.DefaultClient {
		t.Fatal("default does not return the default clients")
	}
	if c := def.Client(cryptoprofile.Webhooks, WithTimeout(time.Second)); c == http.DefaultClient || c.Timeout != time.Second || c.Transport != http.DefaultTransport {
		t.Fatalf("default with a timeout = %+v", c)
	}
	if cfg := def.ClientTLSConfig(cryptoprofile.SMTP, "smtp.acme.com"); cfg.ServerName != "smtp.acme.com" || cfg.MinVersion != 0 || cfg.VerifyConnection != nil {
		t.Fatalf("default ClientTLSConfig = %+v", cfg)
	}
	s := New(settings(t, "cnsa2", "tracing,vector:cnsa1"))
	if s.TLSConfig(cryptoprofile.Tracing) != nil || s.Transport(cryptoprofile.Tracing) != http.DefaultTransport {
		t.Fatal("a bare entry does not keep the default client")
	}
	cfg := s.TLSConfig(cryptoprofile.Webhooks)
	if cfg.MinVersion != tls.VersionTLS13 || cfg.MaxVersion != tls.VersionTLS13 || len(cfg.CurvePreferences) != 2 || cfg.CurvePreferences[0] != tls.SecP384r1MLKEM1024 || cfg.CurvePreferences[1] != tls.MLKEM1024 {
		t.Fatalf("strict config = %+v", cfg)
	}
	if g := s.TLSConfig(cryptoprofile.Vector).CurvePreferences; len(g) != 3 || g[2] != tls.CurveP384 {
		t.Fatalf(":cnsa1 groups = %v", g)
	}
	a, b := s.Transport(cryptoprofile.Webhooks), s.Transport(cryptoprofile.Webhooks)
	if a != b || a == s.Transport(cryptoprofile.Embedding) || a == http.DefaultTransport {
		t.Fatal("each surface does not have one transport of its own")
	}
	if s.Client(cryptoprofile.Webhooks).Transport != a {
		t.Fatal("the strict client does not use the surface's transport")
	}
	if cfg := s.ClientTLSConfig(cryptoprofile.SMTP, "smtp.acme.com"); cfg.ServerName != "smtp.acme.com" || cfg.VerifyConnection == nil {
		t.Fatal("strict ClientTLSConfig")
	}
	if s.Settings().Level(cryptoprofile.Vector) != cryptoprofile.CNSA1Entry {
		t.Fatal("Settings")
	}
	pool := x509.NewCertPool()
	tw := s.TransportWith(cryptoprofile.AuditExport, TLSMaterial{RootCAs: pool})
	if tw.TLSClientConfig.RootCAs != pool || tw.TLSClientConfig.VerifyConnection == nil {
		t.Fatal("TransportWith under cnsa2")
	}
	if tw := def.TransportWith(cryptoprofile.AuditExport, TLSMaterial{RootCAs: pool}); tw.TLSClientConfig.RootCAs != pool || tw.TLSClientConfig.VerifyConnection != nil || tw == http.DefaultTransport {
		t.Fatal("TransportWith under default")
	}
	if Default() == nil {
		t.Fatal("no default policy")
	}
}

// recorder is a transport that records which instance carried a request.
type recorder struct{ name string }

func (r *recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Header: http.Header{"X-Via": {r.name}}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
}

// Spec: §13.12 (TLS under cnsa2) — a consumer's request to the origin of
// its registry belongs to registry-client and any other to objectstore, or
// the surface WithOtherSurface names; the consumer wrap applies to the
// transport the policy builds and not to an injected one.
func TestConsumerClient_Routing(t *testing.T) {
	s := New(settings(t, "cnsa2", ""), WithConsumerWrap(func(rt http.RoundTripper) http.RoundTripper {
		return &wrapped{rt}
	}))
	c := s.ConsumerClient("https://registry.acme.com/podium")
	w, ok := c.Transport.(*wrapped)
	if !ok {
		t.Fatal("the consumer wrap does not apply")
	}
	r, ok := w.base.(*originRouter)
	if !ok || r.registry != s.Transport(cryptoprofile.RegistryClient) || r.other != s.Transport(cryptoprofile.ObjectStore) {
		t.Fatalf("router = %+v", w.base)
	}
	r.registry, r.other = &recorder{"registry"}, &recorder{"other"}
	for raw, want := range map[string]string{
		"https://registry.acme.com/v1/load":     "registry",
		"https://REGISTRY.acme.com:443/v1/load": "registry",
		"https://s3.acme.com/bucket/key":        "other",
		"http://registry.acme.com/v1/load":      "other",
	} {
		req, _ := http.NewRequest(http.MethodGet, raw, nil)
		resp, err := r.RoundTrip(req)
		if err != nil || resp.Header.Get("X-Via") != want {
			t.Errorf("%s went via %v, want %s", raw, resp.Header.Get("X-Via"), want)
		}
	}
	idc := s.ConsumerClient("https://registry.acme.com", WithOtherSurface(cryptoprofile.Identity))
	if idc.Transport.(*wrapped).base.(*originRouter).other != s.Transport(cryptoprofile.Identity) {
		t.Fatal("WithOtherSurface")
	}
	if s.ConsumerClient("").Transport.(*wrapped).base != s.Transport(cryptoprofile.RegistryClient) {
		t.Fatal("an empty registry does not send every request on registry-client")
	}
	inj := &recorder{"injected"}
	if s.ConsumerClient("https://registry.acme.com", WithTransport(inj)).Transport != inj {
		t.Fatal("an injected transport was wrapped")
	}
	def := New(settings(t, "", ""))
	if def.ConsumerClient("https://registry.acme.com").Transport != http.DefaultTransport {
		t.Fatal("default consumer client")
	}
	if originOf("::bad") != "" {
		t.Fatal("originOf of a bad URL")
	}
}

type wrapped struct{ base http.RoundTripper }

func (w *wrapped) RoundTrip(r *http.Request) (*http.Response, error) { return w.base.RoundTrip(r) }

// tlsServer starts a TLS server with cfg and returns it and a pool that
// trusts its certificate.
func tlsServer(t *testing.T, cfg *tls.Config) (*httptest.Server, *x509.CertPool) {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	srv.TLS = cfg
	srv.StartTLS()
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	return srv, pool
}

// get sends a GET through t and returns the response's TLS state.
func get(rt http.RoundTripper, u string) (*tls.ConnectionState, error) {
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	resp, err := rt.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.TLS, nil
}

// Spec: §13.12 (TLS under default) — a default client negotiates
// SecP384r1MLKEM1024 with a server that accepts only that group.
func TestDefaultClient_NegotiatesSecP384r1MLKEM1024(t *testing.T) {
	srv, pool := tlsServer(t, &tls.Config{CurvePreferences: []tls.CurveID{tls.SecP384r1MLKEM1024}})
	cs, err := get(New(settings(t, "", "")).TransportWith(cryptoprofile.RegistryClient, TLSMaterial{RootCAs: pool}), srv.URL)
	if err != nil || cs.CurveID != tls.SecP384r1MLKEM1024 {
		t.Fatalf("negotiated %v, %v; want SecP384r1MLKEM1024", cs, err)
	}
}

// Spec: §13.12 (TLS under cnsa2), §11 (Outbound policy tests) — a strict
// surface refuses a TLS 1.2-only server, an X25519-only server, and a Go
// server, which selects AES-128-GCM; a bare entry admits each; and with one
// surface excepted and another on the same host strict, the second is
// refused after the first has connected.
func TestStrictTransport_RefusesServers(t *testing.T) {
	s := New(settings(t, "cnsa2", "webhooks"))
	for name, cfg := range map[string]*tls.Config{
		"TLS 1.2 only": {MaxVersion: tls.VersionTLS12},
		"X25519 only":  {CurvePreferences: []tls.CurveID{tls.X25519}},
		"Go server":    {},
	} {
		srv, pool := tlsServer(t, cfg)
		if _, err := get(s.TransportWith(cryptoprofile.Embedding, TLSMaterial{RootCAs: pool}), srv.URL); err == nil {
			t.Errorf("%s: the strict surface connected", name)
		}
		if _, err := get(s.TransportWith(cryptoprofile.Webhooks, TLSMaterial{RootCAs: pool}), srv.URL); err != nil {
			t.Errorf("%s: the bare entry refused: %v", name, err)
		}
	}
	srv, pool := tlsServer(t, &tls.Config{})
	if _, err := get(s.TransportWith(cryptoprofile.Webhooks, TLSMaterial{RootCAs: pool}), srv.URL); err != nil {
		t.Fatalf("the excepted surface: %v", err)
	}
	_, err := get(s.TransportWith(cryptoprofile.Vector, TLSMaterial{RootCAs: pool}), srv.URL)
	r, ok := AsRefusal(err)
	if !ok || r.Surface != cryptoprofile.Vector || !strings.Contains(r.Check, "TLS_AES_128_GCM_SHA256") {
		t.Fatalf("the second surface on the same host: %v", err)
	}
}

// connectProxy is an HTTP proxy that tunnels CONNECT requests.
func connectProxy(t *testing.T) *url.URL {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}
		upstream, err := net.Dial("tcp", r.Host)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		hj, _ := w.(http.Hijacker)
		w.WriteHeader(http.StatusOK)
		conn, buf, err := hj.Hijack()
		if err != nil {
			_ = upstream.Close()
			return
		}
		go func() { _, _ = io.Copy(upstream, buf); _ = upstream.Close() }()
		_, _ = io.Copy(conn, upstream)
		_ = conn.Close()
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	return u
}

// Spec: §13.12 (TLS under cnsa2) — the checks apply to the session tunnelled
// through a proxy.
func TestStrictTransport_ThroughAProxy(t *testing.T) {
	proxy := connectProxy(t)
	srv, pool := tlsServer(t, &tls.Config{})
	s := New(settings(t, "cnsa2", ""), WithProxy(http.ProxyURL(proxy)))
	_, err := get(s.TransportWith(cryptoprofile.Embedding, TLSMaterial{RootCAs: pool}), srv.URL)
	if _, ok := AsRefusal(err); !ok {
		t.Fatalf("through a proxy: %v", err)
	}
	def := New(settings(t, "", ""), WithProxy(http.ProxyURL(proxy)))
	if _, err := get(def.TransportWith(cryptoprofile.Embedding, TLSMaterial{RootCAs: pool}), srv.URL); err != nil {
		t.Fatalf("default through a proxy: %v", err)
	}
	if def.Transport(cryptoprofile.Embedding) == http.DefaultTransport || def.Client(cryptoprofile.Embedding) == http.DefaultClient {
		t.Fatal("a proxy option kept the shared default transport")
	}
}

// wire reads one Postgres message: a type byte, unless startup is set, and
// a length-prefixed body.
func wire(t *testing.T, r *bufio.Reader, startup bool) (byte, []byte) {
	t.Helper()
	var typ byte
	if !startup {
		b, err := r.ReadByte()
		if err != nil {
			t.Errorf("read type: %v", err)
			return 0, nil
		}
		typ = b
	}
	var n [4]byte
	if _, err := io.ReadFull(r, n[:]); err != nil {
		t.Errorf("read length: %v", err)
		return 0, nil
	}
	body := make([]byte, int(n[0])<<24|int(n[1])<<16|int(n[2])<<8|int(n[3])-4)
	if _, err := io.ReadFull(r, body); err != nil {
		t.Errorf("read body: %v", err)
	}
	return typ, body
}

// Spec: §13.12 (Postgres under cnsa2) — under cnsa2 the connection is
// resolved as lib/pq resolves it, the service file included: a connection
// whose password comes from PGSERVICEFILE presents that password.
func TestPostgres_ServiceFileUnderCNSA2(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	got := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		r := bufio.NewReader(conn)
		wire(t, r, true)
		// AuthenticationCleartextPassword.
		_, _ = conn.Write([]byte{'R', 0, 0, 0, 8, 0, 0, 0, 3})
		typ, body := wire(t, r, false)
		if typ == 'p' {
			got <- strings.TrimRight(string(body), "\x00")
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	file := t.TempDir() + "/pg_service.conf"
	if err := writeFile(file, "[acme]\nhost=127.0.0.1\nport="+port+"\nuser=alice\ndbname=podium\npassword=from-service-file\nsslmode=disable\n"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PGSERVICEFILE", file)
	db, err := New(settings(t, "cnsa2", "")).OpenPostgres("service=acme connect_timeout=5")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = db.PingContext(ctx)
	select {
	case pw := <-got:
		if pw != "from-service-file" {
			t.Fatalf("password = %q", pw)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the connection presented no password")
	}
}
