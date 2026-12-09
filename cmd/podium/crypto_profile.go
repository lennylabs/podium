package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/lennylabs/podium/internal/buildinfo"
	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/version"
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

// pinRefusal returns the cnsa2 refusal of a sha256: content pin under the
// process's settings, or nil.
//
// Spec: §4.7.6, §13.12 (Evaluation)
func pinRefusal(pin string) error {
	return version.ContentPinRefusalOf(pin, cliCryptoSettings())
}

// signProfileCheck is the cnsa2 evaluation of podium sign and podium verify,
// made before they sign, verify, or send a request. It returns the exit
// status of a refusal, or 0: an Ed25519 key of the registry-managed provider
// without a signing entry, and the sigstore-keyless provider without a bare
// attestation entry, exit 2 with config.crypto_profile_violation; a sha256:
// value given to --content-hash without a content-pin entry exits 1 with
// materialize.crypto_profile_violation. Each use names the key material the
// command reads.
//
// Spec: §4.7.9, §13.12 (Evaluation)
func signProfileCheck(stderr io.Writer, providerName, contentHash string, uses ...keyUse) int {
	s := cliCryptoSettings()
	if !s.CNSA2() {
		return 0
	}
	var v cryptoprofile.Violations
	switch strings.ToLower(providerName) {
	case "sigstore-keyless":
		v.Check(s, cryptoprofile.ClassOther, cryptoprofile.Violation{Surface: cryptoprofile.Attestation, Setting: "--provider sigstore-keyless", Detail: "signs and verifies under the ECDSA P-256 certificates of a Sigstore instance"})
	case "registry-managed":
		for _, use := range uses {
			provider, err := loadSignatureProvider(providerName, use)
			if err != nil {
				continue // the command's own load reports it
			}
			for _, k := range providerKeys(provider) {
				if k.Algorithm() != sign.AlgorithmMLDSA87 {
					v.Check(s, cryptoprofile.ClassOther, cryptoprofile.Violation{Surface: cryptoprofile.Signing, Setting: "the registry-managed key", Detail: "is the Ed25519 key " + k.KeyID()})
				}
			}
		}
	}
	if err := v.Err(); err != nil {
		_, _ = fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	if strings.HasPrefix(contentHash, "sha256:") && s.Strict(cryptoprofile.ContentPin) {
		err := &cryptoprofile.UseError{Surface: cryptoprofile.ContentPin, Detail: "the cnsa2 profile refuses the sha256: value " + contentHash + "; pass its sha384: content digest, or add content-pin to PODIUM_CRYPTO_EXCEPTIONS"}
		_, _ = fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	return 0
}

// providerKeys returns the keys of a registry-managed provider: its signing
// key and every trusted key.
func providerKeys(p sign.Provider) []sign.PublicKey {
	k, ok := p.(sign.RegistryManagedKey)
	if !ok {
		return nil
	}
	var out []sign.PublicKey
	if len(k.PrivateKey) > 0 {
		out = append(out, k.PrivateKey.Public())
	}
	return append(out, k.Trusted...)
}

// profileFromGetenv reads the settings from getenv, or the default
// profile's when they do not parse, which checkCryptoProfile refuses first.
func profileFromGetenv(getenv func(string) string) cryptoprofile.Settings {
	s, err := cryptoprofile.FromEnv(func(k string) (string, bool) {
		v := getenv(k)
		return v, v != ""
	})
	if err != nil {
		return cryptoprofile.Settings{}
	}
	return s
}
