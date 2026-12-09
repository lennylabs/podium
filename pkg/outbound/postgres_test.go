package outbound

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net"
	"net/smtp"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"

	"github.com/lennylabs/podium/pkg/cryptoprofile"
)

// writeFile writes text to path.
func writeFile(path, text string) error { return os.WriteFile(path, []byte(text), 0o600) }

// pqConfig resolves a DSN or fails the test.
func pqConfig(t *testing.T, dsn string) pq.Config {
	t.Helper()
	t.Setenv("PGSERVICEFILE", filepath.Join(t.TempDir(), "absent"))
	cfg, err := pq.NewConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// Spec: §13.12 (Postgres under cnsa2) — prefer and allow, a verifying mode
// without SNI, and a verifying mode with no root are refused; require,
// disable, and a verifying mode with a root are admitted; default and a
// bare entry open as lib/pq does.
func TestPostgresConnector_Modes(t *testing.T) {
	ca := issue(t, "pg-ca", newKey(t, "mldsa"), nil, true)
	root := filepath.Join(t.TempDir(), "root.crt")
	if err := writeFile(root, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.cert.Raw}))); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	s := New(settings(t, "cnsa2", ""))
	for dsn, refused := range map[string]bool{
		"postgres://alice@db.acme.com/p?sslmode=prefer":                          true,
		"postgres://alice@db.acme.com/p?sslmode=allow":                           true,
		"postgres://alice@db.acme.com/p?sslmode=verify-full&sslsni=0":            true,
		"postgres://alice@db.acme.com/p?sslmode=verify-ca":                       true,
		"postgres://alice@db.acme.com/p?sslmode=disable":                         false,
		"postgres://alice@db.acme.com/p?sslmode=require":                         false,
		"postgres://alice@db.acme.com/p?sslmode=verify-full&sslrootcert=" + root: false,
	} {
		_, err := s.PostgresConnector(pqConfig(t, dsn))
		if (err != nil) != refused {
			t.Errorf("%s: err = %v, want refused=%v", dsn, err, refused)
		}
	}
	for _, p := range []*Policy{New(settings(t, "", "")), New(settings(t, "cnsa2", "postgres"))} {
		if _, err := p.PostgresConnector(pqConfig(t, "postgres://alice@db.acme.com/p?sslmode=prefer")); err != nil {
			t.Errorf("default or bare: %v", err)
		}
		db, err := p.OpenPostgres("postgres://alice@db.acme.com/p?sslmode=prefer")
		if err != nil {
			t.Errorf("OpenPostgres: %v", err)
		} else {
			_ = db.Close()
		}
	}
	if _, err := s.OpenPostgres("postgres://alice@db.acme.com/p?sslmode=prefer"); err == nil {
		t.Error("OpenPostgres admitted prefer under cnsa2")
	}
	if _, err := s.OpenPostgres("::bad"); err == nil {
		t.Error("OpenPostgres admitted a DSN that does not parse")
	}
	if _, err := postgresRoots(pq.Config{SSLRootCert: "system"}, true); err != nil {
		t.Errorf("system roots: %v", err)
	}
	bad := filepath.Join(t.TempDir(), "bad.crt")
	_ = writeFile(bad, "no certificate")
	if _, err := postgresRoots(pq.Config{SSLRootCert: bad}, true); err == nil {
		t.Error("a root file with no certificate was admitted")
	}
	if _, err := postgresRoots(pq.Config{SSLRootCert: filepath.Join(t.TempDir(), "absent")}, true); err == nil {
		t.Error("a missing root file was admitted")
	}
	if pool, err := postgresRoots(pq.Config{SSLInline: true, SSLRootCert: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.cert.Raw}))}, true); err != nil || pool == nil {
		t.Errorf("an inline root: %v", err)
	}
}

// Spec: §13.12 (Postgres under cnsa2) — the registered configuration
// verifies the chain against the root and the host name for verify-full,
// and applies the chain checks.
func TestPostgresChainCheck(t *testing.T) {
	mlCA := issue(t, "ml-ca", newKey(t, "mldsa"), nil, true)
	mlLeaf := issue(t, "ml-leaf", newKey(t, "mldsa"), mlCA, false)
	p384CA := issue(t, "p384-ca", newKey(t, "p384"), nil, true)
	p384Leaf := issue(t, "p384-leaf", newKey(t, "p384"), p384CA, false)
	pool := func(c *testCert) *x509.CertPool { p := x509.NewCertPool(); p.AddCert(c.cert); return p }
	cs := func(leaf *testCert) tls.ConnectionState {
		return tls.ConnectionState{ServerName: "127.0.0.1", PeerCertificates: []*x509.Certificate{leaf.cert}}
	}
	if err := postgresChainCheck(pool(mlCA), fixedHost("127.0.0.1"), false)(cs(mlLeaf)); err != nil {
		t.Fatalf("an ML-DSA-87 chain: %v", err)
	}
	if err := postgresChainCheck(pool(mlCA), fixedHost("db.other.com"), false)(cs(mlLeaf)); err == nil {
		t.Fatal("a host name mismatch was admitted")
	}
	if err := postgresChainCheck(pool(p384CA), nil, false)(cs(mlLeaf)); err == nil {
		t.Fatal("a chain to another root was admitted")
	}
	err := postgresChainCheck(pool(p384CA), nil, false)(cs(p384Leaf))
	if r, ok := AsRefusal(err); !ok || r.Surface != cryptoprofile.Postgres {
		t.Fatalf("a P-384 chain at no entry: %v", err)
	}
	if err := postgresChainCheck(pool(p384CA), nil, true)(cs(p384Leaf)); err != nil {
		t.Fatalf("a P-384 chain at :cnsa1: %v", err)
	}
	if err := postgresChainCheck(nil, nil, false)(cs(mlLeaf)); err != nil {
		t.Fatalf("no roots verifies nothing: %v", err)
	}
}

