package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/lennylabs/podium/internal/duration"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/version"
)

// signCmd produces a signature envelope for an artifact's canonical
// content hash. spec §4.7.9: `podium sign <artifact>` for explicit
// signing outside the ingest flow. The lower-level `--content-hash`
// form signs a raw hash without resolving an artifact.
//
//	podium sign <artifact> [--registry URL] [--provider ...]
//	podium sign --content-hash sha256:... [--provider ...]
func signCmd(args []string) int {
	fs := flag.NewFlagSet("sign", flag.ContinueOnError)
	setUsage(fs, "Sign an artifact (or an explicit content hash) via the configured signature provider.")
	registry := fs.String("registry", os.Getenv("PODIUM_REGISTRY"), "registry URL (resolves the <artifact> form)")
	contentHash := fs.String("content-hash", "", "sha256:<hex> or sha384:<hex> content hash (lower-level alternative to <artifact>)")
	providerName := fs.String("provider", envDefault("PODIUM_SIGNATURE_PROVIDER", "registry-managed"), "noop|registry-managed|sigstore-keyless")
	fs.SetOutput(os.Stderr)
	artifact, _, err := parsePositional(fs, args)
	if err != nil {
		return parseExit(err)
	}

	hash, digest := *contentHash, ""
	// Spec: §4.7.9, §13.12 (Evaluation) — under cnsa2 the key and the value
	// are evaluated before the command signs or sends a request.
	if code := signProfileCheck(os.Stderr, *providerName, *contentHash, keyForSign); code != 0 {
		return code
	}
	if artifact != "" {
		if *contentHash != "" {
			fmt.Fprintln(os.Stderr, "error: pass either <artifact> or --content-hash, not both")
			return 2
		}
		if *registry == "" {
			fmt.Fprintln(os.Stderr, "error: --registry is required to resolve <artifact>")
			return 2
		}
		served, code := resolveArtifactSignature(*registry, artifact)
		if code != 0 {
			return code
		}
		hash, digest = served.ContentHash, served.ContentDigest
	}
	if hash == "" {
		fmt.Fprintln(os.Stderr, "error: provide <artifact> or --content-hash sha256:<hex>")
		return 2
	}

	provider, err := loadSignatureProvider(*providerName, keyForSign)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	envelope, err := signArtifact(context.Background(), provider, artifact != "", hash, digest)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sign failed: %v\n", err)
		return 1
	}
	fmt.Println(envelope)
	return 0
}

