package main

import (
	"strings"
	"testing"
)

// Spec: §13.12 (Cryptography profile) — every command but version and help
// refuses an invalid profile, and version reports the profile, the entries,
// or the refusal.
func TestCheckCryptoProfileAndVersion(t *testing.T) {
	t.Setenv("PODIUM_CRYPTO_PROFILE", "")
	t.Setenv("PODIUM_CRYPTO_EXCEPTIONS", "")
	if err := checkCryptoProfile("sync"); err == nil || !strings.Contains(err.Error(), "config.invalid") {
		t.Fatalf("an empty profile: %v", err)
	}
	for _, cmd := range []string{"version", "--version", "-v", "help"} {
		if err := checkCryptoProfile(cmd); err != nil {
			t.Errorf("%s refused: %v", cmd, err)
		}
	}
	if got := versionLines(); len(got) != 2 || !strings.HasPrefix(got[1], "cryptography: invalid (config.invalid") {
		t.Fatalf("version lines = %q", got)
	}
	t.Setenv("PODIUM_CRYPTO_PROFILE", "cnsa2")
	t.Setenv("PODIUM_CRYPTO_EXCEPTIONS", "registry-client, content-pin")
	if err := checkCryptoProfile("verify"); err != nil {
		t.Fatalf("a valid profile was refused: %v", err)
	}
	if got := versionLines(); !strings.HasPrefix(got[0], "podium ") || got[1] != "cryptography: profile cnsa2, exceptions registry-client,content-pin" {
		t.Fatalf("version lines = %q", got)
	}
}

// Spec: §13.12 (Cryptography profile) — the CLI's policy takes the
// environment's settings, or the default profile's when they do not parse,
// which checkCryptoProfile refuses first.
func TestCLICryptoSettings(t *testing.T) {
	t.Setenv("PODIUM_CRYPTO_PROFILE", "cnsa2")
	t.Setenv("PODIUM_CRYPTO_EXCEPTIONS", "")
	if !cliCryptoSettings().CNSA2() {
		t.Fatal("cnsa2 was not read")
	}
	t.Setenv("PODIUM_CRYPTO_PROFILE", "")
	if cliCryptoSettings().CNSA2() {
		t.Fatal("an invalid profile did not fall back to default")
	}
}
