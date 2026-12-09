package outbound

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/lib/pq"

	"github.com/lennylabs/podium/pkg/cryptoprofile"
)

// OpenPostgres opens the Postgres database at dsn. Under default, and with
// a bare postgres exception, it opens it as lib/pq does from the DSN. Under
// cnsa2 it opens it through PostgresConnector.
//
// Spec: §13.12 (Postgres under cnsa2)
func (p *Policy) OpenPostgres(dsn string) (*sql.DB, error) {
	if !p.strict(cryptoprofile.Postgres) {
		return sql.Open("postgres", dsn)
	}
	cfg, err := pq.NewConfig(dsn)
	if err != nil {
		return nil, err
	}
	c, err := p.PostgresConnector(cfg)
	if err != nil {
		return nil, err
	}
	return sql.OpenDB(c), nil
}

// PostgresConnector returns the connector of a Postgres connection that
// lib/pq resolved from the DSN, the PG* environment, and the service file.
//
// Under cnsa2 a connection that uses TLS takes a TLS configuration that the
// policy registers with lib/pq, with the CNSA checks in its
// VerifyConnection. lib/pq performs no verification of its own for a
// registered configuration, so the policy reproduces sslmode: require
// checks the session alone, or the chain as well when a root certificate is
// present, as lib/pq does; verify-ca also verifies the chain against the
// root certificate; and verify-full also checks the host name. prefer and
// allow can fall back to a connection without TLS, and a verifying mode with
// sslsni=0 carries no host name to check, so each is refused here, as the
// startup evaluation refuses it.
//
// Spec: §13.12 (Postgres under cnsa2)
func (p *Policy) PostgresConnector(cfg pq.Config) (driver.Connector, error) {
	if !p.strict(cryptoprofile.Postgres) {
		return pq.NewConnectorConfig(cfg)
	}
	mode := cfg.SSLMode
	switch mode {
	case pq.SSLModeDisable:
		return pq.NewConnectorConfig(cfg)
	case pq.SSLModePrefer, pq.SSLModeAllow:
		return nil, fmt.Errorf("%s: sslmode=%s can fall back to a connection without TLS, which needs a bare postgres entry", cryptoprofile.CodeConfigViolation, mode)
	case "", pq.SSLModeRequire, pq.SSLModeVerifyCA, pq.SSLModeVerifyFull:
	default:
		return nil, fmt.Errorf("%s: sslmode=%s is not one the cnsa2 profile can carry", cryptoprofile.CodeConfigViolation, mode)
	}
	verifying := mode == pq.SSLModeVerifyCA || mode == pq.SSLModeVerifyFull
	if verifying && !cfg.SSLSNI {
		return nil, fmt.Errorf("%s: sslmode=%s with sslsni=0 carries no host name to check", cryptoprofile.CodeConfigViolation, mode)
	}
	roots, err := postgresRoots(cfg, verifying)
	if err != nil {
		return nil, err
	}
	tlsCfg := p.TLSConfig(cryptoprofile.Postgres)
	// lib/pq verifies nothing for a registered configuration; the chain and
	// the host name are verified in VerifyConnection below.
	tlsCfg.InsecureSkipVerify = true
	tlsCfg.VerifyConnection = p.postgresVerifier(cfg, roots)
	name := postgresConfigName(cfg)
	if err := pq.RegisterTLSConfig(name, tlsCfg); err != nil {
		return nil, fmt.Errorf("register the postgres TLS configuration: %w", err)
	}
	cfg.SSLMode = pq.SSLMode("pqgo-" + name)
	// The roots were read above; lib/pq would otherwise read the file again
	// into a configuration that verifies nothing.
	cfg.SSLRootCert = ""
	return pq.NewConnectorConfig(cfg)
}

