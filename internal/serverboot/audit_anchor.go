package serverboot

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/sign"
)

// openAuditStream opens the registry's §8.3 audit stream over the
// PODIUM_AUDIT_LOG_PATH destination list, with the §13.12 transport and
// queue settings read from the environment when it runs. Every error wraps
// audit.ErrConfig, and run refuses it with config.audit_sink_unavailable
// whatever the anchoring setting (§13.12).
//
// The stream's senders run on context.Background rather than the serve
// context: the shutdown signal cancels the serve context before the HTTP
// drain starts, and the senders keep delivering the records drained requests
// chain until Stream.Shutdown closes them.
//
// version is the §8.6 record version auditSchemaAtOpen decided; a file
// destination whose last record is v2 raises it.
//
// Spec: §8.3, §8.6, §13.8, §13.12
func openAuditStream(cfg *Config, obs audit.Observer, version int) (*audit.Stream, error) {
	opts, err := auditOpenOptions(obs)
	if err != nil {
		return nil, err
	}
	opts.SchemaVersion = version
	return audit.Open(context.Background(), cfg.auditLogPath, opts)
}

// auditOpenOptions reads the §13.12 transport and queue settings of the
// audit stream from the environment.
func auditOpenOptions(obs audit.Observer) (audit.OpenOptions, error) {
	queueMax, err := audit.ParseQueueMaxBytes(envValue("PODIUM_AUDIT_QUEUE_MAX_BYTES"))
	if err != nil {
		return audit.OpenOptions{}, err
	}
	return audit.OpenOptions{
		Service:       "podium-registry",
		TracingStdout: envValue("PODIUM_TRACING") == "stdout",
		HeadersFile:   envValue("PODIUM_AUDIT_HEADERS_FILE"),
		CAFile:        envValue("PODIUM_AUDIT_TLS_CA_FILE"),
		CertFile:      envValue("PODIUM_AUDIT_TLS_CERT_FILE"),
		KeyFile:       envValue("PODIUM_AUDIT_TLS_KEY_FILE"),
		QueueMaxBytes: queueMax,
		Observer:      obs,
	}, nil
}

// auditConfigError makes the config.audit_sink_unavailable refusals that the
// configuration decides, without opening the stream: the queue bound, the
// destination list, and the headers and TLS files. openAuditStream still
// refuses a file destination that cannot be opened for appending, because
// opening it creates the file. fileDest reports whether the list names a
// file destination, which §8.6 anchoring needs.
//
// Spec: §8.3, §13.12
func auditConfigError(cfg *Config) (fileDest bool, err error) {
	opts, err := auditOpenOptions(nil)
	if err == nil {
		fileDest, err = audit.CheckConfig(cfg.auditLogPath, opts)
	}
	if err != nil {
		return false, auditSinkUnavailable(err)
	}
	return fileDest, nil
}

// sharedAnchorKeyPathError refuses a start whose audit anchor key and
// registry signing key name one file while anchoring runs: anchoring on, a
// file destination to anchor, and signing on. The anchor loader reads the
// file the signing loader reads or generates, so the anchor key is the
// signing key whatever the file holds, and loadAnchorSigner would refuse with
// config.audit_anchor_key_shared after the store opened and the key was
// loaded or generated. The configuration alone decides it, so the check reads
// no key: the refusal names the shared file rather than a key_id, whether the
// file exists or not. A path that does not resolve is left to the loaders,
// which refuse it with their own codes.
//
// Spec: §8.6, §13.12 (PODIUM_AUDIT_SIGNING_KEY_PATH, Values the registry refuses)
func sharedAnchorKeyPathError(cfg *Config, fileDest bool) error {
	if cfg.auditAnchorInterval <= 0 || !fileDest || !registrySigningEnabled(cfg.signMode) {
		return nil
	}
	anchorPath, err := auditKeyPath(cfg.auditSigningKeyPath)
	if err != nil {
		return nil
	}
	signPath, err := registrySigningKeyPath(envValue("PODIUM_SIGN_KEY_PATH"))
	if err != nil || !sameFile(anchorPath, signPath) {
		return nil
	}
	return fmt.Errorf("config.audit_anchor_key_shared: PODIUM_AUDIT_SIGNING_KEY_PATH (%s) and PODIUM_SIGN_KEY_PATH (%s) name the same file, so the audit anchor key would be the registry signing key; the anchor key and the registry signing keys must be distinct keypairs, so generate a separate keypair for PODIUM_AUDIT_SIGNING_KEY_PATH", anchorPath, signPath)
}

