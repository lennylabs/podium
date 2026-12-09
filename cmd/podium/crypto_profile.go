package main

import (
	"os"

	"github.com/lennylabs/podium/internal/buildinfo"
	"github.com/lennylabs/podium/pkg/cryptoprofile"
)

// profileExemptCommands are the commands that run without reading the
// §13.12 cryptography profile: help, and version, which reports the
// profile instead of refusing an invalid one.
var profileExemptCommands = map[string]bool{
	"version": true, "-v": true, "--version": true,
	"help": true, "-h": true, "--help": true,
}

// checkCryptoProfile refuses a PODIUM_CRYPTO_PROFILE or
// PODIUM_CRYPTO_EXCEPTIONS value the settings do not admit, the empty
// profile included, before cmd reads any other setting. Commands that use
// the profile read it again where they evaluate it.
//
// Spec: §13.12 (Cryptography profile)
func checkCryptoProfile(cmd string) error {
	if profileExemptCommands[cmd] {
		return nil
	}
	_, err := cryptoprofile.FromEnv(os.LookupEnv)
	return err
}

// versionLines are the lines `podium version` prints: the build, and the
// cryptography profile and exception entries the environment sets, or the
// refusal of an invalid value, which the command reports without failing.
//
// Spec: §13.12 (Cryptography profile)
func versionLines() []string {
	profile := "cryptography: "
	if s, err := cryptoprofile.FromEnv(os.LookupEnv); err != nil {
		profile += "invalid (" + err.Error() + ")"
	} else {
		profile += s.Describe()
	}
	return []string{"podium " + buildinfo.String(), profile}
}