// Spec: §13.12 (Notification email) — the dialer and the SMTP client of
// notification email.
func TestSMTPClient(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		c, err := ln.Accept()
		if err == nil {
			_, _ = c.Write([]byte("220 relay.acme.com ESMTP\r\n"))
			time.Sleep(100 * time.Millisecond)
			_ = c.Close()
		}
	}()
	p := Default()
	conn, err := p.Dialer().DialContext(context.Background(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	var c *smtp.Client
	if c, err = p.NewSMTPClient(conn, "relay.acme.com"); err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
}

// opensslVersion returns the major and minor version of the openssl on
// PATH, or false when there is none.
func opensslVersion() (int, int, bool) {
	out, err := exec.Command("openssl", "version").Output()
	if err != nil {
		return 0, 0, false
	}
	m := regexp.MustCompile(`OpenSSL (\d+)\.(\d+)`).FindStringSubmatch(string(out))
	if m == nil {
		return 0, 0, false
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	return major, minor, true
}

// Spec: §13.12 (TLS under cnsa2, Exception levels), §11 (Outbound policy
// tests) — a surface at :cnsa1 connects to a server that meets its checks:
// TLS 1.3, SecP384r1MLKEM1024, TLS_AES_256_GCM_SHA384, an ML-DSA-87 leaf, and
// a P-384 certificate authority that signs with SHA-384, and a surface with
// no entry refuses the same server for its P-384 certificate authority. A Go
// server cannot select AES-256-GCM, so the server is OpenSSL 3.5 or later,
// and the test skips without one.
//
// The chain is not ML-DSA-87 throughout, because the Go 1.27 TLS client
// lists no ML-DSA scheme in signature_algorithms_cert, and OpenSSL then
// refuses to serve a certificate that an ML-DSA-87 key signed.
func TestStrictTransport_ConnectsToACompliantServer(t *testing.T) {
	major, minor, ok := opensslVersion()
	if !ok || major < 3 || (major == 3 && minor < 5) {
		t.Skip("needs OpenSSL 3.5 or later on PATH")
	}
	ca := issue(t, "p384-ca", newKey(t, "p384"), nil, true)
	leaf := issue(t, "127.0.0.1", newKey(t, "mldsa"), ca, false)
	dir := t.TempDir()
	keyDER, err := x509.MarshalPKCS8PrivateKey(leaf.key)
	if err != nil {
		t.Fatal(err)
	}
	_ = writeFile(filepath.Join(dir, "leaf.pem"), string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leaf.cert.Raw})))
	_ = writeFile(filepath.Join(dir, "leaf.key"), string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	cmd := exec.Command("openssl", "s_server", "-accept", addr, "-cert", filepath.Join(dir, "leaf.pem"), "-key", filepath.Join(dir, "leaf.key"),
		"-tls1_3", "-ciphersuites", "TLS_AES_256_GCM_SHA384", "-groups", "SecP384r1MLKEM1024", "-www", "-quiet")
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	deadline := time.Now().Add(10 * time.Second)
	for {
		c, err := net.Dial("tcp", addr)
		if err == nil {
			_ = c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("openssl s_server did not listen:\n%s", out.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca.cert)
	s := New(settings(t, "cnsa2", "embedding:cnsa1"))
	state, err := get(s.TransportWith(cryptoprofile.Embedding, TLSMaterial{RootCAs: roots}), "https://"+addr+"/")
	if err != nil {
		t.Fatalf("the compliant server was refused: %v\n%s", err, out.String())
	}
	_, err = get(s.TransportWith(cryptoprofile.Vector, TLSMaterial{RootCAs: roots}), "https://"+addr+"/")
	if r, ok := AsRefusal(err); !ok || !strings.Contains(r.Check, "signed with ECDSA-SHA384") || r.Host != "127.0.0.1" {
		t.Fatalf("no entry: %v", err)
	}
	if state.CurveID != tls.SecP384r1MLKEM1024 || state.CipherSuite != tls.TLS_AES_256_GCM_SHA384 {
		t.Fatalf("negotiated %s and %s", state.CurveID, tls.CipherSuiteName(state.CipherSuite))
	}
}

// fixedHost returns a host-name source that always names host.
func fixedHost(host string) func(tls.ConnectionState) (string, error) {
	return func(tls.ConnectionState) (string, error) { return host, nil }
}

// hostCert issues an ML-DSA-87 leaf for dnsName alone under parent.
func hostCert(t *testing.T, dnsName string, parent *testCert) *testCert {
	t.Helper()
	leaf := issue(t, dnsName, newKey(t, "mldsa"), parent, false)
	tmpl := *leaf.cert
	tmpl.DNSNames, tmpl.IPAddresses = []string{dnsName}, nil
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, parent.cert, leaf.key.Public(), parent.key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &testCert{cert: cert, key: leaf.key}
}

// Spec: §13.12 (Postgres under cnsa2) — verify-full checks the name of the
// host each connection dials. One registered configuration serves every
// host of a multi-host DSN, so the check reads the session's server name:
// the second host's own certificate is admitted, the first host's
// certificate presented by the second host is refused, and a multi-host
// session without a server name is refused rather than left unchecked.
func TestPostgresVerifier_MultiHostVerifyFull(t *testing.T) {
	ca := issue(t, "ml-ca", newKey(t, "mldsa"), nil, true)
	rootFile := filepath.Join(t.TempDir(), "root.crt")
	if err := writeFile(rootFile, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.cert.Raw}))); err != nil {
		t.Fatal(err)
	}
	db1, db2 := hostCert(t, "db1.acme.com", ca), hostCert(t, "db2.acme.com", ca)
	p := New(settings(t, "cnsa2", ""))
	multi := pqConfig(t, "host=db1.acme.com,db2.acme.com sslmode=verify-full sslrootcert="+rootFile)
	if _, err := p.PostgresConnector(multi); err != nil {
		t.Fatal(err)
	}
	roots, err := postgresRoots(multi, true)
	if err != nil {
		t.Fatal(err)
	}
	verify := p.postgresVerifier(multi, roots)
	at := func(leaf *testCert, serverName string) tls.ConnectionState {
		cs := state(leaf)
		cs.ServerName = serverName
		return cs
	}
	if err := verify(at(db2, "db2.acme.com")); err != nil {
		t.Fatalf("the second host's own certificate: %v", err)
	}
	if err := verify(at(db1, "db1.acme.com")); err != nil {
		t.Fatalf("the first host's own certificate: %v", err)
	}
	if err := verify(at(db1, "db2.acme.com")); err == nil {
		t.Fatal("the second host presented the first host's certificate and was admitted")
	}
	if _, ok := AsRefusal(verify(at(db1, ""))); !ok {
		t.Fatal("a multi-host session without a server name was not refused")
	}
	// A single host that is an IP address sends no server name, and the
	// check falls back to that one host.
	single := pqConfig(t, "host=127.0.0.1 sslmode=verify-full sslrootcert="+rootFile)
	ipLeaf := issue(t, "ip", newKey(t, "mldsa"), ca, false)
	if err := p.postgresVerifier(single, roots)(at(ipLeaf, "")); err != nil {
		t.Fatalf("a single IP host: %v", err)
	}
	if err := p.postgresVerifier(single, roots)(at(db1, "")); err == nil {
		t.Fatal("a single IP host admitted a certificate for another name")
	}
	// verify-ca checks no host name.
	ca2 := pqConfig(t, "host=db1.acme.com,db2.acme.com sslmode=verify-ca sslrootcert="+rootFile)
	if err := p.postgresVerifier(ca2, roots)(at(db1, "db2.acme.com")); err != nil {
		t.Fatalf("verify-ca: %v", err)
	}
}

