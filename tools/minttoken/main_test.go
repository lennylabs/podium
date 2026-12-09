package main

import (
	"crypto"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"

	"github.com/lennylabs/podium/pkg/identity"
)

// mint runs the command with args against a fresh flag set and returns the
// claims of the token it prints. The tests share os.Args, os.Stdout, and the
// flag set, so they do not run in parallel.
func mint(t *testing.T, args ...string) jwt.MapClaims {
	t.Helper()
	oldArgs, oldStdout, oldFlags := os.Args, os.Stdout, flag.CommandLine
	t.Cleanup(func() { os.Args, os.Stdout, flag.CommandLine = oldArgs, oldStdout, oldFlags })

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	flag.CommandLine = flag.NewFlagSet("minttoken", flag.ContinueOnError)
	os.Args = append([]string{"minttoken", "--keys", t.TempDir()}, args...)
	main()
	_ = w.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	parsed, _, err := jwt.NewParser().ParseUnverified(strings.TrimSpace(string(out)), jwt.MapClaims{})
	if err != nil {
		t.Fatalf("parse minted token %q: %v", out, err)
	}
	return parsed.Claims.(jwt.MapClaims)
}

// Spec: §4.6 — a token minted with --email carries email_verified true, so the
// registry records the email for users: and SCIM matching. --email-unverified
// mints the email without it, as an identity provider that did not verify the
// address would.
func TestMint_EmailVerified(t *testing.T) {
	claims := mint(t, "--sub", "auth0|alice", "--email", "alice@acme.com")
	if claims["email"] != "alice@acme.com" || claims["email_verified"] != true {
		t.Errorf("--email: email = %v, email_verified = %v; want alice@acme.com, true", claims["email"], claims["email_verified"])
	}
	claims = mint(t, "--sub", "auth0|alice", "--email", "alice@acme.com", "--email-unverified")
	if _, ok := claims["email_verified"]; ok || claims["email"] != "alice@acme.com" {
		t.Errorf("--email-unverified: claims = %v, want the email and no email_verified", claims)
	}
}

// Spec: §6.3.2 (Runtime key algorithms) — --alg ML-DSA-87 writes an
// ML-DSA-87 keypair whose public key the runtime keys file accepts under
// ML-DSA-87, and mints a token that verifies under it.
func TestMint_MLDSA87(t *testing.T) {
	oldArgs, oldStdout, oldFlags := os.Args, os.Stdout, flag.CommandLine
	t.Cleanup(func() { os.Args, os.Stdout, flag.CommandLine = oldArgs, oldStdout, oldFlags })
	dir := t.TempDir()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	flag.CommandLine = flag.NewFlagSet("minttoken", flag.ContinueOnError)
	os.Args = []string{"minttoken", "--keys", dir, "--alg", "ML-DSA-87", "--sub", "alice"}
	main()
	_ = w.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	pubPEM, err := os.ReadFile(filepath.Join(dir, "runtime-mldsa87-pub.pem"))
	if err != nil {
		t.Fatal(err)
	}
	pub, err := identity.ParsePublicKeyPEM(string(pubPEM), "ML-DSA-87")
	if err != nil {
		t.Fatalf("public key: %v", err)
	}
	tok, err := jwt.NewParser(jwt.WithValidMethods([]string{"ML-DSA-87"})).Parse(strings.TrimSpace(string(out)), func(*jwt.Token) (any, error) { return pub, nil })
	if err != nil || tok.Claims.(jwt.MapClaims)["sub"] != "alice" {
		t.Fatalf("minted token: %v", err)
	}
	if _, _, _, err := loadOrCreateKey(dir, "RS256"); err != nil {
		t.Fatalf("an RS256 key beside the ML-DSA-87 key: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "runtime-priv.pem"), pubPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := loadOrCreateKey(dir, "RS256"); err == nil {
		t.Error("a non-PKCS#8 private key file loaded")
	}
}

// TestLoadOrCreateKey_Reload covers the reload of an existing keypair for each
// algorithm and the refusal of a key file that holds the other algorithm's key.
func TestLoadOrCreateKey_Reload(t *testing.T) {
	dir := t.TempDir()
	for _, alg := range []string{"RS256", "ML-DSA-87"} {
		first, _, created, err := loadOrCreateKey(dir, alg)
		if err != nil || !created {
			t.Fatalf("%s create: created=%v err=%v", alg, created, err)
		}
		again, _, created, err := loadOrCreateKey(dir, alg)
		if err != nil || created {
			t.Fatalf("%s reload: created=%v err=%v", alg, created, err)
		}
		if !again.Public().(interface{ Equal(crypto.PublicKey) bool }).Equal(first.Public()) {
			t.Errorf("%s reload returned another key", alg)
		}
	}
	rsaPriv, _ := keyFileNames("RS256")
	pqPriv, _ := keyFileNames("ML-DSA-87")
	pq, err := os.ReadFile(filepath.Join(dir, pqPriv))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, rsaPriv), pq, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := loadOrCreateKey(dir, "RS256"); err == nil || !strings.Contains(err.Error(), "does not hold a RS256 key") {
		t.Errorf("RS256 load of an ML-DSA-87 file = %v, want a refusal", err)
	}
	if err := os.WriteFile(filepath.Join(dir, rsaPriv), []byte("not pem"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := loadOrCreateKey(dir, "RS256"); err == nil {
		t.Error("a file without a PEM block loaded")
	}
}
