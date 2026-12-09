package outbound

import (
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"

	"github.com/lennylabs/podium/pkg/cryptoprofile"
)

// RefusalError is a TLS session that the cnsa2 profile refused. It carries
// the materialize.crypto_profile_violation code in its message, so a
// consumer that reports the error reports the code, and errors.As finds it
// through the url.Error an HTTP client wraps it in.
//
// Spec: §6.10 (materialize.crypto_profile_violation), §13.12 (TLS under cnsa2)
type RefusalError struct {
	// Surface is the surface of the refused connection.
	Surface cryptoprofile.Surface
	// Host is the server name the session was for.
	Host string
	// Check names the check that failed.
	Check string
}

// Error names the code, the host, the surface, and the check.
func (e *RefusalError) Error() string {
	return fmt.Sprintf("%s: the cnsa2 profile refused the TLS session with %s on the %s surface: %s", cryptoprofile.CodeMaterializeViolation, e.Host, e.Surface, e.Check)
}

// ProfileSurface returns the surface of the refused connection.
func (e *RefusalError) ProfileSurface() cryptoprofile.Surface { return e.Surface }

// AsRefusal returns the RefusalError in err's chain.
func AsRefusal(err error) (*RefusalError, bool) {
	var r *RefusalError
	ok := errors.As(err, &r)
	return r, ok
}

// groups returns the key-exchange groups a strict surface offers: the CNSA
// 2.0 groups, and P-384 as well at :cnsa1.
//
// Spec: §13.12 (TLS under cnsa2)
func (p *Policy) groups(surface cryptoprofile.Surface) []tls.CurveID {
	g := []tls.CurveID{tls.SecP384r1MLKEM1024, tls.MLKEM1024}
	if p.s.Level(surface) == cryptoprofile.CNSA1Entry {
		g = append(g, tls.CurveP384)
	}
	return g
}

// TLSConfig returns the client TLS configuration of surface, or nil where
// the surface keeps the configuration it had under default: under default,
// and on a surface with a bare exception. A caller that needs a value under
// every profile uses ClientTLSConfig.
//
// Spec: §13.12 (TLS under default, TLS under cnsa2)
func (p *Policy) TLSConfig(surface cryptoprofile.Surface) *tls.Config {
	if !p.strict(surface) {
		return nil
	}
	return &tls.Config{
		MinVersion:       tls.VersionTLS13,
		MaxVersion:       tls.VersionTLS13,
		CurvePreferences: p.groups(surface),
		VerifyConnection: p.verifier(surface, nil),
	}
}

// ClientTLSConfig returns a client TLS configuration for serverName on
// surface under every profile: the strict configuration of TLSConfig, or a
// configuration with the Go defaults that verifies the server's
// certificate for serverName.
func (p *Policy) ClientTLSConfig(surface cryptoprofile.Surface, serverName string) *tls.Config {
	cfg := p.TLSConfig(surface)
	if cfg == nil {
		cfg = &tls.Config{}
	}
	cfg.ServerName = serverName
	return cfg
}

// verifier returns the VerifyConnection callback of a strict surface. extra,
// when set, runs after the profile's checks, for the verification that a
// library leaves to a registered configuration.
//
// The checks run in VerifyConnection, after the handshake and before the
// connection carries a request, a resumed session included, because a
// library that clones the configuration can overwrite MinVersion and
// MaxVersion, as lib/pq does.
//
// Spec: §13.12 (TLS under cnsa2)
func (p *Policy) verifier(surface cryptoprofile.Surface, extra func(tls.ConnectionState) error) func(tls.ConnectionState) error {
	cnsa1 := p.s.Level(surface) == cryptoprofile.CNSA1Entry
	groups := p.groups(surface)
	return func(cs tls.ConnectionState) error {
		if check := sessionCheck(cs, groups, cnsa1); check != "" {
			return p.logRefusal(&RefusalError{Surface: surface, Host: peerName(cs), Check: check})
		}
		if extra == nil {
			return nil
		}
		err := extra(cs)
		if r, ok := AsRefusal(err); ok {
			p.logRefusal(r)
		}
		return err
	}
}

// RefuseSSH reports whether the profile refuses a connection over SSH on
// surface, and when it does, logs the refusal of the connection to host
// with the surface and the check, as a refused TLS session is logged. No
// SSH implementation offers an ML-KEM-1024 key exchange, so under cnsa2 a
// connection over SSH needs a bare entry. The caller fails the connection
// before it dials, under its surface's own failure path.
//
// Spec: §13.12 (Git over SSH, Evaluation: at use)
func (p *Policy) RefuseSSH(surface cryptoprofile.Surface, host string) (string, bool) {
	if !p.strict(surface) {
		return "", false
	}
	check := "a connection over SSH needs a bare " + string(surface) + " entry, because no SSH implementation offers an ML-KEM-1024 key exchange"
	if p.refusalLog != nil {
		p.refusalLog("cnsa2: refused the SSH connection to %s on the %s surface: %s", host, surface, check)
	}
	return check, true
}