// verifyCmd verifies a signature envelope. spec §4.7.9: `podium verify
// <artifact>` performs ad-hoc verification of the §4.7.10 delivery signature
// the registry serves for the artifact over the delivery hash it serves. With
// an explicit --signature, the <artifact> form verifies that envelope over the
// artifact's content hash instead, so `podium verify <artifact> --signature
// "$(podium sign <artifact>)"` round-trips. The lower-level `--content-hash` +
// `--signature` form verifies an explicit pair without resolving an artifact.
// Exits 0 on a valid signature, 1 on mismatch or other error.
//
//	podium verify <artifact> [--signature <envelope>] [--registry URL] [--provider ...]
//	podium verify --content-hash sha256:... --signature <envelope> [--provider ...]
func verifyCmd(args []string) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	setUsage(fs, "Verify an artifact's delivery signature (or an explicit content hash + signature).")
	registry := fs.String("registry", os.Getenv("PODIUM_REGISTRY"), "registry URL (resolves the <artifact> form)")
	contentHash := fs.String("content-hash", "", "sha256:<hex> or sha384:<hex> content hash (lower-level alternative to <artifact>)")
	signature := fs.String("signature", "", "signature envelope; with <artifact>, verified over its content hash in addition to the delivery signature")
	providerName := fs.String("provider", envDefault("PODIUM_SIGNATURE_PROVIDER", "registry-managed"), "noop|registry-managed|sigstore-keyless")
	fs.SetOutput(os.Stderr)
	artifact, _, err := parsePositional(fs, args)
	if err != nil {
		return parseExit(err)
	}

	hash := *contentHash
	sig := *signature
	// Spec: §4.7.9, §13.12 (Evaluation) — under cnsa2 the key set and the
	// value are evaluated before the command verifies or sends a request.
	uses := []keyUse{keyForVerify}
	if artifact != "" {
		uses = []keyUse{keyForDelivery}
	}
	if code := signProfileCheck(os.Stderr, *providerName, *contentHash, uses...); code != 0 {
		return code
	}
	if artifact != "" {
		if *contentHash != "" {
			fmt.Fprintln(os.Stderr, "error: pass either <artifact> or --content-hash, not both")
			return 2
		}
		if *registry == "" {
			fmt.Fprintln(os.Stderr, "error: --registry is required to resolve <artifact>")
			return 2
		}
		// Spec: §4.7.9, §4.7.11 — the consumer trust policy loads first, so
		// a policy that does not load exits 2 whatever the argument, and
		// the requested ID meets the well-formed rule before it is sent.
		att, err := newSyncAttestation(workingDir())()
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 2
		}
		request, err := verifyRequest(artifact)
		if err != nil {
			fmt.Fprintf(os.Stderr, "verify failed: %v\n", err)
			return 1
		}
		body, code := resolveCopy(*registry, request.ID, request.Layer)
		if code != 0 {
			return code
		}
		return verifyArtifact(os.Stdout, os.Stderr, att, *registry, request, body, *providerName, sig)
	}
	if hash == "" || sig == "" {
		fmt.Fprintln(os.Stderr, "error: provide <artifact>, or --content-hash and --signature")
		return 2
	}

	provider, err := loadSignatureProvider(*providerName, keyForVerify)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	if err := provider.Verify(context.Background(), hash, sig); err != nil {
		fmt.Fprintf(os.Stderr, "verify failed: %v\n", err)
		return 1
	}
	if ed25519OverSHA384(context.Background(), provider, hash, sig) {
		fmt.Fprintln(os.Stderr, "warning: an Ed25519 key verified this signature over a sha384: value; such a signature cannot be told apart from a version 3 delivery signature over the same bytes")
	}
	fmt.Fprintln(os.Stderr, "verify ok")
	return 0
}

// errEd25519SHA384 refuses the --content-hash form of podium sign over a
// sha384: value under an Ed25519 key.
var errEd25519SHA384 = errors.New("an Ed25519 key does not sign a sha384: value, because the signature cannot be told apart from a version 3 delivery signature over the same bytes; pass a sha256: value, or rotate the registry key to ML-DSA-87 (podium admin signing-key rotate --algorithm ml-dsa-87)")

// isSHA384Value reports whether a --content-hash value carries the sha384:
// tag; the signer and verifier check the rest of its form.
func isSHA384Value(value string) bool {
	return strings.HasPrefix(value, "sha384:")
}

// ed25519OverSHA384 reports whether an Ed25519 key of a registry-managed
// verifier verifies signature over a sha384: value, which an earlier release
// signed and which podium verify still accepts with a warning.
//
// Spec: §4.7.9.
func ed25519OverSHA384(ctx context.Context, provider sign.Provider, value, signature string) bool {
	key, ok := provider.(sign.RegistryManagedKey)
	if !ok || !isSHA384Value(value) {
		return false
	}
	return key.OnlyAlgorithm(sign.AlgorithmEd25519).Verify(ctx, value, signature) == nil
}

// signArtifact signs for podium sign. The <artifact> form under the
// registry-managed provider signs the message a stored-row signature of the
// key covers, the content hash under Ed25519 and the served record's content
// digest under ML-DSA-87, and the --content-hash form, like every other
// provider, signs the value it is given, apart from a sha384: value under an
// Ed25519 key, which it refuses.
//
// Spec: §4.7.9.
func signArtifact(ctx context.Context, provider sign.Provider, artifactForm bool, hash, digest string) (string, error) {
	key, ok := provider.(sign.RegistryManagedKey)
	if ok && artifactForm {
		if key.SigningAlgorithm() == sign.AlgorithmMLDSA87 && digest == "" {
			return "", errors.New("the registry served no content digest for the artifact, such as for a version 2 delivery record, and an ML-DSA-87 key signs the content digest")
		}
		return key.SignStored(ctx, hash, digest)
	}
	// An Ed25519 signature over the 48 bytes of a sha384: value would also be
	// a valid version 3 delivery signature over those bytes. The refusal sits
	// here rather than in the signer, which keeps signing delivery hashes.
	if ok && key.SigningAlgorithm() == sign.AlgorithmEd25519 && isSHA384Value(hash) {
		return "", errEd25519SHA384
	}
	return provider.Sign(ctx, hash)
}