// sameFile reports whether a and b name one file. When both exist, it
// compares the files os.Stat reaches, so a symbolic link or a hard link to
// the other path is the same file. When either is absent, it compares the
// paths after resolveLinks, so a link whose target does not exist yet, or a
// linked parent directory, still names the file the registry would create.
// It reads no file's content.
func sameFile(a, b string) bool {
	ai, aerr := os.Stat(a)
	bi, berr := os.Stat(b)
	if aerr == nil && berr == nil {
		return os.SameFile(ai, bi)
	}
	return resolveLinks(a, 0) == resolveLinks(b, 0)
}

// maxLinkDepth bounds resolveLinks, as the kernel bounds a lookup, so a link
// cycle ends.
const maxLinkDepth = 40

// resolveLinks returns path made absolute and cleaned, with every symbolic
// link it can follow resolved: the whole path when it exists, a dangling
// link's target, and otherwise the deepest existing parent directory. Past
// maxLinkDepth links, or when the working directory cannot be read, it
// returns the path as far as it resolved.
func resolveLinks(path string, depth int) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	path = filepath.Clean(path)
	if depth >= maxLinkDepth {
		return path
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	if fi, err := os.Lstat(path); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
		if target, err := os.Readlink(path); err == nil {
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(path), target)
			}
			return resolveLinks(target, depth+1)
		}
	}
	dir := filepath.Dir(path)
	if dir == path {
		return path
	}
	return filepath.Join(resolveLinks(dir, depth+1), filepath.Base(path))
}

// auditSinkUnavailable builds the config.audit_sink_unavailable refusal of
// an audit configuration openAuditStream cannot use. The audit.Open text
// that follows the code names the variable at fault.
//
// Spec: §6.10, §13.12
func auditSinkUnavailable(err error) error {
	return fmt.Errorf("config.audit_sink_unavailable: %w", err)
}

// loadAnchorSigner loads and checks the §8.6 audit anchor key ahead of the
// §13.4 first-start rewrite and the bootstrap ingest, so a start it refuses
// changes no stored row. It returns the key and whether anchoring runs.
//
// With the interval at 0 nothing is read. run refuses an unusable audit
// configuration before this call, so the stream it receives opened. A
// stream with no file destination leaves no chain to anchor and only warns.
// With registry signing on, an anchor key that the registry key file also
// carries refuses, whatever its algorithm (refuseSharedAnchorKey).
// Spec: §8.6, §13.12.
func loadAnchorSigner(cfg *Config, stream *audit.Stream, registryKey sign.RegistryManagedKey, signingOn bool) (sign.RegistryManagedKey, bool, error) {
	if cfg.auditAnchorInterval <= 0 {
		return sign.RegistryManagedKey{}, false, nil
	}
	if stream.File() == nil {
		log.Printf("warning: audit anchor disabled: no file destination")
		return sign.RegistryManagedKey{}, false, nil
	}
	key, path, err := loadOrGenerateAuditSigner(cfg.auditSigningKeyPath)
	if err != nil {
		return sign.RegistryManagedKey{}, false, anchorKeyUnavailable(path, err)
	}
	if signingOn {
		// registrySignerFor already resolved this path to load the registry
		// key, so the resolution cannot fail here; the raw value is a fallback
		// for the message alone.
		registryPath, rerr := registrySigningKeyPath(envValue("PODIUM_SIGN_KEY_PATH"))
		if rerr != nil {
			registryPath = envValue("PODIUM_SIGN_KEY_PATH")
		}
		if err := refuseSharedAnchorKey(key, path, registryKey, registryPath); err != nil {
			return sign.RegistryManagedKey{}, false, err
		}
	}
	return key, true, nil
}

