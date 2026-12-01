package main

import (
	"flag"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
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