// Spec: §13.12 (Evaluation: at use) — a Postgres session that the chain
// check refuses is logged with the surface, the host, and the check, as a
// session that the session checks refuse is.
func TestPostgresVerifier_LogsChainRefusal(t *testing.T) {
	rsaRoot := issue(t, "rsa-root", newKey(t, "rsa"), nil, true)
	leaf := issue(t, "db.acme.com", newKey(t, "mldsa"), rsaRoot, false)
	pool := x509.NewCertPool()
	pool.AddCert(rsaRoot.cert)
	var logged []string
	p := New(settings(t, "cnsa2", ""), WithRefusalLog(func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }))
	err := p.verifier(cryptoprofile.Postgres, postgresChainCheck(pool, nil, false))(state(leaf))
	if _, ok := AsRefusal(err); !ok {
		t.Fatalf("an RSA chain was not refused: %v", err)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "db.acme.com") || !strings.Contains(logged[0], "postgres") || !strings.Contains(logged[0], "RSA") {
		t.Fatalf("logged %q, want one line naming the host, the surface, and the check", logged)
	}
	// A chain that does not verify fails without a refusal log line, as a
	// connection to an unreachable peer fails.
	logged = nil
	other := issue(t, "other", newKey(t, "mldsa"), nil, true)
	otherPool := x509.NewCertPool()
	otherPool.AddCert(other.cert)
	if err := p.verifier(cryptoprofile.Postgres, postgresChainCheck(otherPool, nil, false))(state(leaf)); err == nil || len(logged) != 0 {
		t.Fatalf("a chain to another root: err %v, logged %q", err, logged)
	}
}
