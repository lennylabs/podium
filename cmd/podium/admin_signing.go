package main

import (
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/lennylabs/podium/pkg/sign"
)

// adminSigningKeyCmd dispatches `podium admin signing-key generate|rotate`,
// which write the registry-managed key file (§4.7.9).
func adminSigningKeyCmd(args []string) int {
	if len(args) < 1 || isHelpArg(args[0]) {
		printGroupHelp("admin signing-key", "Generate or rotate the registry signing key file.", [][2]string{
			{"generate", "Write a new registry signing key file."},
			{"rotate", "Replace the signing key and keep the previous keys as verify: lines."},
		})
		if len(args) < 1 {
			return 2
		}
		return 0
	}
	switch args[0] {
	case "generate":
		return signingKeyGenerate(args[1:], os.Stdout, os.Stderr)
	case "rotate":
		return signingKeyRotate(args[1:], os.Stdout, os.Stderr)
	default:
		fmt.Fprintf(os.Stderr, "unknown signing-key subcommand: %s\n", args[0])
		return 2
	}
}

// signingKeyOptions holds the parsed flags of a signing-key subcommand.
type signingKeyOptions struct {
	// path is the --key-file value.
	path string
	// algorithm is the --algorithm value, or "" when the flag is absent and
	// the subcommand's default applies.
	algorithm sign.Algorithm
}

// signingKeyFlags parses the subcommand's flags. --key-file has no default:
// on an operator's shell PODIUM_SIGN_KEY_PATH is usually unset, and the
// standalone default path would then name the operator's personal key, so
// a bare invocation must not resolve one. --algorithm takes ed25519 or
// ml-dsa-87, and any other value is a usage error refused before any file is
// read or written. ok is false on a parse or usage failure, and code is then
// the exit status.
//
// Spec: §13.12 (Signing).
func signingKeyFlags(name, description string, args []string, stderr io.Writer, staged *string) (opts signingKeyOptions, code int, ok bool) {
	flags := flag.NewFlagSet("admin signing-key "+name, flag.ContinueOnError)
	setUsage(flags, description)
	flags.SetOutput(stderr)
	keyFile := flags.String("key-file", "", "path to the registry signing key file (required)")
	algorithm := flags.String("algorithm", "", algorithmUsage(name))
	if staged != nil {
		flags.StringVar(staged, "staged-out", "", "also write the previous file plus a verify: line for the new key, for a multi-replica roll")
	}
	if err := flags.Parse(args); err != nil {
		return opts, parseExit(err), false
	}
	if flags.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "error: unexpected argument %q\n", flags.Arg(0))
		flags.Usage()
		return opts, 2, false
	}
	if *keyFile == "" {
		_, _ = fmt.Fprintln(stderr, "error: --key-file is required")
		flags.Usage()
		return opts, 2, false
	}
	switch alg := sign.Algorithm(*algorithm); alg {
	case "", sign.AlgorithmEd25519, sign.AlgorithmMLDSA87:
		opts.algorithm = alg
	default:
		_, _ = fmt.Fprintf(stderr, "error: --algorithm %q is not %s or %s\n", *algorithm, sign.AlgorithmEd25519, sign.AlgorithmMLDSA87)
		flags.Usage()
		return opts, 2, false
	}
	opts.path = *keyFile
	return opts, 0, true
}

// algorithmUsage is the --algorithm help text, which names the subcommand's
// default.
func algorithmUsage(name string) string {
	if name == "rotate" {
		return "algorithm of the new signing key: ed25519 or ml-dsa-87 (default: the algorithm of the key it replaces)"
	}
	return "algorithm of the signing key: ed25519 or ml-dsa-87 (default " + string(sign.DefaultAlgorithm) + ")"
}