// servedAttestation is the integrity material `podium sign <artifact>` reads
// from a load_artifact response: the §4.7.6 content hash, and the §4.7.10
// content digest that a version 3 or version 4 record carries, one of which
// it signs.
type servedAttestation struct {
	ContentHash   string `json:"content_hash"`
	ContentDigest string `json:"content_digest"`
}

// resolveArtifactSignature fetches an artifact's content hash via the
// registry's load_artifact path for `podium sign <artifact>`. spec: §4.7.9 —
// the `<artifact>` form resolves the artifact rather than operating on a raw
// hash. A non-zero code is the process exit to return; the caller stops on a
// non-zero. `podium verify <artifact>` does not read the body here: it hands
// the raw body to the §4.7.10 decoding, which owns every refusal.
func resolveArtifactSignature(registry, artifactID string) (servedAttestation, int) {
	out, code := resolveCopy(registry, artifactID, "")
	if code != 0 {
		return servedAttestation{}, code
	}
	var resp servedAttestation
	if err := json.Unmarshal(out, &resp); err != nil {
		fmt.Fprintf(os.Stderr, "resolve %s: decode response: %v\n", artifactID, err)
		return servedAttestation{}, 1
	}
	if resp.ContentHash == "" {
		fmt.Fprintf(os.Stderr, "resolve %s: registry returned no content hash\n", artifactID)
		return servedAttestation{}, 1
	}
	return resp, 0
}

// verifyRequest reads the <artifact> argument of `podium verify` as the
// request it binds the served record to. The argument is an artifact ID, or
// an ID with the §4.2 layer qualifier and no pin, which names the layer whose
// copy the command reads; that layer is an explicit one, so the binding
// requires a version 3 record that names it. An argument with a pin, or one
// that does not follow the reference grammar, is checked whole against the
// well-formed rule, which refuses the @ it holds as it did before the
// qualified form, so a pin stays refused with materialize.request_mismatch.
// The canonical ID meets the well-formed rule before the request is sent.
//
// Spec: §4.2 (Layer-qualified references), §4.7.9, §4.7.10 (Record version
// negotiation), §4.7.11 (Well-formed requests and records)
func verifyRequest(arg string) (attest.Request, error) {
	ref, err := version.ParseReference(arg)
	// A qualifier that breaks the §4.6 layer ID rule, such as an earlier
	// release's percent-encoded one, is refused with a reason that names it
	// rather than the @ the well-formed rule reads.
	if errors.Is(err, version.ErrInvalidLayerRef) && attest.CheckRequestedID(strings.SplitN(arg, "@", 2)[0]) == nil {
		return attest.Request{}, attest.RefuseRequestedLayerRef()
	}
	if err != nil || ref.Pin != "" {
		if err := attest.CheckRequestedID(arg); err != nil {
			return attest.Request{}, err
		}
		// The well-formed rule refuses every @, so an argument that reaches
		// here holds none, and ParseReference does not refuse such text.
		return attest.Request{}, fmt.Errorf("verify: %q is not an artifact ID", arg)
	}
	if err := attest.CheckRequestedID(ref.ID); err != nil {
		return attest.Request{}, err
	}
	return attest.Request{ID: ref.ID, Layer: ref.Layer}, nil
}

