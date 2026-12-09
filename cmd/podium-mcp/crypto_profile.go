package main

import (
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/outbound"
	"github.com/lennylabs/podium/pkg/sign"
)

// mcpKeySet returns the verification key set of the resolved verifier, or
// nil when the policy is never and no verifier was resolved.
func mcpKeySet(c *config) []sign.PublicKey {
	key, ok := c.verifier.(sign.RegistryManagedKey)
	if !ok {
		return nil
	}
	return key.Trusted
}

// mcpCryptoViolations is the §13.12 startup evaluation of the MCP server
// under cnsa2: its verification key set while its policy is above never,
// the signers of its attestation policy files, and the client certificate
// of its local audit stream.
//
// Spec: §6.2, §4.7.9, §13.12 (Evaluation)
func mcpCryptoViolations(c *config) cryptoprofile.Violations {
	s := c.cryptoProfile
	var v cryptoprofile.Violations
	if !s.CNSA2() {
		return nil
	}
	for _, k := range mcpKeySet(c) {
		class := cryptoprofile.ClassOther
		if k.Algorithm() == sign.AlgorithmMLDSA87 {
			class = cryptoprofile.ClassCNSA2
		}
		v.Check(s, class, cryptoprofile.Violation{Surface: cryptoprofile.Signing, Setting: "the verification key set", Detail: fmt.Sprintf("holds the %s key %s", keyAlgorithmName(k.Algorithm()), k.KeyID())})
	}
	// Spec: §4.7.11 (Cryptography profile) — a signer the consumer's own
	// policy files name is a startup violation.
	if c.attestation != nil {
		v = append(v, c.attestation.policy.ProfileViolations(s)...)
	}
	if c.auditSinkSet {
		if path := os.Getenv("PODIUM_AUDIT_TLS_CERT_FILE"); path != "" {
			if data, err := os.ReadFile(path); err == nil {
				if pub, err := cryptoprofile.CertificatePublicKey(data); err == nil {
					v.Check(s, cryptoprofile.PublicKeyClass(pub), cryptoprofile.Violation{Surface: cryptoprofile.AuditExport, Setting: "PODIUM_AUDIT_TLS_CERT_FILE", Detail: "holds a client certificate with an " + cryptoprofile.DescribePublicKey(pub) + " key"})
				}
			}
		}
	}
	return v
}

// keyAlgorithmName names a registry-managed key algorithm in a message.
func keyAlgorithmName(alg sign.Algorithm) string {
	switch alg {
	case sign.AlgorithmMLDSA87:
		return "ML-DSA-87"
	case sign.AlgorithmEd25519:
		return "Ed25519"
	}
	return "unknown-algorithm"
}

// logMCPPosture logs the §13.12 posture table of the MCP server at start,
// under every profile, to standard error.
//
// Spec: §6.2 (Posture), §13.12 (Posture)
func logMCPPosture(c *config, stream *audit.Stream) {
	for _, line := range mcpPosture(c, stream).Lines() {
		log.Print(line)
	}
}

// mcpPosture builds the MCP server's posture table: its registry
// connection, presigned fetches, sign-in, verification key set, content
// pins, local audit destinations, and local audit chain.
func mcpPosture(c *config, stream *audit.Stream) cryptoprofile.Table {
	s := c.cryptoProfile
	var rows []cryptoprofile.Row
	conn := func(surface cryptoprofile.Surface, detail string, usesTLS bool) {
		rows = append(rows, connectionRow(s, surface, detail, usesTLS))
	}
	conn(cryptoprofile.RegistryClient, "registry "+originOf(c.registry), isHTTPS(c.registry))
	conn(cryptoprofile.ObjectStore, "presigned fetches of large resources", true)
	if c.identityProvider == "oauth-device-code" && c.oauthAuthEndpoint != "" {
		conn(cryptoprofile.Identity, "device flow at "+originOf(c.oauthAuthEndpoint), isHTTPS(c.oauthAuthEndpoint))
	}
	rows = append(rows, signingRow(s, c), contentPinRow(s))
	if c.attestation != nil {
		if row, ok := attestationRow(s, c.attestation.policy); ok {
			rows = append(rows, row)
		}
	}
	if c.auditSinkSet {
		var tls, plain int
		for _, dest := range strings.Split(c.auditSink, ",") {
			dest = strings.TrimSpace(dest)
			switch {
			case strings.HasPrefix(dest, "https://"), strings.HasPrefix(dest, "otlp+https://"):
				tls++
			case strings.HasPrefix(dest, "http://"), strings.HasPrefix(dest, "otlp+http://"):
				plain++
			}
		}
		if tls+plain > 0 {
			conn(cryptoprofile.AuditExport, fmt.Sprintf("%d TLS and %d plain HTTP or OTLP destinations", tls, plain), tls > 0)
		}
	}
	rows = append(rows, auditChainRow(s, stream))
	return cryptoprofile.Table{Settings: s, Rows: rows}
}

