// Command minttoken generates a runtime signing key and mints RS256 or
// ML-DSA-87 injected-session-token JWTs for the manual validation scenarios in
// test/manual-validation.md. A standalone registry started with
// PODIUM_IDENTITY_PROVIDER=injected-session-token verifies these tokens once
// the public key is written into the registry's keys file with
// `podium admin runtime register --keys-file`.
//
// First run, which writes a keypair under --keys and names the register
// command to run before the registry starts:
//
//	go run ./tools/minttoken --keys "$WORK/keys" --register-cmd "$WORK/keys/runtimes.json"
//
// Mint a caller token (the signed JWT is the only thing printed to stdout, so
// it can be captured directly):
//
//	TOKEN=$(go run ./tools/minttoken --keys "$WORK/keys" --sub alice@acme.com --groups engineering)
//
// --alg ML-DSA-87 keeps a separate ML-DSA-87 keypair in the same directory
// and mints ML-DSA-87 tokens (§6.3.2 Runtime key algorithms); the register
// command it prints names --algorithm ML-DSA-87.
//
// The claims mirror the §6.3.2 set the server verifies: iss, aud, sub, act,
// exp, and the optional groups, email (with email_verified true unless
// --email-unverified is set), org_id, and scope claims. The issuer
// and audience defaults match the values the manual validation doc uses; pass
// --iss / --aud to change them, and keep --aud equal to the server's
// PODIUM_OAUTH_AUDIENCE.
package main

import (
	"crypto"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/lennylabs/podium/pkg/identity"
)

func main() {
	keys := flag.String("keys", "mint-keys", "directory holding the runtime keypair (created on first use)")
	sub := flag.String("sub", "", "token subject (OIDC sub); when set, a token is minted and printed to stdout")
	groups := flag.String("groups", "", "comma-separated groups claim")
	org := flag.String("org", "", "org_id claim")
	email := flag.String("email", "", "email claim, minted with email_verified true")
	emailUnverified := flag.Bool("email-unverified", false, "mint --email without email_verified, so the registry records no email")
	scope := flag.String("scope", "", "space-separated scope claim")
	iss := flag.String("iss", "manual-runtime", "issuer (must match the registered runtime)")
	aud := flag.String("aud", "https://podium.manual", "audience (must equal the server's PODIUM_OAUTH_AUDIENCE)")
	ttl := flag.Duration("ttl", 30*time.Minute, "token lifetime")
	registerFor := flag.String("register-cmd", "", "print the `podium admin runtime register` command for this keys-file path, then exit")
	alg := flag.String("alg", "RS256", "signing algorithm: RS256 or ML-DSA-87")
	flag.Parse()

	method, ok := signingMethods[*alg]
	if !ok {
		fmt.Fprintf(os.Stderr, "error: --alg %q: use RS256 or ML-DSA-87\n", *alg)
		os.Exit(2)
	}
	priv, pubPath, created, err := loadOrCreateKey(*keys, *alg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	if created {
		fmt.Fprintf(os.Stderr, "Generated a runtime keypair under %s\n", *keys)
	}

	registerCmd := fmt.Sprintf(
		"podium admin runtime register --keys-file %s --issuer %s --algorithm %s --public-key-file %s",
		"$PODIUM_RUNTIME_KEYS_PATH", *iss, *alg, pubPath)
	if *registerFor != "" {
		registerCmd = strings.Replace(registerCmd, "$PODIUM_RUNTIME_KEYS_PATH", *registerFor, 1)
		fmt.Println(registerCmd)
		return
	}
	if *sub == "" {
		fmt.Fprintf(os.Stderr, "Public key: %s\nRegister it before the registry starts, then re-run with --sub to mint a token:\n  %s\n", pubPath, registerCmd)
		return
	}

	claims := jwt.MapClaims{
		"iss": *iss,
		"aud": *aud,
		"sub": *sub,
		"act": *iss,
		"exp": time.Now().Add(*ttl).Unix(),
	}
	if *groups != "" {
		claims["groups"] = splitComma(*groups)
	}
	if *org != "" {
		claims["org_id"] = *org
	}
	if *email != "" {
		// §4.6: the registry records a token's email only when
		// email_verified is true, so a scenario that matches users: by
		// email needs the claim; --email-unverified leaves it out.
		claims["email"] = *email
		if !*emailUnverified {
			claims["email_verified"] = true
		}
	}
	if *scope != "" {
		claims["scope"] = *scope
	}

	tok := jwt.NewWithClaims(method, claims)
	signed, err := tok.SignedString(priv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error: sign:", err)
		os.Exit(1)
	}
	fmt.Println(signed)
}

func splitComma(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// signingMethods maps each --alg value to its JWS signing method.
var signingMethods = map[string]jwt.SigningMethod{
	"RS256":     jwt.SigningMethodRS256,
	"ML-DSA-87": identity.SigningMethodMLDSA87,
}

// keyFileNames returns the private and public key file names for alg. The
// RS256 names predate --alg and stay as they were, so existing scenario
// directories keep working.
func keyFileNames(alg string) (priv, pub string) {
	if alg == "ML-DSA-87" {
		return "runtime-mldsa87-priv.pem", "runtime-mldsa87-pub.pem"
	}
	return "runtime-priv.pem", "runtime-pub.pem"
}

// loadOrCreateKey returns the private key for alg under dir, generating and
// persisting a fresh keypair (PKCS#8 private, PKIX public) when none exists
// yet: RSA-2048 for RS256 and ML-DSA-87 for ML-DSA-87. The bool reports
// whether a new key was created.
func loadOrCreateKey(dir, alg string) (crypto.Signer, string, bool, error) {
	privName, pubName := keyFileNames(alg)
	privPath := filepath.Join(dir, privName)
	pubPath := filepath.Join(dir, pubName)

	if b, err := os.ReadFile(privPath); err == nil {
		block, _ := pem.Decode(b)
		if block == nil {
			return nil, "", false, fmt.Errorf("decode %s", privPath)
		}
		key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, "", false, err
		}
		switch k := key.(type) {
		case *rsa.PrivateKey:
			if alg == "RS256" {
				return k, pubPath, false, nil
			}
		case *mldsa.PrivateKey:
			if alg == "ML-DSA-87" {
				return k, pubPath, false, nil
			}
		}
		return nil, "", false, fmt.Errorf("%s does not hold a %s key", privPath, alg)
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, "", false, err
	}
	var priv crypto.Signer
	var err error
	if alg == "ML-DSA-87" {
		priv, err = mldsa.GenerateKey(mldsa.MLDSA87())
	} else {
		priv, err = rsa.GenerateKey(rand.Reader, 2048)
	}
	if err != nil {
		return nil, "", false, err
	}
	privDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, "", false, err
	}
	if err := os.WriteFile(privPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privDER}), 0o600); err != nil {
		return nil, "", false, err
	}
	pubDER, err := x509.MarshalPKIXPublicKey(priv.Public())
	if err != nil {
		return nil, "", false, err
	}
	if err := os.WriteFile(pubPath, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER}), 0o600); err != nil {
		return nil, "", false, err
	}
	return priv, pubPath, true, nil
}