// resolveCopy loads the copy of one layer and returns the raw 2xx body: a
// non-empty layer is sent raw in the load's layer parameter, so the registry
// serves that layer's copy (§7.2 Load request), and the empty layer sends none
// and reads the caller's serving copy. It decodes nothing, so the §4.7.10
// step 2 record version check of `podium verify <artifact>` runs before any
// member is read.
//
// Spec: §4.7.9, §4.7.10 (Verification procedure step 2)
func resolveCopy(registry, artifactID, layer string) ([]byte, int) {
	endpoint := registry + "/v1/load_artifact?id=" + url.QueryEscape(artifactID)
	if layer != "" {
		endpoint += "&layer=" + url.QueryEscape(layer)
	}
	// Spec: §4.7.10 (Record version negotiation) — the load names the
	// highest record version this build implements, which a registry before
	// 0.8.0 ignores.
	out, status := doJSONHeaders(endpoint, "GET", nil, map[string]string{server.DeliveryRecordHeader: version.DeliveryRecordHeaderValue()})
	if status >= 400 {
		fmt.Fprintf(os.Stderr, "resolve %s failed: HTTP %d\n%s\n", artifactID, status, out)
		return nil, 1
	}
	return out, 0
}

// keyUse names the half of the registry-managed keypair a command needs.
type keyUse int

const (
	// keyForSign resolves the private half, for podium sign.
	keyForSign keyUse = iota
	// keyForVerify resolves the verification key set to check an envelope
	// over a content hash, for podium verify.
	keyForVerify
	// keyForDelivery resolves the verification key set to check a §4.7.10
	// delivery signature, for podium verify <artifact>. It differs from
	// keyForVerify only in the ML-DSA-87 context the verifier applies.
	keyForDelivery
)

// loadSignatureProvider builds the named provider. The noop arm ignores use.
// The sigstore-keyless arm is built by sigstoreKeylessProvider from the
// PODIUM_SIGSTORE_* variables, and only its sign use reads
// PODIUM_SIGSTORE_REQUEST_TIMEOUT. The registry-managed arm, the default,
// resolves
// exactly the material use names: the verification key set from
// PODIUM_SIGNATURE_VERIFY_KEY when set (authoritative, so a malformed list is
// an error) and otherwise from the public: and verify: lines of the registry
// key file at sign.KeyFilePath(PODIUM_SIGN_KEY_PATH); the private half from
// that key file alone, because the variable carries public keys only. On a
// standalone machine both resolve the file the registry generated. A failed
// resolution leads with config.signature_provider_unavailable and returns
// before any Sign or Verify call.
//
// Spec: §4.7.9, §6.2.
func loadSignatureProvider(name string, use keyUse) (sign.Provider, error) {
	switch strings.ToLower(name) {
	case "noop":
		return sign.Noop{}, nil
	case "sigstore-keyless":
		return sigstoreKeylessProvider(use)
	case "registry-managed":
		switch use {
		case keyForSign:
			return registryManagedSigner()
		case keyForDelivery:
			return registryManagedVerifier(sign.ContextDelivery)
		}
		return registryManagedVerifier(sign.ContextArtifact)
	}
	return nil, fmt.Errorf("unknown signature provider: %s", name)
}

// The §6.2 defaults for the sigstore-keyless signing endpoints. The library
// applies no default, so only the CLI ever reaches a public-good instance.
// The Rekor value is the Rekor v2 shard the public-good signing_config lists
// as current; the shard rotates, so a later release updates it.
//
// Spec: §6.2.
const (
	defaultFulcioURL = "https://fulcio.sigstore.dev"
	defaultRekorURL  = "https://log2025-1.rekor.sigstore.dev"
	defaultTSAURL    = "https://timestamp.sigstore.dev/api/v1/timestamp"
)