// connectionRow is the row of a TLS surface whose configuration uses TLS or
// not.
func connectionRow(s cryptoprofile.Settings, surface cryptoprofile.Surface, detail string, usesTLS bool) cryptoprofile.Row {
	row := cryptoprofile.Row{Name: string(surface), Setting: detail}
	switch {
	case s.CNSA2() && usesTLS:
		row.State = s.ConnectionState(surface)
	case s.CNSA2():
		row.State = cryptoprofile.StateNoCrypto
	case usesTLS:
		row.Setting += "; TLS with the Go defaults, SecP384r1MLKEM1024 offered"
	default:
		row.Setting += "; no TLS"
	}
	return row
}

// signingRow reports the verification key set and warns while it holds an
// Ed25519 key beside an ML-DSA-87 key, which accepts a version 3 record
// after the registry moved to version 4.
//
// Spec: §6.2 (Posture), §4.7.10
func signingRow(s cryptoprofile.Settings, c *config) cryptoprofile.Row {
	row := cryptoprofile.Row{Name: string(cryptoprofile.Signing)}
	if c.verifyPolicy == sign.PolicyNever {
		row.Setting = "verification policy never"
		if s.CNSA2() {
			row.State = cryptoprofile.StateNoCrypto
		}
		return row
	}
	keys := mcpKeySet(c)
	var parts []string
	var hasEd, hasML bool
	for _, k := range keys {
		parts = append(parts, keyAlgorithmName(k.Algorithm())+" "+k.KeyID())
		hasEd = hasEd || k.Algorithm() == sign.AlgorithmEd25519
		hasML = hasML || k.Algorithm() == sign.AlgorithmMLDSA87
	}
	row.Setting = "verification key set " + strings.Join(parts, ", ")
	class := cryptoprofile.ClassCNSA2
	if hasEd {
		class = cryptoprofile.ClassOther
	}
	row.State = s.KeyState(cryptoprofile.Signing, class)
	if hasEd && hasML {
		row.Warnings = append(row.Warnings, "the verification key set holds an Ed25519 key beside an ML-DSA-87 key; remove the Ed25519 key once the registry serves delivery record version 4, because the set accepts a version 3 record signed under it")
	}
	if s.CNSA2() && s.Level(cryptoprofile.Signing) != cryptoprofile.NoEntry && !hasEd {
		row.NoStartupViolation = true
	}
	return row
}