// signingKeyGenerate writes a new key file and refuses to replace an existing
// one, because the key it holds may have signed stored rows. --algorithm
// defaults to ml-dsa-87; an operator whose consumers cannot read record
// version 4 passes --algorithm ed25519.
//
//	podium admin signing-key generate --key-file F [--algorithm ed25519|ml-dsa-87]
//
// Spec: §4.7.9, §13.12 (Signing).
func signingKeyGenerate(args []string, stdout, stderr io.Writer) int {
	opts, code, ok := signingKeyFlags("generate", "Write a new registry signing key file.", args, stderr, nil)
	if !ok {
		return code
	}
	path, alg := opts.path, opts.algorithm
	if alg == "" {
		alg = sign.DefaultAlgorithm
	}
	_, err := os.Lstat(path)
	if err == nil {
		_, _ = fmt.Fprintf(stderr, "error: %s already exists; use `podium admin signing-key rotate` to replace its signing key\n", path)
		return 1
	}
	if !errors.Is(err, fs.ErrNotExist) {
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	kf, err := newSigningKeyFile(alg, nil)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	if err := sign.WriteKeyFile(path, kf); err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	printKeySet(stdout, kf)
	return 0
}

// signingKeyRotate replaces the signing key and keeps the previous public key
// and every previous verify: key as verify: lines, so rows signed under them
// stay admitted until sign-stored-rows re-signs them. With --staged-out it
// first writes the previous file plus a verify: line for the new key, which a
// multi-replica roll deploys to every replica before the rotated file.
//
// --algorithm names the new key's algorithm and defaults to that of the key it
// replaces, and the command warns on stderr when it writes an Ed25519 key.
//
//	podium admin signing-key rotate --key-file F [--staged-out S] [--algorithm ed25519|ml-dsa-87]
//
// Spec: §4.7.9, §13.12 (Signing).
func signingKeyRotate(args []string, stdout, stderr io.Writer) int {
	var staged string
	opts, code, ok := signingKeyFlags("rotate", "Replace the signing key and keep the previous keys as verify: lines.", args, stderr, &staged)
	if !ok {
		return code
	}
	path := opts.path
	if staged != "" && filepath.Clean(staged) == filepath.Clean(path) {
		_, _ = fmt.Fprintln(stderr, "error: --staged-out must name a file other than --key-file")
		return 1
	}
	prev, err := sign.ReadKeyFile(path)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	alg := opts.algorithm
	if alg == "" {
		alg = prev.Public.Algorithm()
	}
	next, err := newSigningKeyFile(alg, append([]sign.PublicKey{prev.Public}, prev.Verify...))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	if staged != "" {
		stagedFile := prev
		stagedFile.Verify = append(append([]sign.PublicKey(nil), prev.Verify...), next.Public)
		if err := sign.WriteKeyFile(staged, stagedFile); err != nil {
			_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
	}
	if err := sign.WriteKeyFile(path, next); err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	printKeySet(stdout, next)
	if alg == sign.AlgorithmEd25519 {
		_, _ = fmt.Fprintln(stderr, "warning: the new signing key is an Ed25519 key; rotate to ML-DSA-87 with --algorithm ml-dsa-87 once every consumer runs a release that implements delivery record version 4")
	}
	return 0
}

// newSigningKeyFile generates a keypair of alg and returns a key file that
// signs under it and lists verify as its verification-only keys.
func newSigningKeyFile(alg sign.Algorithm, verify []sign.PublicKey) (sign.KeyFile, error) {
	// crypto/rand.Reader does not return an error on the supported
	// platforms, so the error branch has no test.
	priv, err := sign.GenerateKey(alg)
	if err != nil {
		return sign.KeyFile{}, fmt.Errorf("generate signing key: %w", err)
	}
	return sign.KeyFile{Private: priv, Public: priv.Public(), Verify: verify}, nil
}

// printKeySet writes the key file's verification key set as one
// comma-separated line of base64 keys, signing key first, which is the value
// a consumer's PODIUM_SIGNATURE_VERIFY_KEY takes, and then one line per key
// naming its key_id and role.
func printKeySet(w io.Writer, kf sign.KeyFile) {
	keys := append([]sign.PublicKey{kf.Public}, kf.Verify...)
	encoded := make([]string, len(keys))
	for i, k := range keys {
		encoded[i] = base64.StdEncoding.EncodeToString(k)
	}
	_, _ = fmt.Fprintln(w, strings.Join(encoded, ","))
	for i, k := range keys {
		role := "verify"
		if i == 0 {
			role = "signing"
		}
		_, _ = fmt.Fprintf(w, "key_id=%s role=%s\n", k.KeyID(), role)
	}
}