// sigstoreKeylessProvider builds the keyless provider from the environment.
// The trust root is the trusted_root.json at
// PODIUM_SIGSTORE_TRUSTED_ROOT_FILE; a read failure leaves it empty rather
// than failing the command, because Verify refuses every bundle against an
// empty trust root and Sign does not read it. The signing endpoints take their
// §6.2 defaults when unset or empty. The identity policy comes from
// PODIUM_SIGSTORE_CERT_IDENTITY and PODIUM_SIGSTORE_CERT_OIDC_ISSUER, and an
// incomplete policy makes Verify refuse every bundle. For keyForSign the
// per-request deadline comes from PODIUM_SIGSTORE_REQUEST_TIMEOUT, and an
// invalid value fails before Sign contacts any Sigstore endpoint. For
// keyForVerify the variable is not read, because verification is offline and
// a stray value must not break it.
//
// Spec: §4.7.9, §6.2.
func sigstoreKeylessProvider(use keyUse) (sign.SigstoreKeyless, error) {
	var timeout time.Duration
	if use == keyForSign {
		var err error
		if timeout, err = sigstoreRequestTimeout(); err != nil {
			return sign.SigstoreKeyless{}, err
		}
	}
	root, _ := os.ReadFile(os.Getenv("PODIUM_SIGSTORE_TRUSTED_ROOT_FILE"))
	return sign.SigstoreKeyless{
		FulcioURL: envDefault("PODIUM_SIGSTORE_FULCIO_URL", defaultFulcioURL),
		RekorURL:  envDefault("PODIUM_SIGSTORE_REKOR_URL", defaultRekorURL),
		TSAURL:    envDefault("PODIUM_SIGSTORE_TSA_URL", defaultTSAURL),
		OIDCToken: os.Getenv("PODIUM_SIGSTORE_OIDC_TOKEN"),
		TrustRoot: root,
		Identity: sign.NewIdentityPolicy(
			os.Getenv("PODIUM_SIGSTORE_CERT_IDENTITY"),
			os.Getenv("PODIUM_SIGSTORE_CERT_OIDC_ISSUER"),
		),
		RequestTimeout: timeout,
	}, nil
}

// sigstoreRequestTimeout reads PODIUM_SIGSTORE_REQUEST_TIMEOUT. An unset
// value, or one that is blank after trimming, takes the library default. A
// value that is not a positive duration is refused with config.invalid,
// because an interactive command reports an operator's typo rather than
// silently signing under a different bound.
//
// Spec: §4.7.9, §6.2.
func sigstoreRequestTimeout() (time.Duration, error) {
	raw := os.Getenv("PODIUM_SIGSTORE_REQUEST_TIMEOUT")
	v := strings.TrimSpace(raw)
	if v == "" {
		return sign.DefaultRequestTimeout, nil
	}
	d, err := duration.Parse(v)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("config.invalid: PODIUM_SIGSTORE_REQUEST_TIMEOUT %q is not a positive duration such as 60s", raw)
	}
	return d, nil
}

// registryManagedSigner reads the private half from the registry key file.
// PODIUM_SIGNATURE_VERIFY_KEY is not read. A key file with no private: line, a
// consumer's public-only copy, is refused before any provider is built, so it
// never yields a signer with a nil private key.
//
// Spec: §4.7.9.
func registryManagedSigner() (sign.Provider, error) {
	path, err := sign.KeyFilePath(os.Getenv("PODIUM_SIGN_KEY_PATH"))
	if err == nil {
		var kf sign.KeyFile
		if kf, err = sign.ReadKeyFile(path); err == nil {
			var priv sign.PrivateKey
			if priv, err = sign.SigningKey(kf, path); err == nil {
				return sign.RegistryManagedKey{PrivateKey: priv, Context: sign.ContextArtifact}, nil
			}
		}
	}
	return nil, fmt.Errorf("config.signature_provider_unavailable: the registry key file (PODIUM_SIGN_KEY_PATH) yields no private key to sign with: %w", err)
}

// registryManagedVerifier resolves the verification key set in the §4.7.9
// order through sign.VerificationKeys, the resolver podium-mcp also uses, and
// verifies under purpose, the ML-DSA-87 context of the signature it checks.
//
// Spec: §4.7.9, §6.2.
func registryManagedVerifier(purpose string) (sign.Provider, error) {
	keys, err := sign.VerificationKeys(os.Getenv("PODIUM_SIGNATURE_VERIFY_KEY"), os.Getenv("PODIUM_SIGN_KEY_PATH"))
	if err != nil {
		return nil, fmt.Errorf("config.signature_provider_unavailable: %w", err)
	}
	return sign.RegistryManagedKey{Trusted: keys, Context: purpose}, nil
}