// logRefusal logs the surface, the peer's host, and the failed check of a
// refused session, and returns r.
//
// Spec: §13.12 (Evaluation: at use)
func (p *Policy) logRefusal(r *RefusalError) error {
	if p.refusalLog != nil {
		p.refusalLog("cnsa2: refused the TLS session with %s on the %s surface: %s", r.Host, r.Surface, r.Check)
	}
	return r
}

// sessionCheck returns the check a session fails, or "" when it meets every
// check of §13.12 TLS under cnsa2.
func sessionCheck(cs tls.ConnectionState, groups []tls.CurveID, cnsa1 bool) string {
	if cs.Version != tls.VersionTLS13 {
		return fmt.Sprintf("the negotiated version is %s, not TLS 1.3", tls.VersionName(cs.Version))
	}
	if !containsCurve(groups, cs.CurveID) {
		return fmt.Sprintf("the negotiated group is %s", cs.CurveID)
	}
	if cs.CipherSuite != tls.TLS_AES_256_GCM_SHA384 {
		return fmt.Sprintf("the negotiated cipher suite is %s", tls.CipherSuiteName(cs.CipherSuite))
	}
	if len(cs.PeerCertificates) > 0 {
		leaf := cs.PeerCertificates[0]
		if !leafKeyAdmitted(leaf.PublicKey, cnsa1) {
			return "the leaf certificate holds an " + cryptoprofile.DescribePublicKey(leaf.PublicKey) + " key"
		}
	}
	if len(cs.VerifiedChains) == 0 {
		return ""
	}
	var first string
	for _, chain := range cs.VerifiedChains {
		check := chainCheck(chain, cnsa1)
		if check == "" {
			return ""
		}
		if first == "" {
			first = check
		}
	}
	return first
}

// containsCurve reports whether id is one of groups.
func containsCurve(groups []tls.CurveID, id tls.CurveID) bool {
	for _, g := range groups {
		if g == id {
			return true
		}
	}
	return false
}

// leafKeyAdmitted reports whether a leaf key is ML-DSA-87, or ECDSA P-384
// at :cnsa1. An RSA leaf can sign the TLS 1.3 handshake with SHA-256, which
// VerifyConnection cannot see, so it needs a bare exception.
//
// Spec: §13.12 (TLS under cnsa2)
func leafKeyAdmitted(pub any, cnsa1 bool) bool {
	switch cryptoprofile.PublicKeyClass(pub) {
	case cryptoprofile.ClassCNSA2:
		return true
	case cryptoprofile.ClassCNSA1:
		return cnsa1
	}
	return false
}

// chainCheck returns the check one verified chain fails, or "": every
// certificate-authority certificate, the trust anchor included, holds an
// admitted key, and every certificate but the trust anchor carries an
// admitted signature algorithm.
//
// Spec: §13.12 (TLS under cnsa2)
func chainCheck(chain []*x509.Certificate, cnsa1 bool) string {
	for i, cert := range chain {
		if i > 0 && !caKeyAdmitted(cert.PublicKey, cnsa1) {
			return fmt.Sprintf("the certificate authority %q holds an %s key", cert.Subject.CommonName, cryptoprofile.DescribePublicKey(cert.PublicKey))
		}
		if i < len(chain)-1 && !signatureAdmitted(cert.SignatureAlgorithm, cnsa1) {
			return fmt.Sprintf("the certificate %q is signed with %s", cert.Subject.CommonName, cert.SignatureAlgorithm)
		}
	}
	return ""
}

// caKeyAdmitted reports whether a certificate-authority key is ML-DSA-87,
// or at :cnsa1 ECDSA P-384 or RSA of at least 3072 bits.
func caKeyAdmitted(pub any, cnsa1 bool) bool {
	switch cryptoprofile.PublicKeyClass(pub) {
	case cryptoprofile.ClassCNSA2:
		return true
	case cryptoprofile.ClassCNSA1:
		return cnsa1
	}
	k, ok := pub.(*rsa.PublicKey)
	return cnsa1 && ok && k.N.BitLen() >= 3072
}

// signatureAdmitted reports whether a certificate signature algorithm is
// ML-DSA-87, or at :cnsa1 ECDSA with SHA-384 or RSA with SHA-384 or
// SHA-512. The signer's key is checked by caKeyAdmitted.
func signatureAdmitted(alg x509.SignatureAlgorithm, cnsa1 bool) bool {
	if alg == x509.MLDSA87 {
		return true
	}
	if !cnsa1 {
		return false
	}
	switch alg {
	case x509.ECDSAWithSHA384, x509.SHA384WithRSA, x509.SHA512WithRSA, x509.SHA384WithRSAPSS, x509.SHA512WithRSAPSS:
		return true
	}
	return false
}

// peerName names the peer of a session: the server name the client sent,
// or, for an address that carries no server name, the leaf certificate's
// subject, or "the server".
func peerName(cs tls.ConnectionState) string {
	if cs.ServerName != "" {
		return cs.ServerName
	}
	if len(cs.PeerCertificates) > 0 && cs.PeerCertificates[0].Subject.CommonName != "" {
		return cs.PeerCertificates[0].Subject.CommonName
	}
	return "the server"
}