// anchorKeyUnavailable builds the config.audit_anchor_key_unavailable refusal.
// An empty path means the default path could not be resolved. The cause is
// never sign.ErrRegistryManagedUnavailable, so errors.Is never classifies an
// anchor failure as a registry-key failure. Spec: §8.6, §13.12.
func anchorKeyUnavailable(path string, err error) error {
	if path == "" {
		return fmt.Errorf("config.audit_anchor_key_unavailable: PODIUM_AUDIT_SIGNING_KEY_PATH is unset and its default ~/.podium/standalone/audit.key cannot be resolved: %w", err)
	}
	return fmt.Errorf("config.audit_anchor_key_unavailable: PODIUM_AUDIT_SIGNING_KEY_PATH resolves to %s, which cannot be read, parsed, or generated as the audit anchor key: %w", path, err)
}

// refuseSharedAnchorKey refuses an anchor key whose public half equals the
// registry signing key or any of its verify: keys, whatever the algorithm. An
// Ed25519 anchor signature carries no purpose context, so a verifier that
// trusts the registry key set would otherwise accept it as an artifact or
// delivery signature over the same bytes. An ML-DSA-87 anchor signature
// carries the anchor context and could not be mistaken that way, but §8.6
// keeps the keys distinct for every algorithm, so the refusal does not look
// at the algorithm. Keys of different algorithms never compare equal. The
// message names the key by key_id and carries no key material.
// Spec: §8.6, §13.12.
func refuseSharedAnchorKey(anchor sign.RegistryManagedKey, anchorPath string, registryKey sign.RegistryManagedKey, registryPath string) error {
	role := sharedKeyRole(anchor.PublicKey, registryKey)
	if role == "" {
		return nil
	}
	return fmt.Errorf("config.audit_anchor_key_shared: the audit anchor key at %s (PODIUM_AUDIT_SIGNING_KEY_PATH) has key_id %s, which the registry signing key file at %s (PODIUM_SIGN_KEY_PATH) carries as its %s key; the anchor key and the registry signing keys must be distinct keypairs, so generate a separate keypair for PODIUM_AUDIT_SIGNING_KEY_PATH", anchorPath, anchor.PublicKey.KeyID(), registryPath, role)
}

// sharedKeyRole names the role in which registryKey carries pub: "signing"
// for its public key, "verify:" for one of its verification-only keys, and ""
// when it carries pub in neither.
func sharedKeyRole(pub sign.PublicKey, registryKey sign.RegistryManagedKey) string {
	if pub.Equal(registryKey.PublicKey) {
		return "signing"
	}
	for _, k := range registryKey.Trusted {
		if pub.Equal(k) {
			return "verify:"
		}
	}
	return ""
}

// startAnchorScheduler starts the §8.6 local chain-head anchoring scheduler
// with the anchor key loadAnchorSigner loaded and checked. The scheduler
// runs in its own goroutine, never blocks startup, and records a failed
// periodic attempt as audit.anchor_failed.
func startAnchorScheduler(ctx context.Context, cfg *Config, stream *audit.Stream, signer sign.Provider) {
	sched := &audit.Scheduler{
		Sink:     stream,
		Signer:   signer,
		Interval: time.Duration(cfg.auditAnchorInterval) * time.Second,
		OnFailure: func(err error) {
			log.Printf("audit anchor failure: %v", err)
		},
	}
	go func() {
		if err := sched.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("audit anchor scheduler stopped: %v", err)
		}
	}()
	log.Printf("audit anchor scheduler running (interval=%ds)", cfg.auditAnchorInterval)
}

// newReAnchor returns the §8.6 immediate re-anchor hook. A retention pass
// that drops events and an erasure that redacts them both rewrite the hash
// chain, which moves its head and leaves the last anchor naming a superseded
// head. The hook anchors the new head with the caller's context so verifiers
// do not wait for the next scheduler tick. Only the periodic scheduler
// records audit.anchor_failed; a failed re-anchor logs, and the next tick
// anchors the head.
//
// Spec: §8.6
func newReAnchor(stream *audit.Stream, signer sign.Provider) func(context.Context) {
	return func(ctx context.Context) {
		if _, err := audit.Anchor(ctx, stream, signer); err != nil {
			log.Printf("audit re-anchor after chain rewrite failed: %v", err)
		}
	}
}

