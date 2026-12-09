package chart

import (
	"slices"
	"testing"
)

// The chart renders the cryptography profile on the registry pods and the
// migrate Job only when a value is set, because the registry refuses an
// empty PODIUM_CRYPTO_PROFILE rather than read it as unset.
//
// Spec: §13.1.2 (Cryptography profile), §13.12 (Cryptography profile)
func TestChart_CryptoProfileValues(t *testing.T) {
	t.Parallel()
	c := deploymentContainer(t, render(t, withSigningKey))
	for _, name := range []string{"PODIUM_CRYPTO_PROFILE", "PODIUM_CRYPTO_EXCEPTIONS"} {
		if slices.Contains(envNames(c), name) {
			t.Errorf("the default render carries %s", name)
		}
	}
	sets := []string{withSigningKey, "crypto.profile=cnsa2", `crypto.exceptions=identity\,objectstore:cnsa1`}
	c = deploymentContainer(t, render(t, sets...))
	if got := envValue(c, "PODIUM_CRYPTO_PROFILE"); got != "cnsa2" {
		t.Errorf("PODIUM_CRYPTO_PROFILE = %q, want cnsa2", got)
	}
	if got := envValue(c, "PODIUM_CRYPTO_EXCEPTIONS"); got != "identity,objectstore:cnsa1" {
		t.Errorf("PODIUM_CRYPTO_EXCEPTIONS = %q", got)
	}
	job := oneWorkload(t, renderMigration(t, "dry-run", "crypto.profile=cnsa2"), "Job")
	if got := envValue(containerOf(t, job, migrateContainer), "PODIUM_CRYPTO_PROFILE"); got != "cnsa2" {
		t.Errorf("the migrate Job's PODIUM_CRYPTO_PROFILE = %q, want cnsa2", got)
	}
	if slices.Contains(envNames(deploymentContainer(t, render(t, withSigningKey, "crypto.profile=cnsa2"))), "PODIUM_CRYPTO_EXCEPTIONS") {
		t.Error("an empty crypto.exceptions rendered PODIUM_CRYPTO_EXCEPTIONS")
	}
}