// attestationRow reports the signers the consumer's policy files name, at
// the state of the weakest, with a warning for each P-256 key-based signer.
// A policy that names no signer has no row.
//
// Spec: §6.2 (Posture), §4.7.11 (Cryptography profile), §13.12 (Posture)
func attestationRow(s cryptoprofile.Settings, policy *attest.Policy) (cryptoprofile.Row, bool) {
	signers := policy.Signers()
	if len(signers) == 0 {
		return cryptoprofile.Row{}, false
	}
	class := cryptoprofile.ClassCNSA2
	seen := map[string]bool{}
	var warnings []string
	for _, n := range signers {
		class = min(class, n.Signer.ProfileClass())
		k, err := sign.ParseAttestationPublicKey(n.Signer.PublicKey)
		if n.Signer.PublicKey == "" || err != nil || k.Algorithm() != sign.AttestationKeyP256 || seen[k.ID()] {
			continue
		}
		seen[k.ID()] = true
		warnings = append(warnings, n.Signer.ProfileName()+" holds an ECDSA P-256 key, a 256-bit elliptic curve; trust a P-384 or ML-DSA-87 key instead")
	}
	row := cryptoprofile.Row{Name: string(cryptoprofile.Attestation), State: s.KeyState(cryptoprofile.Attestation, class), Setting: fmt.Sprintf("%d policy signers", len(signers)), Warnings: warnings}
	if s.CNSA2() && s.Level(cryptoprofile.Attestation) != cryptoprofile.NoEntry && s.WithoutExceptions().Admits(cryptoprofile.Attestation, class) {
		row.NoStartupViolation = true
	}
	return row, true
}

// contentPinRow reports which content pins the MCP server sends.
func contentPinRow(s cryptoprofile.Settings) cryptoprofile.Row {
	if s.CNSA2() && s.Level(cryptoprofile.ContentPin) == cryptoprofile.NoEntry {
		return cryptoprofile.Row{Name: string(cryptoprofile.ContentPin), State: cryptoprofile.StateCNSA2, Setting: "sha384: content pins; sha256: content pins refused"}
	}
	return cryptoprofile.Row{Name: string(cryptoprofile.ContentPin), State: s.ConnectionState(cryptoprofile.ContentPin), Setting: "sha256: and sha384: content pins"}
}

// auditChainRow reports the local audit chain. The MCP server reports its
// v1 chain without a warning, because it has no store to record the audit
// marker in and its streams keep v1 at an upgrade (§8.6).
func auditChainRow(s cryptoprofile.Settings, stream *audit.Stream) cryptoprofile.Row {
	row := cryptoprofile.Row{Name: "audit chain"}
	if stream == nil {
		row.Setting = "no local audit stream (PODIUM_AUDIT_SINK unset)"
		return row
	}
	row.Setting = "audit-event.v1, SHA-256 links; no anchor signer"
	if stream.Version() >= audit.SchemaVersion2 {
		row.Setting = "audit-event.v2, SHA-384 links; no anchor signer"
	}
	if s.CNSA2() {
		row.State = cryptoprofile.StateUnanchored
	}
	return row
}

// isHTTPS reports whether a URL uses the https scheme.
func isHTTPS(raw string) bool { return strings.HasPrefix(strings.ToLower(raw), "https://") }

// originOf names the scheme and host of a URL, dropping userinfo and path.
func originOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	return u.Scheme + "://" + u.Host
}

// httpClient returns the bridge's registry client, or a consumer client of
// the process's policy for a server built without one, as some tests build
// it.
func (s *mcpServer) httpClient() *http.Client {
	if s.http != nil {
		return s.http
	}
	registry := ""
	if s.cfg != nil {
		registry = s.cfg.registry
	}
	return outbound.Default().ConsumerClient(registry)
}

// cryptoRefusalResult is the §6.10 result of a connection the cnsa2 profile
// refused, or nil when err is no such refusal.
//
// Spec: §6.10 (materialize.crypto_profile_violation), §13.12 (Evaluation)
func cryptoRefusalResult(err error) map[string]any {
	surface, ok := cryptoprofile.UseSurface(err)
	if !ok {
		return nil
	}
	msg := err.Error()
	if i := strings.Index(msg, cryptoprofile.CodeMaterializeViolation+": "); i >= 0 {
		msg = msg[i+len(cryptoprofile.CodeMaterializeViolation)+2:]
	}
	return errorEnvelope(cryptoprofile.CodeMaterializeViolation, msg, map[string]any{"surface": string(surface)}, false,
		"Bring the peer, the record, or the reference to CNSA 2.0, or add the surface to PODIUM_CRYPTO_EXCEPTIONS.")
}