// startVerifyScheduler bootstraps the §8.6 audit-integrity
// verification scheduler. It re-verifies the hash chain on a cadence
// and, on a detected gap, records an audit.gap_detected event and logs
// an alert ("Detection of gaps is automated and alerted"). The
// scheduler runs in its own goroutine and never blocks startup.
//
// A stream with no file destination, or a nil stream, disables
// verification, because there is no local chain to walk. The verification
// pass needs no signer, so it runs independently of whether anchoring is
// enabled.
func startVerifyScheduler(ctx context.Context, cfg *Config, stream *audit.Stream) {
	if stream.File() == nil {
		log.Printf("warning: audit verify disabled: no file destination")
		return
	}
	sched := &audit.VerifyScheduler{
		Sink:     stream,
		Interval: time.Duration(cfg.auditVerifyInterval) * time.Second,
		OnGap: func(err error) {
			log.Printf("audit integrity ALERT: hash-chain gap detected: %v", err)
		},
		// Spec: §8.6 (Link lengths and version regressions) — a file whose
		// only finding is a version regression verifies with a warning.
		OnRegression: func(hashes []string) {
			log.Printf("warning: audit file %s holds %d version regression(s): a v1 record follows a v2 record, which a writer of a release before 0.9.0 appends; first regressing record %s; upgrade every Podium binary that writes the file and point the destination at a new file", stream.File().Path(), len(hashes), hashes[0])
		},
	}
	go func() {
		if err := sched.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("audit verify scheduler stopped: %v", err)
		}
	}()
	log.Printf("audit verify scheduler running (interval=%ds)", cfg.auditVerifyInterval)
}

// loadOrGenerateAuditSigner reads the §8.6 anchor keypair from path,
// generating and writing one when the file is absent, and returns the key
// with the path it resolved (~/.podium/standalone/audit.key when path is
// empty). The returned path is empty only when the default cannot be
// resolved. The file uses the registry key-file format, and any verify: line
// is ignored because the anchor key is not rotated through a verification key
// set.
func loadOrGenerateAuditSigner(path string) (sign.RegistryManagedKey, string, error) {
	path, err := auditKeyPath(path)
	if err != nil {
		return sign.RegistryManagedKey{}, "", err
	}
	kf, err := readOrCreateKeyFile(path)
	if err != nil {
		return sign.RegistryManagedKey{}, path, err
	}
	return sign.RegistryManagedKey{PrivateKey: kf.Private, PublicKey: kf.Public, Context: sign.ContextAuditAnchor}, path, nil
}

// auditKeyPath resolves the anchor key file: path when it is set, and
// ~/.podium/standalone/audit.key otherwise.
func auditKeyPath(path string) (string, error) {
	if path != "" {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".podium", "standalone", "audit.key"), nil
}

// readOrCreateKeyFile reads the signing key file at path, or generates a
// keypair and writes it there when the file is absent. It generates only on
// fs.ErrNotExist, so an unreadable or malformed file is an error and is never
// overwritten. Both callers, the registry key and the §8.6 anchor key, sign
// under either algorithm, so a file with no private: line is refused. A
// generated key is an ML-DSA-87 key for both (§8.6, §13.12).
func readOrCreateKeyFile(path string) (sign.KeyFile, error) {
	kf, err := sign.ReadKeyFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return generateKeyFile(path)
	}
	if err != nil {
		return sign.KeyFile{}, err
	}
	if _, err := sign.SigningKey(kf, path); err != nil {
		return sign.KeyFile{}, err
	}
	return kf, nil
}

// generateKeyFile writes a fresh keypair of sign.DefaultAlgorithm to path and
// returns it.
//
// Spec: §8.6, §13.12 (Signing) — the registry key and the anchor key a
// registry generates on first run are ML-DSA-87 keys.
func generateKeyFile(path string) (sign.KeyFile, error) {
	// GenerateKey reads crypto/rand, which does not return an error on the
	// supported platforms, so the error branch has no test.
	priv, err := sign.GenerateKey(sign.DefaultAlgorithm)
	if err != nil {
		return sign.KeyFile{}, err
	}
	kf := sign.KeyFile{Private: priv, Public: priv.Public()}
	if err := sign.WriteKeyFile(path, kf); err != nil {
		return sign.KeyFile{}, err
	}
	return kf, nil
}