// postgresVerifier returns the VerifyConnection callback of the registered
// configuration of cfg. One configuration serves every host of a
// multi-host DSN, and lib/pq sets the server name of each connection to
// the host it dials, so verify-full checks the session's own server name.
// A host that is an IP address sends no server name (RFC 6066), so the
// session carries none: a single-host DSN then checks its one host, and a
// multi-host DSN, where the dialled host cannot be told, refuses the
// session rather than skip the check.
//
// Spec: §13.12 (Postgres under cnsa2)
func (p *Policy) postgresVerifier(cfg pq.Config, roots *x509.CertPool) func(tls.ConnectionState) error {
	cnsa1 := p.s.Level(cryptoprofile.Postgres) == cryptoprofile.CNSA1Entry
	var name func(tls.ConnectionState) (string, error)
	if cfg.SSLMode == pq.SSLModeVerifyFull {
		only := ""
		if len(cfg.Multi) == 0 {
			only = cfg.Host
		}
		name = func(cs tls.ConnectionState) (string, error) {
			switch {
			case cs.ServerName != "":
				return cs.ServerName, nil
			case only != "":
				return only, nil
			}
			return "", &RefusalError{Surface: cryptoprofile.Postgres, Host: peerName(cs),
				Check: "sslmode=verify-full on a multi-host DSN, and the session carries no server name to check"}
		}
	}
	return p.verifier(cryptoprofile.Postgres, postgresChainCheck(roots, name, cnsa1))
}

// postgresConfigName names the registered configuration of one connection,
// so two connections with different roots never share one.
func postgresConfigName(cfg pq.Config) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%d|%s|%s", cfg.Host, cfg.SSLMode, cfg.Port, cfg.SSLRootCert, cfg.Database)))
	return "podium-cnsa2-" + hex.EncodeToString(sum[:8])
}

// errNoRoot marks a verifying sslmode with no root certificate to verify
// against, which libpq refuses as well.
var errNoRoot = errors.New("no root certificate: set sslrootcert or provide ~/.postgresql/root.crt")

// postgresRoots returns the roots a connection verifies against: the
// sslrootcert file or inline value, the system roots for
// sslrootcert=system, or ~/.postgresql/root.crt when that file exists. nil
// means no chain verification, which require allows.
func postgresRoots(cfg pq.Config, verifying bool) (*x509.CertPool, error) {
	if cfg.SSLRootCert == "system" {
		return x509.SystemCertPool()
	}
	data, err := postgresRootPEM(cfg)
	if err != nil {
		return nil, err
	}
	if data == nil {
		if verifying {
			return nil, fmt.Errorf("postgres sslmode=%s: %w", cfg.SSLMode, errNoRoot)
		}
		return nil, nil
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		return nil, fmt.Errorf("postgres sslrootcert holds no certificate")
	}
	return pool, nil
}

// postgresRootPEM reads the root certificate data, or returns nil when no
// root is configured or present.
func postgresRootPEM(cfg pq.Config) ([]byte, error) {
	if cfg.SSLInline && cfg.SSLRootCert != "" {
		return []byte(cfg.SSLRootCert), nil
	}
	path := cfg.SSLRootCert
	if path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, nil
		}
		path = filepath.Join(home, ".postgresql", "root.crt")
		if _, err := os.Stat(path); err != nil {
			return nil, nil
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("postgres sslrootcert: %w", err)
	}
	return data, nil
}

// postgresChainCheck verifies the server's chain against roots, and its
// host name against the name hostName returns when hostName is set, and
// applies the profile's chain checks to the
// chains it verified. With no roots it verifies nothing.
func postgresChainCheck(roots *x509.CertPool, hostName func(tls.ConnectionState) (string, error), cnsa1 bool) func(tls.ConnectionState) error {
	return func(cs tls.ConnectionState) error {
		if roots == nil || len(cs.PeerCertificates) == 0 {
			return nil
		}
		host := ""
		if hostName != nil {
			var err error
			if host, err = hostName(cs); err != nil {
				return err
			}
		}
		opts := x509.VerifyOptions{Roots: roots, DNSName: host, Intermediates: x509.NewCertPool()}
		for _, c := range cs.PeerCertificates[1:] {
			opts.Intermediates.AddCert(c)
		}
		chains, err := cs.PeerCertificates[0].Verify(opts)
		if err != nil {
			return err
		}
		var first string
		for _, chain := range chains {
			check := chainCheck(chain, cnsa1)
			if check == "" {
				return nil
			}
			if first == "" {
				first = check
			}
		}
		return &RefusalError{Surface: cryptoprofile.Postgres, Host: peerName(cs), Check: first}
	}
}
