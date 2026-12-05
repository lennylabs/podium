// Command podium-mcp is the MCP server bridge described in spec §6.
//
// The bridge exposes the meta-tools (load_domain, search_domains,
// search_artifacts, load_artifact) over MCP's stdio transport. It
// forwards meta-tool calls to a Podium registry over HTTP, caches
// content-addressed responses, runs the configured HarnessAdapter and
// MaterializationHook chain, and writes adapter output atomically to
// the host's filesystem at load_artifact time (§6.6).
//
// The host configures the binary via env vars, command-line flags, or a
// YAML config file (§6.1 / §6.2; flag > config file > env, see cliconfig.go).
// The env-var forms:
//
//	PODIUM_REGISTRY            Registry URL (server source; required, §6.1).
//	PODIUM_HARNESS             Adapter ID (default: none).
//	PODIUM_CACHE_DIR           Content-addressed cache root.
//	PODIUM_MATERIALIZE_ROOT    Materialization destination.
//	PODIUM_SESSION_TOKEN       Injected JWT (§6.3.2).
//	PODIUM_SESSION_TOKEN_FILE  File path holding the JWT.
//	PODIUM_HOST_PYTHON         Host Python version, e.g. 3.11.4 (§4.4.1).
//	PODIUM_HOST_NODE           Host Node version (§4.4.1).
//	PODIUM_HOST_PACKAGES       CSV of installed system packages (§4.4.1).
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	oteltrace "go.opentelemetry.io/otel/trace"

	"github.com/lennylabs/podium/internal/buildinfo"
	"github.com/lennylabs/podium/internal/revmark"
	"github.com/lennylabs/podium/pkg/adapter"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/clientfloor"
	"github.com/lennylabs/podium/pkg/hook"
	"github.com/lennylabs/podium/pkg/identity"
	"github.com/lennylabs/podium/pkg/layer/layerid"
	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/materialize"
	"github.com/lennylabs/podium/pkg/metrics"
	"github.com/lennylabs/podium/pkg/overlay"
	"github.com/lennylabs/podium/pkg/registry/filesystem"
	"github.com/lennylabs/podium/pkg/sign"
	synccfg "github.com/lennylabs/podium/pkg/sync"
	"github.com/lennylabs/podium/pkg/tracing"
	"github.com/lennylabs/podium/pkg/version"
)

// protocolVersion is the maximum MCP wire-protocol version this binary
// speaks; supportedSince is the oldest version it still accepts. initialize
// negotiates within [supportedSince, protocolVersion] per §6.9 "MCP protocol
// version mismatch": it agrees on the lower of the host's request and this
// maximum, and returns mcp.unsupported_version when the host's request is
// older than supportedSince.
const (
	protocolVersion = "2024-11-05"
	supportedSince  = "2024-11-01"
)

// negotiateProtocol implements the §6.9 "MCP protocol version mismatch" row:
// negotiate down to the host's max supported version. The host advertises its
// maximum in the initialize protocolVersion field; the agreed version is the
// lower of that request and this binary's protocolVersion, so a host that
// tops out below this binary's max gets its own version echoed back rather
// than a version it cannot speak. A request older than supportedSince has no
// compatible version (ok=false), and the caller emits mcp.unsupported_version.
// An empty request (the host omitted the field) falls back to this binary's
// maximum. Comparison is lexical, which matches the chronological order of the
// YYYY-MM-DD MCP version scheme.
func negotiateProtocol(requested string) (agreed string, ok bool) {
	if requested == "" {
		return protocolVersion, true
	}
	if requested < supportedSince {
		return "", false
	}
	if requested < protocolVersion {
		return requested, true
	}
	return protocolVersion, true
}

// clientVersionRefusal implements the §6.9 "Binary version mismatch with
// host caller" row. It reports whether a host reporting clientVersion in its
// initialize clientInfo must be refused against the configured floor
// (config.minClientVersion), returning the mcp.client_too_old §6.10 message
// to emit. The check is opt-in: with no floor configured it never refuses,
// because host version strings are not portably comparable across MCP
// runtimes. A floor that is itself unparsable, or a host version that is
// absent or unparsable, also does not refuse: the binary cannot establish a
// mismatch, so it errs toward serving rather than locking the host out.
func (s *mcpServer) clientVersionRefusal(clientVersion string) (message string, refuse bool) {
	floor := s.cfg.minClientVersion
	if floor == "" || clientVersion == "" {
		return "", false
	}
	atLeast, err := version.AtLeast(clientVersion, floor)
	if err != nil {
		return "", false
	}
	if atLeast {
		return "", false
	}
	return "mcp.client_too_old: host caller version " + clientVersion +
		" is below the minimum " + floor + " this binary serves; update the host", true
}

// main exits with run's status. os.Exit skips deferred calls, so every
// deferred flush lives in run and completes before main exits.
func main() {
	os.Exit(run())
}

// run is the bridge's body. It returns 2 for a configuration error, 1 when
// serve fails, and 0 when the serve loop ends on stdin EOF or after the
// first SIGINT or SIGTERM. Every return runs the deferred audit Shutdown,
// which flushes the local stream within the §8.3 budget and seals it, and
// the tracing shutdown.
//
// Spec: §6.8, §8.3
func run() int {
	// §4.7.11 Test seam: a release build refuses the hidden test flags,
	// and a podiumtest build applies them to the system paths.
	paths := productionPaths()
	if err := applyTestSeam(os.Args[1:], &paths); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	cfg, err := loadConfig(paths)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	// §13.8 OpenTelemetry: install the W3C propagator and, when PODIUM_TRACING
	// (or an OTLP endpoint) is configured, the trace exporter. Off by default;
	// the propagator is installed regardless so the bridge injects trace
	// context on its registry calls.
	shutdownTracing, terr := tracing.Init(context.Background(), "podium-mcp")
	if terr != nil {
		fmt.Fprintln(os.Stderr, terr)
		return 2
	}
	defer func() { _ = shutdownTracing(context.Background()) }()
	srv, err := newServer(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	defer srv.auditStream.Shutdown()
	// §4.7.11: refresh the public-good roots the policy verifies under for
	// the life of the process.
	refreshCtx, stopRefresh := context.WithCancel(context.Background())
	defer stopRefresh()
	srv.startAttestationRefresh(refreshCtx)
	// §6.8: SIGINT and SIGTERM end the bridge the way stdin EOF does. The
	// channel holds one signal and run never stops the registration, so a
	// later signal is held or dropped and cannot cut the flush short.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	served := make(chan error, 1)
	go func() { served <- srv.serve(os.Stdin, os.Stdout) }()
	select {
	case err := <-served:
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case <-sigs:
		srv.stopDispatch()
		return 0
	}
}

// stopDispatch makes the serve loop return at its next frame read without
// dispatching that frame. A tool call already dispatching is not waited for.
//
// Spec: §6.8
func (s *mcpServer) stopDispatch() {
	s.stopping.Store(true)
}

// config captures every PODIUM_ env var the bridge consults.
type config struct {
	registry  string
	harness   string
	cacheDir  string
	cacheMode string
	// resolutionTTL bounds how long a cached bare `latest`, bare pin, or
	// layer-qualified `latest` or range resolution is revalidated with a
	// HEAD; an expired one is resolved again with a conditional GET that
	// carries the stored entity tag (§6.5 "30 seconds by default").
	// A layer-qualified exact version or content hash is immutable and
	// ignores it, and the offline modes serve a present entry whatever its
	// age. Sourced from PODIUM_CACHE_RESOLUTION_TTL_SECONDS; 0 disables
	// expiry.
	resolutionTTL    time.Duration
	materializeRoot  string
	sessionToken     string
	sessionTokenFile string
	overlayPath      string
	// §9.1 LocalSearchProvider: optional semantic backing for the
	// workspace-overlay index. Both must name a backend (not "" / "none")
	// to activate; otherwise the overlay stays BM25-only. Selected by the
	// same env vars as the registry-side path.
	localVectorBackend     string
	localEmbeddingProvider string
	auditSink              string
	// auditSinkSet records whether PODIUM_AUDIT_SINK (or its flag /
	// config-file equivalent) was provided at all, so an explicit empty
	// value selects the §6.2 default (~/.podium/audit.log) while an
	// absent value leaves local auditing off (registry audit only).
	auditSinkSet bool
	// piiRedaction is the §8.2 query-text scrub toggle for the local audit
	// sink. Tri-state: nil (absent) means default-on, an explicit false
	// disables scrubbing. Sourced from PODIUM_PII_REDACTION.
	piiRedaction  *bool
	tenantID      string
	oauthAudience string
	// §6.2 / §6.3 identity provider selection and the oauth-device-code
	// options. identityProvider defaults to "oauth-device-code". The
	// device-code flow runs only when oauthAuthEndpoint is configured;
	// otherwise the bridge sends a cached or injected token, or no
	// credential, so a bridge pointed at an anonymous registry still works.
	identityProvider  string
	oauthAuthEndpoint string
	oauthTokenURL     string
	oauthClientID     string
	oauthScopes       string
	tokenKeychainName string
	verifyPolicy      sign.VerificationPolicy
	signatureProvider string
	// requireLayerVerificationValue is the §4.7.10 layer verification
	// setting as the flag, the configuration file, or
	// PODIUM_REQUIRE_LAYER_VERIFICATION gave it, empty when none did;
	// loadConfig resolves it into requireLayerVerification.
	requireLayerVerificationValue string
	// requireLayerVerification makes every load refuse a version 2 delivery
	// record, as a load that names a layer does (§4.7.10).
	requireLayerVerification bool
	// verifier is the §4.7.9 verification material, resolved once by
	// loadConfig through resolveVerifier. It is nil exactly when verifyPolicy
	// is never, where sign.EnforceVerification never touches the provider;
	// under any other policy loadConfig refuses to start rather than leave it
	// unset.
	verifier sign.Provider
	// §4.4.1 sandbox enforcement.
	enforceSandbox bool
	hostSandboxes  []string
	// ignoreSandbox is the §4.4.1 escape hatch: when true, a
	// non-unrestricted profile is materialized even on a host
	// that doesn't list it. The override is loud — surfaces in
	// the audit log and on stderr.
	ignoreSandbox bool
	// §4.4.1 runtime_requirements enforcement. The host advertises
	// what it can run so an artifact declaring runtime_requirements
	// the host cannot satisfy is refused at load time with
	// materialize.runtime_unavailable.
	hostPython   string
	hostNode     string
	hostPackages []string
	// enforceRuntime forces the runtime gate active even when the
	// host advertises no capability (fail-closed: any artifact with
	// runtime_requirements is refused). When false, the gate is
	// active only once the host advertises at least one capability.
	enforceRuntime bool
	// ignoreRuntime is the §4.4.1 escape hatch mirroring
	// ignoreSandbox: bypass the runtime gate with a loud warning.
	ignoreRuntime bool
	// metricsAddr is the §13.8 opt-in Prometheus listener bind address. The
	// bridge is a stdio process with no HTTP server of its own, so metrics are
	// off unless an operator names an address (PODIUM_MCP_METRICS_ADDR or
	// --metrics-addr), e.g. 127.0.0.1:9090. Empty disables the listener and the
	// per-call / cache recording.
	metricsAddr string
	// minClientVersion is the §6.9 "Binary version mismatch with host caller"
	// floor: the lowest host (MCP client) version this binary serves. The host
	// reports its version in the initialize clientInfo.version field; a request
	// below this floor is refused with mcp.client_too_old so the host can prompt
	// an update. Empty (the default) disables the check, since host version
	// strings are not portably comparable across runtimes; a distributor that
	// pairs a specific host with the binary sets the floor. Sourced from
	// PODIUM_MIN_CLIENT_VERSION or the min-client-version flag / config key.
	minClientVersion string
	// attestationPolicy and attestationPolicyFile are the
	// --attestation-policy and --attestation-policy-file flags or their
	// configuration-file keys: a default mode and a policy file of the
	// §4.7.11 consumer trust policy, read as a repository source.
	attestationPolicy     string
	attestationPolicyFile string
	// attestation is the resolved §4.7.11 consumer trust policy of every
	// source, built by loadConfig.
	attestation *consumerAttestation
	// lockStaleAfter is PODIUM_LOCK_STALE_AFTER, the staleness limit of
	// the lock of the output record (§6.6.2 Locking).
	lockStaleAfter time.Duration
}

// loadConfig reads the configuration of the bridge. paths locates the user
// sources of the §4.7.11 consumer trust policy: the account home, under
// which ~/.podium/sync.yaml and its defaults.registry are read, and the
// machine file.
func loadConfig(paths systemPaths) (*config, error) {
	// §6.3.2 PODIUM_SESSION_TOKEN_ENV: hosts can name an env var
	// holding the JWT instead of putting the secret directly in
	// PODIUM_SESSION_TOKEN; the named var's value is read here.
	tokenSource := envDefault("PODIUM_SESSION_TOKEN_ENV", "PODIUM_SESSION_TOKEN")
	c := &config{
		registry: os.Getenv("PODIUM_REGISTRY"),
		harness:  envDefault("PODIUM_HARNESS", "none"),
		cacheDir: os.Getenv("PODIUM_CACHE_DIR"),
		// §6.5: always-revalidate (default) | offline-first | offline-only.
		cacheMode: envDefault("PODIUM_CACHE_MODE", "always-revalidate"),
		// §6.5: resolution-cache TTL for `latest`, default 30s.
		resolutionTTL:          parseTTLSeconds(envDefault("PODIUM_CACHE_RESOLUTION_TTL_SECONDS", "30")),
		materializeRoot:        os.Getenv("PODIUM_MATERIALIZE_ROOT"),
		sessionToken:           os.Getenv(tokenSource),
		sessionTokenFile:       os.Getenv("PODIUM_SESSION_TOKEN_FILE"),
		overlayPath:            os.Getenv("PODIUM_OVERLAY_PATH"),
		localVectorBackend:     os.Getenv("PODIUM_VECTOR_BACKEND"),
		localEmbeddingProvider: os.Getenv("PODIUM_EMBEDDING_PROVIDER"),
		tenantID:               os.Getenv("PODIUM_TENANT_ID"),
		oauthAudience:          os.Getenv("PODIUM_OAUTH_AUDIENCE"),
		// §6.2: PODIUM_IDENTITY_PROVIDER defaults to oauth-device-code.
		identityProvider:  envDefault("PODIUM_IDENTITY_PROVIDER", "oauth-device-code"),
		oauthAuthEndpoint: os.Getenv("PODIUM_OAUTH_AUTHORIZATION_ENDPOINT"),
		oauthTokenURL:     os.Getenv("PODIUM_OAUTH_TOKEN_URL"),
		oauthClientID:     envDefault("PODIUM_OAUTH_CLIENT_ID", "podium-cli"),
		oauthScopes:       envDefault("PODIUM_OAUTH_SCOPES", "openid profile email groups"),
		tokenKeychainName: envDefault("PODIUM_TOKEN_KEYCHAIN_NAME", "podium"),
		// §4.7.9 / §6.2: never | always. The default is consumer-side and
		// resolved after sync.yaml is known (env/flag/config, then
		// defaults.verify_signatures across the §7.5.2 scopes, then always);
		// an empty value here means "env did not set it."
		verifyPolicy: sign.VerificationPolicy(os.Getenv("PODIUM_VERIFY_SIGNATURES")),
		// §4.7.10: the flag and the configuration file take precedence
		// over the variable, and an empty value counts as unset.
		requireLayerVerificationValue: os.Getenv(synccfg.RequireLayerVerificationEnv),
		// §6.2: the registry-managed key is the default provider, so a
		// standalone consumer verifies against the key file its registry
		// generated with no configuration.
		signatureProvider: envDefault("PODIUM_SIGNATURE_PROVIDER", "registry-managed"),
		// §4.4.1 sandbox enforcement.
		enforceSandbox: os.Getenv("PODIUM_ENFORCE_SANDBOX_PROFILE") == "true",
		hostSandboxes:  splitCSV(envDefault("PODIUM_HOST_SANDBOXES", "unrestricted")),
		ignoreSandbox:  os.Getenv("PODIUM_IGNORE_SANDBOX") == "true",
		// §4.4.1 runtime_requirements enforcement.
		hostPython:     os.Getenv("PODIUM_HOST_PYTHON"),
		hostNode:       os.Getenv("PODIUM_HOST_NODE"),
		hostPackages:   splitCSV(os.Getenv("PODIUM_HOST_PACKAGES")),
		enforceRuntime: os.Getenv("PODIUM_ENFORCE_RUNTIME_REQUIREMENTS") == "true",
		ignoreRuntime:  os.Getenv("PODIUM_IGNORE_RUNTIME_REQUIREMENTS") == "true",
		// §13.8 opt-in Prometheus listener for the bridge.
		metricsAddr: os.Getenv("PODIUM_MCP_METRICS_ADDR"),
		// §6.9 host (MCP client) version floor; empty disables the check.
		minClientVersion: os.Getenv("PODIUM_MIN_CLIENT_VERSION"),
	}
	// §6.2 PODIUM_AUDIT_SINK: distinguish unset (registry audit only) from
	// set-but-empty (use the default ~/.podium/audit.log). os.Getenv cannot
	// tell the two apart, so use LookupEnv.
	if v, ok := os.LookupEnv("PODIUM_AUDIT_SINK"); ok {
		c.auditSink, c.auditSinkSet = v, true
	}
	// §8.2 query-text scrub: default-on for the local audit sink, disabled
	// only with PODIUM_PII_REDACTION=false.
	if v, ok := os.LookupEnv("PODIUM_PII_REDACTION"); ok {
		b := !piiDisabledValue(v)
		c.piiRedaction = &b
	}
	// §6.1 / §6.2: the host may configure the bridge via env vars,
	// command-line flags, or a config file. Flags and config-file values
	// overlay the env-derived defaults above (flag > config file > env).
	if err := applyFlagsAndConfig(c, os.Args[1:]); err != nil {
		return nil, err
	}
	// §4.7.11 User home: ~/.podium/sync.yaml is the file under the home the
	// account database records, never under HOME, which a project
	// configuration can set for the bridge. A failed lookup reads no user
	// file and is reported by the attestation policy below.
	home, homeErr := paths.accountHome()
	if homeErr != nil {
		home = ""
	}
	cwd, _ := os.Getwd()
	// §6.2 / §7.5.2: when no registry is configured, fall back to
	// sync.yaml's defaults.registry (workspace overlay first, then the
	// home-global ~/.podium/sync.yaml the standalone recipe bootstraps).
	if c.registry == "" {
		c.registry = registryFromSyncYAML(cwd, home)
	}
	if c.registry == "" {
		// §6.10 / §7.5.2 / §13.10: the registry is unset across env, flags, and
		// every sync.yaml scope. Surface the canonical config.no_registry code
		// and point the user at `podium init`, matching pkg/sync ErrNoRegistry,
		// rather than a bare "required" message.
		return nil, fmt.Errorf("config.no_registry: no registry configured; set PODIUM_REGISTRY, pass --registry, or run `podium init` to write defaults.registry to .podium/sync.yaml")
	}
	// §6.1 / §7.5.2: the MCP server speaks HTTP and requires a server-source
	// registry. Under the §7.5.2 dispatch rule only an http:// or https://
	// prefix names a server; every other value (a bare path, a file:// URI)
	// is a filesystem source that only `podium sync` supports. Refuse to
	// start with a clear message rather than passing startup and failing
	// opaquely on the first tool call with an HTTP-client scheme error.
	if !synccfg.IsServerSource(c.registry) {
		return nil, fmt.Errorf("config.filesystem_registry_unsupported: PODIUM_REGISTRY %q is a filesystem-source registry; the MCP server speaks HTTP and requires a server source (http:// or https://). Use `podium sync` to consume a filesystem registry", c.registry)
	}
	// §4.7.9 / §6.2 / §7.5.2: resolve the consumer-side signature policy.
	// An explicit env/flag/config value (already applied above) wins and is
	// validated; otherwise defaults.verify_signatures from the §7.5.2 file
	// scopes applies; otherwise always. An unknown value refuses to start so
	// a typo cannot silently disable signature enforcement.
	// Spec: §4.7.10 (Layer verification setting) — an invalid value from
	// any source refuses the start, as an invalid signature policy does.
	requireV3, lerr := synccfg.ResolveLayerVerification(c.requireLayerVerificationValue, cwd, home)
	if lerr != nil {
		return nil, lerr
	}
	c.requireLayerVerification = requireV3
	if err := resolveVerifyPolicy(c, cwd, home); err != nil {
		return nil, err
	}
	if c.cacheDir == "" {
		home, err := os.UserHomeDir()
		if err == nil {
			c.cacheDir = filepath.Join(home, ".podium", "cache")
		} else {
			// §6.2 default is ~/.podium/cache/. When the home directory
			// cannot be resolved the cache stays disabled; say so loudly
			// instead of degrading silently (§6.5 notes ephemeral-home
			// hosts should point PODIUM_CACHE_DIR at a volume).
			fmt.Fprintf(os.Stderr, "WARN: PODIUM_CACHE_DIR unset and home directory unresolved (%v); content cache disabled — set PODIUM_CACHE_DIR to enable it\n", err)
		}
	}
	switch c.cacheMode {
	case "always-revalidate", "offline-first", "offline-only":
		// known modes
	default:
		return nil, fmt.Errorf("PODIUM_CACHE_MODE must be always-revalidate | offline-first | offline-only, got %q", c.cacheMode)
	}
	// §6.2: PODIUM_IDENTITY_PROVIDER selects a built-in provider. Reject an
	// unrecognized value at startup rather than silently treating it as the
	// injected-session-token path.
	switch c.identityProvider {
	case "oauth-device-code", "injected-session-token":
		// known providers
	default:
		return nil, fmt.Errorf("PODIUM_IDENTITY_PROVIDER must be oauth-device-code | injected-session-token, got %q", c.identityProvider)
	}
	// spec: §6.9 "Unknown PODIUM_HARNESS value" — refuse to start and list
	// the available adapter values, rather than detecting an unknown harness
	// lazily on the first load_artifact materialization. adapter.Registry.Get
	// already enumerates the registered IDs in its error (config.unknown_harness).
	if _, err := adapter.DefaultRegistry().Get(c.harness); err != nil {
		return nil, err
	}
	// spec: §6.7 "Versioning" — a profile or harness combination that needs a
	// newer adapter behavior pins a minimum binary version via
	// min_server_version in sync.yaml; an older binary refuses to start rather
	// than materializing with stale adapter behavior.
	if err := checkServerVersionFromSyncYAML(buildinfo.Version, cwd, home); err != nil {
		return nil, err
	}
	// Spec: §6.6.2 (Locking) — PODIUM_LOCK_STALE_AFTER is checked at the
	// start, whatever the policy.
	staleAfter, serr := materialize.ReadLockStaleAfter(os.Getenv)
	if serr != nil {
		return nil, serr
	}
	c.lockStaleAfter = staleAfter
	// §4.7.11: the consumer trust policy of every source, loaded once at
	// the start. A source that cannot be loaded refuses the start.
	att, err := loadConsumerAttestation(attestationInputs{
		getenv: os.Getenv, flagMode: c.attestationPolicy, flagFile: c.attestationPolicyFile,
		paths: paths, home: home, homeErr: homeErr, cwd: cwd, now: time.Now(),
		stderr: func(format string, args ...any) { fmt.Fprintf(os.Stderr, format, args...) },
	})
	if err != nil {
		return nil, err
	}
	c.attestation = att
	// §4.7.9 / §6.9: resolve the verification material once, after every
	// other validation, so an earlier refusal (config.no_registry and the
	// rest) keeps its own code on a bridge that also has no material.
	verifier, err := resolveVerifier(c.verifyPolicy, c.signatureProvider)
	if err != nil {
		return nil, err
	}
	c.verifier = verifier
	return c, nil
}

// resolveVerifyPolicy resolves c.verifyPolicy through sync.ResolveVerifyPolicy
// from the working directory and the home directory, and prints the
// stale-never warning it returns as one WARN line on stderr: the standalone
// bootstrap of an earlier release wrote defaults.verify_signatures: never into
// ~/.podium/sync.yaml, and that line disables verification on every registry
// the machine later points at. An unresolvable working or home directory
// reads as empty, which skips the scopes that depend on it.
//
// Spec: §4.7.9, §6.2, §7.5.2.
func resolveVerifyPolicy(c *config, cwd, home string) error {
	policy, _, warning, err := synccfg.ResolveVerifyPolicy(string(c.verifyPolicy), cwd, home)
	if err != nil {
		return err
	}
	if warning != "" {
		fmt.Fprintf(os.Stderr, "WARN: %s\n", warning)
	}
	c.verifyPolicy = policy
	return nil
}

func envDefault(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// envFirst returns the value of the first set, non-empty env var among keys,
// or "" when none is set. It mirrors the registry bootstrap's envFirst so the
// overlay vector backend reads the same fallback chains (for example
// PODIUM_PGVECTOR_DSN then PODIUM_POSTGRES_DSN).
func envFirst(keys ...string) string {
	for _, k := range keys {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return ""
}

// parseTTLSeconds converts a §6.5 resolution-cache TTL expressed in seconds to
// a Duration. A non-numeric or negative value falls back to the 30s default; a
// value of 0 disables expiry.
func parseTTLSeconds(s string) time.Duration {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 0 {
		return 30 * time.Second
	}
	return time.Duration(n) * time.Second
}

// mcpServer holds the wiring for one bridge process.
type mcpServer struct {
	cfg         *config
	http        *http.Client
	cache       *contentCache
	resolutions *resolutionCache
	adapters    *adapter.Registry
	overlay     []filesystem.ArtifactRecord
	// overlayDomains is the §6.4 workspace-overlay DOMAIN.md set merged
	// across the overlay's layers, keyed by canonical domain path. The
	// load_domain merge composes it onto the registry result client-side
	// (§4.5.4). Swapped together with overlay by the
	// watcher and the roots/list reply.
	overlayDomains map[string]*manifest.Domain
	// overlayMu guards overlay, overlayDomains, and cfg.overlayPath. The
	// §6.4 overlay watcher (a separate goroutine, startOverlayWatch)
	// re-resolves the overlay records and swaps them on a filesystem
	// change, while request handlers read them on the serve goroutine; the
	// roots/list reply also writes them. All access goes through the
	// guarded accessors below.
	overlayMu sync.RWMutex
	// localSem is the §9.1 LocalSearchProvider semantic index over the
	// overlay. Nil when no overlay vector backend is configured, in which
	// case the overlay search stays BM25-only.
	localSem *localSemanticIndex
	// sessionID is generated once per bridge process (one agent session)
	// and threaded through every meta-tool call to the registry so the
	// session correlates across calls. It backs the sessionCorrelation
	// capability the bridge advertises (§5): the registry uses it for
	// `latest`-resolution consistency (§4.7.6) and as the learn-from-usage
	// correlation key (§3.3). A host that supplies its own session_id
	// argument overrides it per call.
	sessionID string
	// lastSuccess holds the Unix-nanosecond timestamp of the last
	// successful registry call, surfaced by the §13.9 health tool. Zero
	// means no successful call has happened yet.
	lastSuccess atomic.Int64
	// tokens persists oauth-device-code access tokens (§6.3): the OS
	// keychain in production, an in-memory store in tests. Consulted only
	// in oauth-device-code mode with an IdP configured.
	tokens identity.TokenStore
	// out is the JSON-RPC output encoder, shared by tool responses and
	// server-initiated messages (MCP elicitation for the device-code
	// flow, §6.3). outMu serializes writes since elicitation can be
	// emitted from a tool-call goroutine while a response is encoded.
	out      *json.Encoder
	outMu    sync.Mutex
	serverID atomic.Int64
	// §6.4 step 2 workspace-overlay resolution via MCP roots. When no
	// PODIUM_OVERLAY_PATH is set and the host advertised the roots
	// capability at initialize, the bridge asks the host for its
	// workspace roots (roots/list) and defaults the overlay to
	// <workspace>/.podium/overlay/ when that directory exists. The serve
	// loop is single-threaded, so these need no extra synchronization.
	hostSupportsRoots bool
	rootsRequested    bool
	// hostName and hostVersion are the MCP host's initialize clientInfo,
	// reported as the §7.2.2 host and host_version members. They are set
	// only after the handshake succeeds, so a refused initialize leaves
	// them empty. The single-threaded serve loop needs no lock for them.
	hostName    string
	hostVersion string
	// audit is the optional §6.2/§8.3 local audit sink (PODIUM_AUDIT_SINK),
	// the §9.1 LocalAuditSink seam. Nil when the var is unset, in which case
	// auditing is left to the registry. When set, meta-tool calls append a
	// local audit event.
	audit audit.LocalAuditSink
	// auditStream is the same local stream as audit, kept for the Shutdown
	// run defers. Nil when PODIUM_AUDIT_SINK is unset.
	auditStream *audit.Stream
	// stopping is set by stopDispatch when run receives SIGINT or SIGTERM,
	// and never cleared. serve reads it after each frame read and returns
	// without dispatching once it is set.
	stopping atomic.Bool
	// scrubber applies the §8.2 default-on query-text PII scrub before a
	// search event is written to the local audit sink. Nil when an operator
	// disabled scrubbing via PODIUM_PII_REDACTION=false.
	scrubber *audit.PIIScrubber
	// hooks is the §6.6 step 4 MaterializationHook chain, run over the
	// adapter output before the atomic write on every materialization path.
	// Empty by default (step 4 is a no-op when no hooks are configured); the
	// boot-time loading of configured hook plugins is the wire-serializable
	// SPI work is tracked separately. Tests inject hooks directly.
	hooks []hook.Hook
	// metrics is the §13.8 bridge metric set, non-nil only when an operator
	// configured the opt-in listener (PODIUM_MCP_METRICS_ADDR). When nil the
	// per-call and resolution-cache recording sites no-op.
	metrics *metrics.MCPRegistry
	// activeCtx carries the §13.8 trace context of the in-flight meta-tool call
	// so the outbound registry request and the local adapter-translation and
	// materialization spans attach to the call's root span. The serve loop
	// dispatches one call at a time (§6.8 host-owned lifecycle, single-threaded
	// stdio loop), so a single field needs no synchronization; it is set around
	// dispatchTool and is nil otherwise. reqCtx reads it with a Background
	// fallback for the off-call paths (resource reads).
	activeCtx context.Context
	// deviceFlowWait replaces deviceFlowMaxWait when it is positive, so a
	// test reaches the poll deadline without waiting ten minutes.
	deviceFlowWait time.Duration
	// callCred memoizes the credential failure of the request handle serves,
	// so the request reaches the identity provider at most once for a
	// failure. It is nil outside a request.
	callCred atomic.Pointer[credentialMemo]
	// callTraceID is the §8.1 trace ID callTool generated for the in-flight
	// call when its span has no span context, and "" otherwise. It is set and
	// restored with activeCtx under the same single-call invariant.
	callTraceID string
	// checker runs the §4.7.11 request binding and attestation check on
	// every registry-served record.
	checker *attest.Checker
	// overlaySkipped holds the IDs whose workspace overlay package the
	// §4.7.11 policy did not apply. overlayMu guards it with overlay.
	overlaySkipped map[string]bool
}

// reqCtx returns the in-flight call's trace context, or context.Background()
// when no meta-tool call is active. Outbound registry requests build on it so
// the otelhttp transport injects W3C trace context and parents the round-trip
// span under the call's root span.
func (s *mcpServer) reqCtx() context.Context {
	if s.activeCtx != nil {
		return s.activeCtx
	}
	return context.Background()
}

// traceID returns the 32-hex W3C trace id of the in-flight meta-tool
// call, or "" outside a call. With tracing off the id is callTraceID, which
// newRegistryRequest sends in X-Podium-Trace-Id. The registry derives its audit stream's trace id from the same span via the
// W3C `traceparent` header the otelhttp transport injects on the outbound
// call (pkg/registry/server/audit_context.go traceIDFromRequest), so
// stamping this id on the local audit event makes the registry and MCP
// local streams share one trace id per call, as §8.1 requires.
func (s *mcpServer) traceID() string {
	sc := oteltrace.SpanContextFromContext(s.reqCtx())
	if !sc.HasTraceID() {
		return s.callTraceID
	}
	return sc.TraceID().String()
}

// recordSuccess stamps the time of a successful registry call for the
// §13.9 health tool's last-successful-call field.
func (s *mcpServer) recordSuccess(t time.Time) {
	s.lastSuccess.Store(t.UnixNano())
}

// lastSuccessTime returns the last successful registry call time and
// whether one has occurred.
func (s *mcpServer) lastSuccessTime() (time.Time, bool) {
	n := s.lastSuccess.Load()
	if n == 0 {
		return time.Time{}, false
	}
	return time.Unix(0, n), true
}

func newServer(cfg *config) (*mcpServer, error) {
	cache, err := newContentCache(cfg.cacheDir)
	if err != nil {
		return nil, err
	}
	srv := &mcpServer{
		cfg: cfg,
		// §13.8: wrap the transport so every registry call injects W3C trace
		// context and opens a "registry round-trip" client span under the
		// active meta-tool root span. With tracing off the global no-op tracer
		// makes this a passthrough.
		http:        &http.Client{Transport: otelhttp.NewTransport(http.DefaultTransport)},
		cache:       cache,
		resolutions: newResolutionCache(cfg.cacheDir),
		adapters:    adapter.DefaultRegistry(),
		sessionID:   newSessionID(),
		// §6.3: oauth-device-code tokens cache in the OS keychain, keyed by
		// registry URL (matching `podium login`).
		tokens: identity.KeychainStore{Service: cfg.tokenKeychainName},
	}
	srv.checker = srv.newAttestationChecker()
	// §6.5: every resolution is recorded and looked up under the registry and
	// identity of the call, so a cache directory shared across identities or
	// registries never answers one from another's resolution.
	srv.resolutions.scope, srv.resolutions.scopeOf = srv.lookupScope, srv.scopeForCredential
	srv.resolutions.markScopeOf = srv.markScopeForCredential
	// §13.8 opt-in metrics: build the bridge metric set and wire the
	// resolution-cache hit/miss observer only when a listener address is
	// configured, so the default stdio bridge takes no recording overhead.
	if cfg.metricsAddr != "" {
		srv.metrics = metrics.NewMCP()
		srv.resolutions.observe = srv.metrics.ObserveCache
	}
	// §6.4 workspace overlay: load the initial records. The §6.4.1 watcher
	// (started in serve) re-resolves and swaps them on every filesystem
	// change so an edit, add, or remove is reflected without a restart.
	if cfg.overlayPath != "" {
		records, domains, err := resolveOverlayAll(cfg.overlayPath)
		if err == nil {
			srv.setOverlay(records, domains)
		} else {
			// spec: §6.9 "Workspace overlay path missing" — skip the
			// overlay but warn once, identifying the path, so a
			// developer whose drafts are invisible gets a diagnostic
			// rather than silence. The bridge still starts.
			fmt.Fprintf(os.Stderr, "WARN: workspace overlay path %q unavailable (%v); overlay disabled\n", cfg.overlayPath, err)
		}
	}
	// §9.1 LocalSearchProvider: wire the optional overlay semantic index.
	// A construction error (missing API key, unknown backend) disables the
	// semantic stream with a warning; the overlay stays BM25-searchable.
	if sem, err := buildLocalSemantic(cfg); err != nil {
		fmt.Fprintf(os.Stderr, "WARN: overlay semantic search disabled: %v\n", err)
	} else {
		srv.localSem = sem
	}
	// §6.2 PODIUM_AUDIT_SINK: when configured, append meta-tool calls to a
	// local audit stream in addition to the registry's audit stream. The
	// observer is a nil interface unless the metric set exists, because a
	// typed-nil *metrics.MCPRegistry would panic on the stream's first count.
	var obs audit.Observer
	if srv.metrics != nil {
		obs = srv.metrics
	}
	stream, err := newAuditSink(cfg, obs)
	if err != nil {
		return nil, err
	}
	srv.auditStream = stream
	srv.audit = audit.AsSink(stream)
	// §8.2 query-text scrub: default-on; a nil scrubber means an operator
	// disabled it with PODIUM_PII_REDACTION=false.
	if cfg.piiRedaction == nil || *cfg.piiRedaction {
		srv.scrubber = audit.NewPIIScrubber()
	}
	return srv, nil
}

// piiDisabledValue reports whether an env value turns the §8.2 query-text
// scrub off. Any other value leaves it on (default-on).
func piiDisabledValue(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "false", "0", "no", "off":
		return true
	}
	return false
}

// newAuditSink opens the §6.2 local audit stream over the PODIUM_AUDIT_SINK
// destination list. An unset variable leaves auditing to the registry and
// returns a nil stream without reading the transport and queue variables.
// A value of "default" or an explicit empty value names ~/.podium/audit.log.
// Every error carries config.audit_sink_unavailable and wraps
// audit.ErrConfig, and the text after the code names the variable at fault.
//
// spec: §6.2 — "When set without a value (or set to `default`), uses
// ~/.podium/audit.log".
//
// Spec: §6.2, §8.3, §13.12
func newAuditSink(cfg *config, obs audit.Observer) (*audit.Stream, error) {
	if !cfg.auditSinkSet {
		return nil, nil
	}
	queueMax, err := audit.ParseQueueMaxBytes(os.Getenv("PODIUM_AUDIT_QUEUE_MAX_BYTES"))
	if err != nil {
		return nil, fmt.Errorf("config.audit_sink_unavailable: %w", err)
	}
	stream, err := audit.Open(context.Background(), cfg.auditSink, audit.OpenOptions{
		Local:         true,
		Service:       "podium-mcp",
		HeadersFile:   os.Getenv("PODIUM_AUDIT_HEADERS_FILE"),
		CAFile:        os.Getenv("PODIUM_AUDIT_TLS_CA_FILE"),
		CertFile:      os.Getenv("PODIUM_AUDIT_TLS_CERT_FILE"),
		KeyFile:       os.Getenv("PODIUM_AUDIT_TLS_KEY_FILE"),
		QueueMaxBytes: queueMax,
		Observer:      obs,
	})
	if err != nil {
		return nil, fmt.Errorf("config.audit_sink_unavailable: %w", err)
	}
	return stream, nil
}

// client returns the §7.2.2 client identification podium-mcp reports for a
// call that resolves to harness: the X-Podium-Client header value on the
// registry request and the §8.1 caller.client on the local audit event.
//
// Spec: §7.2.2
func (s *mcpServer) client(harness string) *audit.CallerClient {
	return audit.NormalizeClient(audit.CallerClient{
		Name:        audit.ClientNameMCP,
		Version:     buildinfo.Version,
		Host:        s.hostName,
		HostVersion: s.hostVersion,
		Harness:     harness,
	})
}

// callHarness returns the harness a registry request for path reports in
// its §7.2.2 harness member. Only load_artifact takes a per-call harness
// argument (§6.7); every other meta-tool reports the deployment default.
//
// Spec: §7.2.2, §6.7
func (s *mcpServer) callHarness(path string, args map[string]any) string {
	if path == "/v1/load_artifact" {
		return harnessFromArgs(s.cfg.harness, args)
	}
	return s.cfg.harness
}

// auditMeta appends a local audit event for a meta-tool call when a sink
// is configured (§6.2). It is a no-op when auditing is registry-only.
// Failures are swallowed: a local-audit write must not break a tool call,
// and the registry audit stream remains the authoritative record. The
// in-flight call's trace id (§8.1) is stamped so the local event shares
// the registry stream's trace id, and caller.client records the value the
// call's registry request carries for harness.
func (s *mcpServer) auditMeta(t audit.EventType, target, harness string) {
	if s.audit == nil {
		return
	}
	_ = s.audit.Append(context.Background(), audit.Event{
		Type:         t,
		Caller:       s.sessionID,
		CallerClient: s.client(harness),
		Target:       target,
		TraceID:      s.traceID(),
	})
}

// auditLoadArtifact appends the local artifact.loaded event, applying the
// §8.2 manifest-declared redaction directives before the event reaches the
// sink. The artifact's audit_redact directive names sensitive frontmatter
// fields (for example bank_account or ssn); auditLoadArtifact surfaces
// those field values into the event context and masks them to [redacted],
// the same directive the registry honors on its own stream. With no
// audit_redact directive the event carries an empty context. The in-flight
// trace id (§8.1) is stamped for cross-stream correlation, and
// caller.client records the value podium-mcp builds for the load's harness,
// including on a load that sends no registry request.
func (s *mcpServer) auditLoadArtifact(id, frontmatter, harness string) {
	if s.audit == nil {
		return
	}
	ev := audit.Event{
		Type:         audit.EventArtifactLoaded,
		Caller:       s.sessionID,
		CallerClient: s.client(harness),
		Target:       id,
		TraceID:      s.traceID(),
	}
	// §8.2 manifest-declared redaction: pull the author-named sensitive
	// fields into the context so the directive has a concrete target, then
	// mask them. RedactFields lower-cases keys for matching, so the value
	// reaches the sink only as [redacted].
	if redactKeys := manifestRedactKeys(frontmatter); len(redactKeys) > 0 {
		ev.Context = map[string]string{}
		for k, v := range manifest.FrontmatterFields([]byte(frontmatter), redactKeys) {
			ev.Context[k] = v
		}
		ev.Context = audit.RedactFields(ev.Context, redactKeys)
	}
	_ = s.audit.Append(context.Background(), ev)
}

// manifestRedactKeys returns the audit_redact field names declared in an
// artifact's frontmatter, or nil when the frontmatter is absent, unparsable,
// or declares no directive. It is the value source for the §8.2
// manifest-declared redaction the MCP local sink applies.
func manifestRedactKeys(frontmatter string) []string {
	if frontmatter == "" {
		return nil
	}
	a, err := manifest.ParseArtifact([]byte(frontmatter))
	if err != nil {
		return nil
	}
	return a.AuditRedact
}

// auditSearch appends a local audit event for a search meta-tool call,
// applying the §8.2 default-on query-text scrub to the free-text query
// before it lands in the local sink. A nil sink is a no-op; a nil scrubber
// (operator-disabled) writes the query unredacted. The in-flight trace id
// (§8.1) is stamped so the local event shares the registry stream's id, and
// caller.client records the value the call's registry request carries.
func (s *mcpServer) auditSearch(t audit.EventType, query, harness string) {
	if s.audit == nil {
		return
	}
	ev := audit.Event{
		Type:         t,
		Caller:       s.sessionID,
		CallerClient: s.client(harness),
		TraceID:      s.traceID(),
		Context:      map[string]string{"query": query},
	}
	ev = s.scrubber.ScrubEvent(ev)
	_ = s.audit.Append(context.Background(), ev)
}

// newSessionID returns a random RFC 4122 v4 UUID string. The bridge
// generates one per process (one agent session) and threads it through
// every meta-tool call (§5 "Optional session_id"); the registry uses it
// for `latest`-resolution consistency (§4.7.6) and as the learn-from-usage
// correlation key (§3.3). On the unlikely read failure it returns "" and
// the bridge forwards no session_id rather than aborting.
func newSessionID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // variant 10
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// overlayMatch returns the overlay record whose canonical ID
// matches id, or nil. Used by the load_artifact path to satisfy
// reads from the highest-precedence layer before talking to the
// registry.
func (s *mcpServer) overlayMatch(id string) *filesystem.ArtifactRecord {
	records := s.overlaySnapshot()
	for i := range records {
		if records[i].ID == id {
			return &records[i]
		}
	}
	return nil
}

// overlaySnapshot returns the current overlay records under the read
// lock. The slice is never mutated in place (the watcher replaces it
// wholesale), so callers may read the returned slice without holding the
// lock.
func (s *mcpServer) overlaySnapshot() []filesystem.ArtifactRecord {
	s.overlayMu.RLock()
	defer s.overlayMu.RUnlock()
	return s.overlay
}

// setOverlay swaps in a fresh set of overlay records (artifacts and the
// merged DOMAIN.md set) under the write lock. Called at startup, by the §6.4
// watcher on a filesystem change, and by the roots/list resolution. Both maps
// are replaced wholesale so request handlers always observe a consistent pair.
//
// The §4.7.11 overlay rules apply here, so a package they skip is absent
// from every read of the overlay: a load, a search, and a domain listing.
func (s *mcpServer) setOverlay(records []filesystem.ArtifactRecord, domains map[string]*manifest.Domain) {
	kept, skipped := s.admitOverlay(records)
	s.overlayMu.Lock()
	s.overlay = kept
	s.overlaySkipped = skipped
	s.overlayDomains = domains
	s.overlayMu.Unlock()
}

// overlayDomainsSnapshot returns the current overlay DOMAIN.md set under the
// read lock. The map is never mutated in place (setOverlay replaces it
// wholesale), so callers may read it without holding the lock.
func (s *mcpServer) overlayDomainsSnapshot() map[string]*manifest.Domain {
	s.overlayMu.RLock()
	defer s.overlayMu.RUnlock()
	return s.overlayDomains
}

// resolveOverlayAll resolves both the artifact records and the merged
// DOMAIN.md set at path. The artifact-resolution error (including ErrNoOverlay
// for a missing or unset path) propagates verbatim so the caller's §6.9
// warn-and-disable handling is unchanged. A DOMAIN.md-only ErrNoOverlay (the
// path vanished between the two reads) degrades to an empty domain map rather
// than failing the artifact load.
func resolveOverlayAll(path string) ([]filesystem.ArtifactRecord, map[string]*manifest.Domain, error) {
	// The filesystem overlay reads local files and ignores its context, so
	// a background context stands in for the nil the SPI forbids.
	ctx := context.Background()
	prov := overlay.Filesystem{Path: path}
	records, err := prov.Resolve(ctx)
	if err != nil {
		return nil, nil, err
	}
	domains, derr := prov.ResolveDomains(ctx)
	if derr != nil && !errors.Is(derr, overlay.ErrNoOverlay) {
		return records, nil, derr
	}
	return records, domains, nil
}

// overlayPath returns the currently resolved overlay path under the read
// lock; empty means the layer is disabled.
func (s *mcpServer) overlayPath() string {
	s.overlayMu.RLock()
	defer s.overlayMu.RUnlock()
	return s.cfg.overlayPath
}

// setOverlayPath records the resolved overlay path under the write lock so
// the watcher picks up a path established after startup (roots/list).
func (s *mcpServer) setOverlayPath(path string) {
	s.overlayMu.Lock()
	s.cfg.overlayPath = path
	s.overlayMu.Unlock()
}

// rpcRequest is a JSON-RPC 2.0 request envelope.
type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// rpcResponse is the matching response envelope.
type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	// Data is the §6.10 envelope of a failed resource request (§6.1.1).
	Data any `json:"data,omitempty"`
}

// maxFrameBytes caps the size of a single inbound JSON-RPC line. The §6.8
// process model is a long-lived stdio subprocess, so a single oversized frame
// must fail only that request rather than tearing the process down: when a
// frame exceeds this cap the serve loop emits a structured error response and
// keeps serving. The cap is generous enough for a tools/call whose
// arguments carry large inline data while still bounding memory.
const maxFrameBytes = 16 * 1024 * 1024

func (s *mcpServer) serve(r io.Reader, w io.Writer) error {
	// Read line-delimited frames with a bounded reader. A frame longer than
	// maxFrameBytes is reported (tooLong) and drained rather than buffered in
	// full, so memory stays bounded by the bufio buffer.
	reader := bufio.NewReaderSize(r, 64*1024)
	s.outMu.Lock()
	s.out = json.NewEncoder(w)
	s.outMu.Unlock()
	// §6.3.2.1 token rotation: honor SIGHUP (forced re-read) and a file
	// watch on PODIUM_SESSION_TOKEN_FILE in addition to the per-call fresh
	// read currentToken() already performs. Stops when serve returns.
	stop := s.startTokenWatch()
	defer stop()
	// §6.4 / §6.4.1: watch the resolved overlay path and re-index on
	// change so in-progress overlay edits are visible without restarting
	// the bridge subprocess.
	stopOverlay := s.startOverlayWatch()
	defer stopOverlay()
	// §13.8: opt-in Prometheus listener for the bridge. No-op unless an
	// operator named PODIUM_MCP_METRICS_ADDR; shuts down when serve returns.
	stopMetrics := s.startMetricsListener(s.cfg.metricsAddr)
	defer stopMetrics()
	// §6.8: the loop ends when stdin reaches EOF (the host closing the
	// pipe), or at the first frame read after run receives SIGINT or
	// SIGTERM, which it does not dispatch. A read error other than EOF
	// propagates.
	for {
		line, tooLong, err := readFrame(reader, maxFrameBytes)
		if s.stopping.Load() {
			return nil
		}
		if tooLong {
			// fail only this request, keep serving. The frame's id
			// is unrecoverable, so the error carries a null id per JSON-RPC.
			if sendErr := s.send(rpcResponse{
				JSONRPC: "2.0",
				Error: &rpcError{
					Code:    -32600,
					Message: fmt.Sprintf("invalid request: inbound frame exceeds %d-byte limit", maxFrameBytes),
				},
			}); sendErr != nil {
				return sendErr
			}
		} else if len(bytes.TrimSpace(line)) > 0 {
			if derr := s.dispatchLine(line); derr != nil {
				return derr
			}
		}
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
	}
}

// dispatchLine routes one well-formed inbound frame. It returns a non-nil
// error only when writing a response to the host fails (a broken output pipe),
// in which case serve exits.
func (s *mcpServer) dispatchLine(line []byte) error {
	// §6.4 step 2: intercept the host's reply to our server-initiated
	// roots/list request and resolve the workspace overlay from it,
	// instead of mis-dispatching the reply as an inbound request.
	if s.applyRootsResponse(line) {
		return nil
	}
	var req rpcRequest
	if err := json.Unmarshal(line, &req); err != nil {
		return nil
	}
	// §6.8 / JSON-RPC 2.0: a notification is a request with no id and must
	// not receive a response. The host-driven lifecycle sends
	// notifications/initialized after initialize, and may send others such
	// as notifications/cancelled and notifications/roots/list_changed.
	// Dispatching them through handle would fall to the default branch and
	// emit a spurious -32601 error frame, which strict hosts treat as a
	// protocol error mid-handshake. An absent id leaves req.ID nil;
	// an explicit null id (a malformed request, not a notification) decodes
	// to the bytes "null" and is still answered.
	if req.ID == nil {
		return nil
	}
	resp := s.handle(req)
	if err := s.send(resp); err != nil {
		return err
	}
	// §6.4 step 2: once initialize is acknowledged, ask the host for
	// its workspace roots when no explicit PODIUM_OVERLAY_PATH was set.
	if req.Method == "initialize" {
		s.requestRootsIfNeeded()
	}
	return nil
}

// readFrame reads one '\n'-delimited frame from r, bounding buffered memory to
// max bytes. When a frame exceeds max it returns tooLong=true and discards the
// remainder of the line so the next call resumes at the following frame; the
// returned line is then empty. err is io.EOF once the stream is exhausted (with
// any trailing partial frame returned alongside it).
func readFrame(r *bufio.Reader, max int) (line []byte, tooLong bool, err error) {
	var buf []byte
	for {
		seg, e := r.ReadSlice('\n')
		if !tooLong {
			if len(buf)+len(seg) > max {
				// Stop accumulating; keep draining to the newline so the
				// oversized frame does not corrupt the next one.
				tooLong = true
				buf = nil
			} else {
				// seg aliases the reader's buffer; copy it out.
				buf = append(buf, seg...)
			}
		}
		switch e {
		case bufio.ErrBufferFull:
			continue
		case nil:
			return buf, tooLong, nil
		default:
			return buf, tooLong, e
		}
	}
}

// send writes one JSON-RPC message (a tool response or a server-initiated
// elicitation) to the output stream under outMu so concurrent writers do
// not interleave.
func (s *mcpServer) send(v any) error {
	s.outMu.Lock()
	defer s.outMu.Unlock()
	if s.out == nil {
		return nil
	}
	return s.out.Encode(v)
}

// rootsRequestID is the JSON-RPC id the bridge uses for its
// server-initiated roots/list request (§6.4 step 2). It is fixed so the
// serve loop recognizes the host's matching response.
const rootsRequestID = "podium-roots-1"

// requestRootsIfNeeded asks the host for its workspace roots so the bridge
// can default the workspace overlay to <workspace>/.podium/overlay/ per
// §6.4 step 2. It is a no-op when PODIUM_OVERLAY_PATH is set (§6.4 step 1
// wins), when the host did not advertise the roots capability, or when the
// request was already sent.
func (s *mcpServer) requestRootsIfNeeded() {
	if s.overlayPath() != "" || !s.hostSupportsRoots || s.rootsRequested {
		return
	}
	s.rootsRequested = true
	_ = s.send(map[string]any{
		"jsonrpc": "2.0",
		"id":      rootsRequestID,
		"method":  "roots/list",
	})
}

// applyRootsResponse recognizes the host's reply to the bridge's
// roots/list request and resolves the workspace overlay from the first
// usable root (§6.4 step 2). It returns true when the line was that reply,
// so the serve loop consumes it instead of dispatching it as a request;
// any other message returns false.
func (s *mcpServer) applyRootsResponse(line []byte) bool {
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Result struct {
			Roots []struct {
				URI  string `json:"uri"`
				Name string `json:"name"`
			} `json:"roots"`
		} `json:"result"`
	}
	if err := json.Unmarshal(line, &msg); err != nil {
		return false
	}
	// A JSON-RPC response carries no method; a request or notification does.
	if msg.Method != "" {
		return false
	}
	var id string
	_ = json.Unmarshal(msg.ID, &id)
	if id != rootsRequestID {
		return false
	}
	for _, r := range msg.Result.Roots {
		if s.resolveWorkspaceOverlay(workspaceFromURI(r.URI)) {
			break
		}
	}
	return true
}

// resolveWorkspaceOverlay applies §6.4 step 2 for one workspace directory:
// when no overlay is configured, default to <workspace>/.podium/overlay/
// if it exists and load its records. It returns true once an overlay has
// been resolved so the caller stops scanning further roots.
func (s *mcpServer) resolveWorkspaceOverlay(workspace string) bool {
	if workspace == "" || s.overlayPath() != "" {
		return false
	}
	path, err := overlay.ResolveWorkspaceOverlay(workspace, "")
	if err != nil {
		return false
	}
	records, domains, err := resolveOverlayAll(path)
	if err != nil {
		return false
	}
	// Set the path before the records so the watcher, which keys off the
	// resolved path, observes a consistent (path, records) pair.
	s.setOverlayPath(path)
	s.setOverlay(records, domains)
	return true
}

// workspaceFromURI converts an MCP root URI to a filesystem path. Roots
// are file:// URIs per the MCP spec; a bare absolute path is tolerated for
// hosts that send one.
func workspaceFromURI(uri string) string {
	if uri == "" {
		return ""
	}
	if strings.HasPrefix(uri, "file://") {
		u, err := url.Parse(uri)
		if err != nil {
			return ""
		}
		return u.Path
	}
	if strings.HasPrefix(uri, "/") {
		return uri
	}
	return ""
}

func (s *mcpServer) handle(req rpcRequest) rpcResponse {
	resp := rpcResponse{JSONRPC: "2.0", ID: req.ID}
	// One request obtains its credential at most once (callBearerToken), so
	// a load that sends a HEAD and then a GET does not run a refused or
	// unreachable device flow twice.
	prevCred := s.callCred.Swap(&credentialMemo{})
	defer s.callCred.Store(prevCred)
	switch req.Method {
	case "initialize":
		// §6.9 "MCP protocol version mismatch": negotiate down to the lower
		// of the host's requested protocolVersion and this binary's maximum;
		// refuse with mcp.unsupported_version only when the request predates
		// supportedSince.
		var initParams struct {
			ProtocolVersion string `json:"protocolVersion"`
			Capabilities    struct {
				Roots json.RawMessage `json:"roots"`
			} `json:"capabilities"`
			ClientInfo struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"clientInfo"`
		}
		_ = json.Unmarshal(req.Params, &initParams)
		// §6.9 "Binary version mismatch with host caller": when this binary is
		// pinned to a minimum host version, refuse to start a session with a
		// host older than the floor so the host's CLI can prompt an update. The
		// refusal is an initialize error, the handshake-level signal a host
		// surfaces. An absent or unparsable clientInfo.version is not refused
		// (the mismatch cannot be established).
		if msg, refuse := s.clientVersionRefusal(initParams.ClientInfo.Version); refuse {
			resp.Error = &rpcError{Code: -32600, Message: msg}
			return resp
		}
		// §6.4 step 2: record whether the host can answer roots/list so
		// the serve loop knows it may resolve the workspace overlay from
		// the host's reported workspace root.
		s.hostSupportsRoots = len(initParams.Capabilities.Roots) > 0 &&
			string(initParams.Capabilities.Roots) != "null"
		agreedVersion, ok := negotiateProtocol(initParams.ProtocolVersion)
		if !ok {
			resp.Error = &rpcError{
				Code:    -32600,
				Message: "mcp.unsupported_version: host protocol " + initParams.ProtocolVersion + " predates supported " + supportedSince,
			}
			return resp
		}
		// §7.2.2: the host members are recorded only once the handshake
		// is accepted, so a refused initialize reports no host.
		s.hostName = initParams.ClientInfo.Name
		s.hostVersion = initParams.ClientInfo.Version
		// §5 capability set: `{tools: {}, resources: {},
		// sessionCorrelation: true}`. tools/resources are MCP capability
		// objects ({} = present, no listChanged/subscribe sub-features);
		// sessionCorrelation is a Podium extension carried as a boolean. The
		// `resources` capability backs the §5.0 read-only mirror of
		// load_artifact. User-invoked skills are delivered through
		// harness-native materialization (§5.2, §6.7) rather than an MCP
		// prompt projection, so no `prompts` capability is advertised.
		caps := map[string]any{
			"tools":              map[string]any{},
			"sessionCorrelation": true,
			"resources":          map[string]any{},
		}
		resp.Result = map[string]any{
			// §6.9: the negotiated version, the lower of the host's request
			// and this binary's maximum.
			"protocolVersion": agreedVersion,
			"capabilities":    caps,
			"serverInfo":      map[string]any{"name": "podium-mcp", "version": buildinfo.Version},
			// §5.1 example system-prompt fragment, surfaced through the MCP
			// `instructions` field so a host can add it to the model's
			// system prompt verbatim.
			"instructions": systemPromptFragment,
		}
	case "tools/list":
		resp.Result = map[string]any{
			// §5.1 canonical descriptions emitted verbatim with an
			// inputSchema per meta-tool. See descriptions.go.
			"tools": metaToolDescriptors(),
		}
	case "tools/call":
		resp.Result = toolCallResult(s.callTool(req.Params))
	case "resources/list":
		// §5.0 — read-only mirror of load_artifact: artifact bodies are
		// also exposed through MCP's resource protocol. A failure is a
		// JSON-RPC error (§6.1.1 Resource requests).
		resp.Result, resp.Error = resourceResponse(s.handleResourcesList())
	case "resources/read":
		resp.Result, resp.Error = resourceResponse(s.handleResourcesRead(req.Params))
	default:
		resp.Error = &rpcError{Code: -32601, Message: "method not found: " + req.Method}
	}
	return resp
}

type toolCallParams struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

func (s *mcpServer) callTool(raw json.RawMessage) any {
	var p toolCallParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return errorResult(err.Error())
	}
	// §13.8: open one root span per meta-tool call and carry its context so the
	// registry round-trip, adapter translation, and materialization spans
	// attach beneath it. The span is non-recording (negligible cost) when
	// tracing is off. activeCtx is restored after dispatch so off-call paths
	// fall back to context.Background().
	ctx, span := tracing.Tracer().Start(context.Background(), "mcp."+p.Name)
	prev, prevTraceID := s.activeCtx, s.callTraceID
	s.activeCtx, s.callTraceID = ctx, ""
	// Spec: §8.1 — with trace export off the span carries no trace ID, so the
	// call gets a generated one, carried in X-Podium-Trace-Id rather than in a
	// traceparent, which would bear a not-sampled flag no sampler decided.
	if !span.SpanContext().IsValid() {
		s.callTraceID = audit.NewTraceID()
	}
	defer func() {
		s.activeCtx, s.callTraceID = prev, prevTraceID
		span.End()
	}()

	// Record the per-tool request count, error count, and latency when the
	// opt-in metrics listener is active. The dispatch is unchanged; only the
	// timing and outcome are observed around it.
	if s.metrics == nil {
		return s.dispatchTool(p)
	}
	start := time.Now()
	result := s.dispatchTool(p)
	s.metrics.ObserveCall(p.Name, isErrorResult(result), time.Since(start))
	return result
}

// toolCallResult turns a meta-tool's domain result into an MCP CallToolResult
// (§6.1.1). The domain object is carried twice, as the MCP result format
// intends: `structuredContent` holds the typed object for programmatic
// consumers, and `content` holds the same JSON as a text block so MCP hosts
// (Claude Code, Claude Desktop, Cursor, VS Code) render the output. Without a
// `content` block the host renders an empty tool result and the model never
// sees the search or load output. `isError` is set for a §6.10 error envelope
// so the host marks the failure. The domain fields live under
// `structuredContent`; the result top level carries only the MCP envelope keys.
func toolCallResult(domain any) any {
	text, err := json.MarshalIndent(domain, "", "  ")
	if err != nil {
		// Unreachable for the map[string]any envelopes every meta-tool
		// returns; the fallback keeps a renderable block instead of panicking
		// if a future result carries a value json cannot marshal.
		text = []byte(fmt.Sprintf("%v", domain))
	}
	out := map[string]any{
		"content":           []map[string]any{{"type": "text", "text": contentText(domain, text)}},
		"structuredContent": domain,
	}
	if isErrorResult(domain) {
		out["isError"] = true
	}
	return out
}

// contentText is the text of a result's content block: the serialized
// domain object, except for a §7.2.3 client version refusal, whose block is
// the rendered message alone so the host shows the upgrade notice as the
// output of the call (§6.1.1). structuredContent keeps the envelope.
//
// Spec: §6.1.1, §7.2.3
func contentText(domain any, serialized []byte) string {
	if m, ok := domain.(map[string]any); ok && m["code"] == clientfloor.Code {
		if msg, ok := m["message"].(string); ok && msg != "" {
			return msg
		}
	}
	return string(serialized)
}

// isErrorResult reports whether a meta-tool result is a §6.10 error envelope,
// identified by the presence of an "error" key in the returned result map.
func isErrorResult(result any) bool {
	m, ok := result.(map[string]any)
	if !ok {
		return false
	}
	_, hasErr := m["error"]
	return hasErr
}

func (s *mcpServer) dispatchTool(p toolCallParams) any {
	switch p.Name {
	case "load_domain":
		// §4.5.4 / §6.4: the workspace overlay merges client-side. loadDomain
		// proxies the registry result and composes the overlay DOMAIN.md set
		// and overlay artifacts onto it. The audit event is
		// emitted inside loadDomain so it fires once on every path.
		return s.loadDomain(p.Arguments)
	case "search_domains":
		s.auditSearch(audit.EventDomainsSearched, argString(p.Arguments, "query"), s.cfg.harness)
		return s.proxyGet("/v1/search_domains", p.Arguments, map[string]any{"results": []any{}})
	case "search_artifacts":
		s.auditSearch(audit.EventArtifactsSearched, argString(p.Arguments, "query"), s.cfg.harness)
		return s.searchArtifacts(p.Arguments)
	case "load_artifact":
		// The artifact.loaded local audit event is emitted from the load
		// paths (deliverLoadArtifact / loadArtifactFromOverlay) where the
		// resolved manifest is available, so the §8.2 audit_redact directive
		// has its sensitive frontmatter fields to mask.
		return s.loadArtifact(p.Arguments)
	case "health":
		// §13.9 health tool: registry connectivity + observed mode +
		// cache size + last successful call timestamp.
		return s.healthTool()
	case "scope_preview":
		// §3.5 transparency affordance: aggregate counts for the caller's
		// effective view, no bodies or per-artifact metadata. Agents do not
		// use this as a discovery surface during a session; it answers
		// "what could this identity have loaded?" for an operator or
		// reviewer. Proxies GET /v1/scope/preview, returning the §3.5 403
		// config.scope_preview_disabled envelope verbatim when the tenant gate is off.
		return s.proxyGet("/v1/scope/preview", nil, nil)
	default:
		return errorResult("unknown tool: " + p.Name)
	}
}

// loadArtifact fetches the artifact from the registry, runs the
// §6.6 materialization pipeline, and returns the manifest body plus
// the materialized paths the host can read. Every result carries the
// §4.7.11 notices of the process in its attestation_warning member.
//
// Spec: §6.6, §4.7.11 (Request binding, User home, Machine file)
func (s *mcpServer) loadArtifact(args map[string]any) any {
	// §4.7.11: the id and version sent are the trimmed arguments, and the
	// request binding compares the values sent.
	args = normalizeLoadArgs(args)
	id, _ := argsIDAndVersion(args)
	return s.withLoadNotices(s.loadRequested(args), id)
}

// loadRequested serves one load_artifact call with normalized arguments.
func (s *mcpServer) loadRequested(args map[string]any) any {
	id, version := argsIDAndVersion(args)
	// Spec: §5 (Layer in load_artifact) — the layer argument is a string. A
	// number, a boolean, an array, or an object is refused before any
	// request rather than sent as its printed form, which would name a
	// layer the caller never asked for.
	if err := checkLayerArg(args); err != nil {
		return errorResult(err.Error())
	}
	// §4.7.11 Well-formed requests: a requested ID that breaks the rule is
	// refused before any request, under every mode. No overlay package
	// breaks it, so the overlay serves no such ID either.
	if err := attest.CheckRequestedID(id); err != nil {
		return verifyFailureResult(err, id)
	}
	// §6.4 workspace overlay precedence: the overlay layer sits at the
	// highest precedence in the effective view. When an overlay record
	// matches the requested ID, return it directly without consulting
	// the registry. A load that names a registry layer is answered by that
	// layer's copy, so the overlay does not answer it.
	if rec := s.overlayMatch(id); rec != nil && argLayer(args) == "" {
		return s.loadArtifactFromOverlay(rec, args)
	}
	// Spec: §4.6 (Layer IDs), §6.4 (Overlay layer label) — a layer argument
	// that breaks the layer ID rule, the reserved "overlay" included, names
	// no layer a registry serves, so it is answered as a missing layer
	// before any request or cache read.
	if l := argLayer(args); l != "" && !layerid.Valid(l) {
		return bridgeNotFound(id)
	}
	request := s.loadRequest(id, version, args)
	// The layer reference of a qualified request names its cache keys
	// (§6.5); a bare request reaches the copy through its own entry.
	qualRef := layerRefOf(request.Layer)
	// Spec: §6.5 (Resolution cache) — a bare `latest`, a bare pin, and a
	// layer-qualified `latest` or range expire after the TTL, because the
	// copy they resolve to can change. An expired entry is resolved again
	// rather than discarded: always-revalidate skips the HEAD shortcut for
	// it and sends a conditional GET with the stored entity tag, so the
	// registry resolves the reference afresh and answers an unchanged copy
	// with 304. The offline modes serve a present entry whatever its age.
	// cached returns the record a cache delivery may serve for the request:
	// the copy its entry resolves to, read from the delivery directory only
	// when the directory holds the record the entry confirms (§6.5).
	cached := func(now time.Time, allowStale bool) (*loadArtifactResponse, cachedRef, bool) {
		c, ok := s.resolutions.resolveCopy(id, version, qualRef, now, s.cfg.resolutionTTL, allowStale)
		if !ok {
			return nil, c, false
		}
		rec, err := s.cachedCopy(c, id)
		return rec, c, err == nil
	}

	// §6.5 cache modes: in offline-first / offline-only modes, try
	// the resolution + content cache before going to the network.
	now := time.Now()
	if (s.cfg.cacheMode == "offline-first" || s.cfg.cacheMode == "offline-only") && id != "" {
		// §6.5: both offline modes serve a present resolution rather than
		// revalidating it. offline-first is "use cached resolution and content
		// if present; only call the registry on miss" and offline-only "never
		// call the registry; cache only", so a present-but-stale `latest`
		// resolution is served without a registry call. The resolution TTL
		// governs the entries a reachable registry revalidates, in
		// always-revalidate below. A genuine miss (no entry, or an entry
		// whose record the directory no longer holds) still falls through
		// to the registry in offline-first, with no validator.
		if rec, _, ok := cached(now, true); ok {
			opts := deliverOpts{harness: harnessFromArgs(s.cfg.harness, args), destination: destFromArgs(args), request: request}
			if s.cfg.cacheMode == "offline-first" {
				return s.cachedOrRefetch(*rec, args, opts)
			}
			// §6.5: offline-only never calls the registry, so a cached
			// record that fails the §4.7.9 policy is refused with
			// materialize.signature_invalid rather than refetched.
			return s.deliverLoadArtifact(*rec, opts)
		}
		if s.cfg.cacheMode == "offline-only" {
			return errorResult(errOfflineCacheMiss.Error())
		}
	}

	// §6.5 always-revalidate: within its time to live, a cached resolution
	// is revalidated with a HEAD. When the full entity tag of the HEAD
	// equals the tag the entry stores, serve the cached content instead of
	// downloading the full manifest + resources. The tag covers the content
	// hash, the layer, the ingest time, overrides, the record version, and
	// the attestation members, so any change, a HEAD failure, or an entry
	// that stores no tag falls through to a full fetch.
	if s.cfg.cacheMode == "always-revalidate" && id != "" {
		if rec, c, ok := cached(now, false); ok && c.members.DeprecationWarning == "" && c.members.ETag != "" {
			if tag, scope, herr := s.headETag("/v1/load_artifact", args); herr == nil && tag == c.members.ETag {
				// Revalidated: restart the TTL window once the cached record
				// passes verification.
				return s.cachedOrRefetch(*rec, args, deliverOpts{
					harness:     harnessFromArgs(s.cfg.harness, args),
					destination: destFromArgs(args),
					resolution:  &resolutionWrite{ID: id, Version: version, Layer: qualRef, Session: s.effectiveSessionID(args), Now: now, RefreshOnly: true, Scope: scope.cache, MarkScope: scope.mark, Scoped: true},
					request:     request,
				})
			}
		}
	}

	// §6.5, §7.2: when the entry confirms a cached record, an expired entry
	// included, send the entity tag it stores as If-None-Match. A 304 lets
	// the registry confirm the copy is unchanged without re-sending the
	// manifest body or re-presigning resources, and the bridge serves from
	// cache. A miss sends no validator and fetches normally.
	condRec, condRef, condOK := cached(now, true)
	if condOK && condRef.members.DeprecationWarning != "" {
		condOK = false
	}
	validator := ""
	if condOK {
		validator = validatorFor(condRef.hash, condRef.members.ETag)
	}
	body, etag, notModified, scope, err := s.fetchJSONConditional("/v1/load_artifact", args, validator)
	// Spec: §7.2 — a 304 whose entity tag names another content hash does not
	// confirm the cached record, so it is a miss answered with a full load.
	if err == nil && notModified && (!condOK || (etag != "" && !tagNamesHash(etag, condRef.hash))) {
		notModified = false
		body, etag, _, scope, err = s.fetchJSONConditional("/v1/load_artifact", args, "")
	}
	if err == nil && notModified {
		// Revalidated: restart the TTL window once the cached record
		// passes verification.
		return s.cachedOrRefetch(*condRec, args, deliverOpts{
			harness:     harnessFromArgs(s.cfg.harness, args),
			destination: destFromArgs(args),
			resolution:  &resolutionWrite{ID: id, Version: version, Layer: qualRef, Session: s.effectiveSessionID(args), Now: now, RefreshOnly: true, Scope: scope.cache, MarkScope: scope.mark, Scoped: true},
			request:     request,
		})
	}
	if err != nil {
		// spec: §6.9 — distinguish a registry that could not be reached (a
		// transport-level failure) from one that answered and refused (403
		// visibility denial, 401 auth.token_expired, 409 quota.*, 403
		// auth.untrusted_runtime). Only a genuine transport failure is the
		// "Registry offline" row: fall back to cache and, on a miss, surface
		// network.registry_unreachable. A reachable-but-rejected response
		// carries the registry's structured §6.10 envelope, which must pass
		// through unchanged rather than being relabeled retryable.
		if isRegistryUnreachable(err) {
			if out, served := s.degradedCacheFallback(request, now, args); served {
				return out
			}
			return s.unreachableCacheMiss(err)
		}
		return errorResultFrom(err)
	}
	return s.deliverFreshLoad(body, etag, scope, args, now)
}

// deliverFreshLoad decodes a registry /v1/load_artifact response and delivers
// it through the live-fetch path, which verifies it, caches it, and records
// its resolution. Every caller passes a 2xx body, so a body that fails the
// §4.7.10 decoding steps, an id-less one included, is refused rather than
// passed through.
//
// Spec: §4.7.10, §6.6 step 2
func (s *mcpServer) deliverFreshLoad(body []byte, etag string, scope callScope, args map[string]any, now time.Time) any {
	resp, err := parseLoadArtifact(body)
	if err != nil {
		return servedRecordFailure(err)
	}
	resp.ETag = etag
	id, version := argsIDAndVersion(args)
	request := s.loadRequest(id, version, args)
	// §6.5: deliverLoadArtifact records the (id, version) → content_hash
	// resolution only after the response passes verification, so a refused
	// response leaves the index unchanged.
	return s.deliverLoadArtifact(resp, deliverOpts{
		harness:         harnessFromArgs(s.cfg.harness, args),
		destination:     destFromArgs(args),
		refresh:         s.largeResourceRefresher(args),
		manifestRefresh: s.manifestBodyRefresher(args),
		resolution:      &resolutionWrite{ID: id, Version: version, Layer: layerRefOf(request.Layer), Session: s.effectiveSessionID(args), Now: now, Scope: scope.cache, MarkScope: scope.mark, Scoped: true},
		request:         request,
	})
}

// loadRequest is the request a load_artifact call sends: the trimmed ID and
// pin, the layer argument verbatim, and the configured §4.7.10 layer
// verification setting, which the §4.7.11 binding compares the record with.
//
// Spec: §4.7.10, §4.7.11 (Request binding), §5 (Layer in load_artifact)
func (s *mcpServer) loadRequest(id, pin string, args map[string]any) *attest.Request {
	return &attest.Request{ID: id, Pin: pin, Layer: argLayer(args), RequireLayerVerification: s.cfg.requireLayerVerification}
}

// argLayer returns the layer argument of a load_artifact call, empty when
// absent. The value is a layer ID, so it is not trimmed: the binding compares
// the value sent, and a value with white space breaks the §4.6 layer ID rule
// and is answered as a missing layer. A value that is
// not a string reads as empty; checkLayerArg refuses it before any caller
// reads the argument.
func argLayer(args map[string]any) string {
	s, _ := args["layer"].(string)
	return s
}

// checkLayerArg refuses a layer argument that is present and is neither a
// string nor null, with registry.invalid_argument, as the registry refuses a
// version argument it cannot read.
//
// Spec: §5 (Layer in load_artifact)
func checkLayerArg(args map[string]any) error {
	v, ok := args["layer"]
	if !ok || v == nil {
		return nil
	}
	if _, ok := v.(string); !ok {
		return fmt.Errorf("registry.invalid_argument: the layer argument must be a string, got %s", jsonTypeName(v))
	}
	return nil
}

// jsonTypeName names the JSON type of a decoded argument value, as a reader
// of the request wrote it, rather than the Go type it decoded to.
func jsonTypeName(v any) string {
	switch v.(type) {
	case bool:
		return "a boolean"
	case float64, int, int64, json.Number:
		return "a number"
	case []any, []string:
		return "an array"
	case map[string]any:
		return "an object"
	}
	return "a value that is not a string"
}

// layerRefOf returns the §4.2 layer reference of a layer a request names,
// empty for a request that names none.
func layerRefOf(layerID string) string {
	if layerID == "" {
		return ""
	}
	return version.EncodeLayerRef(layerID)
}

// copyRefOf returns the layer component that keys the §6.5 cache entries,
// the delivery directory, the revision mark, and the session reference of a
// verified record: the §4.2 layer reference of the layer a version 3 record
// frames, and the reserved component for a version 2 record, which attests
// no layer, whatever its layer member holds.
//
// Spec: §6.5 (Resolution cache, Content cache, Revision marks)
func copyRefOf(resp loadArtifactResponse) string {
	if resp.RecordVersion == version.DeliveryRecordV3 {
		return version.EncodeLayerRef(resp.Layer)
	}
	return revmark.ReservedLayer
}

// parseLoadArtifact decodes a 2xx /v1/load_artifact body by the §4.7.10
// decoding steps through version.ParseLoadResponse and builds the
// loadArtifactResponse from the decoded members. A record of a version this
// build does not implement returns the *version.RecordVersionUnsupportedError
// unwrapped, which servedRecordFailure reports with its details; every other
// refusal reports materialize.content_hash_mismatch, the code sync and the
// SDKs return for the same body.
//
// Spec: §4.7.10 (Verification procedure step 2)
func parseLoadArtifact(body []byte) (loadArtifactResponse, error) {
	served, err := version.ParseLoadResponse(body)
	var unsupported *version.RecordVersionUnsupportedError
	if errors.As(err, &unsupported) {
		return loadArtifactResponse{}, err
	}
	if err != nil {
		return loadArtifactResponse{}, fmt.Errorf("materialize.content_hash_mismatch: %v", err)
	}
	resp, err := applyServed(served)
	if err != nil {
		return loadArtifactResponse{}, fmt.Errorf("materialize.content_hash_mismatch: %v", err)
	}
	return resp, nil
}

// applyServed builds the loadArtifactResponse of a decoded body. The record
// members, the delivery pair, the decoded inline bodies, and the links come
// from served; layer and each link's size and content_type are read by exact
// name from the member maps, so a case-variant or repeated member has no
// effect. A mistyped member outside the record is refused, as §4.7.10 permits
// for a member a consumer reads beyond the record.
//
// Spec: §4.7.10
func applyServed(served version.Served) (loadArtifactResponse, error) {
	rec := served.Record
	resp := loadArtifactResponse{
		ID:                rec.ID,
		Type:              rec.Type,
		Version:           rec.Version,
		ContentHash:       rec.ContentHash,
		ContentDigest:     rec.ContentDigest,
		ManifestBody:      rec.ManifestBody,
		Frontmatter:       rec.Frontmatter,
		SkillRaw:          rec.SkillRaw,
		Sensitivity:       rec.Sensitivity,
		ArtifactRevision:  rec.ArtifactRevision,
		DeliveryHash:      served.Hash,
		DeliverySignature: served.Signature,
		Resources:         resourcesAsStrings(served.Inline),
		RecordVersion:     rec.RecordVersion,
	}
	// Spec: §4.7.10 — a version 3 record frames the layer, so its layer is
	// the attested one; the layer member of a version 2 body lies outside
	// the record and is read by exact name like the other members below.
	if rec.RecordVersion == version.DeliveryRecordV3 {
		resp.Layer = rec.Layer
	} else if err := memberValue(served.Members, "layer", &resp.Layer); err != nil {
		return loadArtifactResponse{}, err
	}
	// Spec: §7.2 (Other response members), §5 — overrides lies outside the
	// record and reaches the model as served.
	if err := memberValue(served.Members, "overrides", &resp.Overrides); err != nil {
		return loadArtifactResponse{}, err
	}
	// Spec: §4.7.11 — the attestation check reads the member as served.
	if raw, ok := served.Members["attestations"]; ok {
		resp.Attestations = append(json.RawMessage(nil), raw...)
	}
	// Spec: §7.2 (Deprecation members), §5 — read by exact name like layer.
	for name, dst := range map[string]any{
		"deprecated":          &resp.Deprecated,
		"replaced_by":         &resp.ReplacedBy,
		"deprecation_warning": &resp.DeprecationWarning,
	} {
		if err := memberValue(served.Members, name, dst); err != nil {
			return loadArtifactResponse{}, err
		}
	}
	if len(served.Links) > 0 {
		resp.LargeResources = make(map[string]largeResourceLink, len(served.Links))
	}
	for path, link := range served.Links {
		l, err := linkOf(link)
		if err != nil {
			return loadArtifactResponse{}, fmt.Errorf("large_resources[%q]: %w", path, err)
		}
		resp.LargeResources[path] = l
	}
	if served.ManifestLink != nil {
		l, err := linkOf(*served.ManifestLink)
		if err != nil {
			return loadArtifactResponse{}, fmt.Errorf("manifest_body_url: %w", err)
		}
		resp.ManifestBodyURL = &l
	}
	return resp, nil
}

// linkOf builds a largeResourceLink from a decoded link, reading size and
// content_type by exact name.
func linkOf(link version.Link) (largeResourceLink, error) {
	out := largeResourceLink{URL: link.URL, ContentHash: link.ContentHash, ContentDigest: link.ContentDigest}
	if err := memberValue(link.Members, "size", &out.Size); err != nil {
		return largeResourceLink{}, err
	}
	if err := memberValue(link.Members, "content_type", &out.ContentType); err != nil {
		return largeResourceLink{}, err
	}
	return out, nil
}

// memberValue unmarshals the single raw member name of m into dst. An absent
// member or a raw null leaves dst at its zero value.
func memberValue(m map[string]json.RawMessage, name string, dst any) error {
	raw, ok := m[name]
	if !ok || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("member %s: %w", name, err)
	}
	return nil
}

// cachedOrRefetch serves the cached record for (hash, id) when it passes the
// §6.6 step-2 checks. A record whose delivery signature fails under the
// current verification key set is a §6.5 cache miss: the artifact is fetched
// without a validator and delivered through the live-fetch path, which
// verifies the response again and replaces the cached record. The failing
// record is never delivered, including when the refetch fails, so a delivery
// signature cached before a key rotation cannot outlive the retired key. Any
// other verification failure is returned as the refusal it is.
//
// Spec: §6.5, §4.7.9, §4.7.10, §7.4
func (s *mcpServer) cachedOrRefetch(cached loadArtifactResponse, args map[string]any, opts deliverOpts) any {
	id := cached.ID
	verr := s.verifyCachedRecord(cached, opts)
	if verr == nil {
		return s.deliverLoadArtifact(cached, opts)
	}
	if !cacheMiss(verr) {
		return verifyFailureResult(verr, id)
	}
	body, etag, _, scope, ferr := s.fetchJSONConditional("/v1/load_artifact", args, "")
	if ferr != nil {
		if isRegistryUnreachable(ferr) {
			return s.unreachableCacheMiss(ferr)
		}
		return errorResultFrom(ferr)
	}
	return s.deliverFreshLoad(body, etag, scope, args, time.Now())
}

// verifyCachedRecord runs the §6.6 step-2 checks on a copy of a cached record,
// so the caller can decide how to serve it before deliverLoadArtifact runs.
// o supplies the request the record would answer, so the §4.7.11 request
// binding and attestation check run on every delivery from the cache.
func (s *mcpServer) verifyCachedRecord(rec loadArtifactResponse, o deliverOpts) error {
	return s.verifyServedArtifact(&rec, deliverOpts{request: o.request})
}

// cacheMiss reports whether a cached record that failed the §6.6 step-2
// checks is a §6.5 cache miss: a delivery signature the current key set
// refuses, and a record that fails the §4.7.11 request binding or the
// attestation check. Every other failure is a refusal.
//
// Spec: §6.5, §4.7.11 (Attestation check)
func cacheMiss(err error) bool {
	if errors.Is(err, sign.ErrSignatureInvalid) {
		return true
	}
	_, ok := attest.FailureOf(err)
	return ok
}

// degradedCacheFallback is the §7.4 degraded-network fallback: in
// always-revalidate, when the registry proved unreachable, it serves the
// cached record with the offline markers. A record whose delivery signature
// fails the current key set is a cache miss here, as in cachedOrRefetch, and
// the bool is false so the caller returns network.registry_unreachable.
//
// Spec: §7.4, §6.5, §4.7.9
func (s *mcpServer) degradedCacheFallback(request *attest.Request, now time.Time, args map[string]any) (any, bool) {
	id := request.ID
	if s.cfg.cacheMode != "always-revalidate" || id == "" {
		return nil, false
	}
	c, ok := s.resolutions.resolveCopy(id, request.Pin, layerRefOf(request.Layer), now, s.cfg.resolutionTTL, true)
	if !ok {
		return nil, false
	}
	cached, err := s.cachedCopy(c, id)
	if err != nil {
		return nil, false
	}
	opts := deliverOpts{harness: harnessFromArgs(s.cfg.harness, args), destination: destFromArgs(args), request: request}
	if verr := s.verifyCachedRecord(*cached, opts); cacheMiss(verr) {
		return nil, false
	}
	out := s.deliverLoadArtifact(*cached, opts)
	if m, ok := out.(map[string]any); ok {
		m["status"] = "offline"
		m["served_from_cache"] = true
	}
	return out, true
}

// unreachableCacheMiss returns the §7.4 cache-miss outcome for a registry that
// could not be reached. offline-first answers "no error; serve cached results
// silently" with an offline status and no artifact, and always-revalidate
// returns network.registry_unreachable. offline-only never reaches here: it
// answers a cache miss with errOfflineCacheMiss without calling the registry.
//
// Spec: §7.4
func (s *mcpServer) unreachableCacheMiss(err error) any {
	if s.cfg.cacheMode == "offline-first" {
		return offlineResult(nil)
	}
	return errorResult("network.registry_unreachable: " + err.Error())
}

// manifestBodyRefresher returns a closure that re-requests /v1/load_artifact
// with the same arguments and yields a freshly presigned manifest_body_url,
// backing the §6.6 step 1 "retry with a fresh URL" contract for the
// manifest-body channel. Used only on the live-fetch path; cache and overlay
// deliveries pass nil.
func (s *mcpServer) manifestBodyRefresher(args map[string]any) resourceRefresher {
	return func() (map[string]largeResourceLink, error) {
		body, err := s.fetchJSON("/v1/load_artifact", args)
		if err != nil {
			return nil, err
		}
		var fresh loadArtifactResponse
		if err := json.Unmarshal(body, &fresh); err != nil {
			return nil, err
		}
		if fresh.ManifestBodyURL == nil {
			return nil, nil
		}
		return map[string]largeResourceLink{manifestBodyRefreshKey: *fresh.ManifestBodyURL}, nil
	}
}

// largeResourceRefresher returns a closure that re-requests /v1/load_artifact
// with the same arguments and yields a freshly presigned large_resources URL
// set, backing the §6.6 step 1 "retry with a fresh URL set" contract. It is
// used only on the live-fetch path; cache and overlay deliveries pass nil.
func (s *mcpServer) largeResourceRefresher(args map[string]any) resourceRefresher {
	return func() (map[string]largeResourceLink, error) {
		body, err := s.fetchJSON("/v1/load_artifact", args)
		if err != nil {
			return nil, err
		}
		var fresh loadArtifactResponse
		if err := json.Unmarshal(body, &fresh); err != nil {
			return nil, err
		}
		return fresh.LargeResources, nil
	}
}

// deliverOpts threads the per-call adjustments deliverLoadArtifact
// needs: the harness override and the per-call destination root.
type deliverOpts struct {
	harness string
	// destination is the §6.2 / §6.6 per-call materialization root. When
	// set it takes precedence over PODIUM_MATERIALIZE_ROOT, so a host can
	// supply the destination per load_artifact call instead of (or in
	// addition to) the process-wide env var.
	destination string
	// refresh re-requests a freshly presigned large_resources URL set so a
	// 403/expired URL is replaced rather than retried unchanged (§6.6 step
	// 1). Set only on the live-fetch path; nil on cache/overlay paths, which
	// cannot reach the registry.
	refresh resourceRefresher
	// manifestRefresh re-requests a freshly presigned manifest_body_url so a
	// 403/expired body URL is replaced rather than retried unchanged (§6.6
	// step 1). Set only on the live-fetch path; nil on cache/overlay paths.
	manifestRefresh resourceRefresher
	// resolution is the §6.5 resolution-index write deliverLoadArtifact makes
	// once the record passes verification and the gates. The live path, the
	// always-revalidate HEAD match, and the 304 path set it; the offline
	// modes, the degraded-network fallback, and the overlay leave it nil.
	resolution *resolutionWrite
	// request is the request the record answers: the requested ID and the
	// pin as the bridge sent them, which the §4.7.11 request binding
	// compares and the attestation check resolves the policy for.
	request *attest.Request
}

// resolutionWrite describes one §6.5 resolution-index update. Version is the
// requested version, empty for `latest`. Session is the load's effective
// session_id, the one the registry pinned `latest` under. RefreshOnly restarts
// an existing `latest` entry's TTL window rather than recording a new
// resolution, which is what a revalidated cache-served load does. Revision is
// the served ingest time that checkFreshness accepted; deliverLoadArtifact
// sets it on a fresh `latest` load.
type resolutionWrite struct {
	ID      string
	Version string
	// Layer is the §4.2 layer reference of the layer the request named,
	// empty for a request that named none.
	Layer       string
	Session     string
	Now         time.Time
	RefreshOnly bool
	Revision    uint64
	// Scope is the §6.5 scope of the credential the registry call that
	// produced this answer sent, applied when Scoped is set. A write without
	// it reads the lookup scope, which only tests rely on.
	Scope  string
	Scoped bool
	// MarkScope is the §6.5 revision-mark scope of the same credential, which
	// keys the mark and the session reference the answer is compared with
	// and records. A write that leaves it empty uses the empty scope, which
	// only tests rely on.
	MarkScope string
}

// writeResolution applies w against resp, the verified record. A `latest`
// request records (id, "latest") → semver and (id, semver) → content_hash; a
// pinned request records the version directly (§6.5). A nil w writes nothing.
// The revision mark and the session reference are keyed on resp.ID, the
// served record's ID, which is the key checkFreshness compared under, so the
// mark that advances is the mark that was compared.
func (s *mcpServer) writeResolution(w *resolutionWrite, resp loadArtifactResponse) {
	if w == nil {
		return
	}
	ref := copyRefOf(resp)
	mark := s.markKey(w.MarkScope, ref, resp.ID)
	switch {
	case w.RefreshOnly:
		s.refreshResolution(w, resp, mark)
	case w.Version == "" && w.Scoped:
		s.resolutions.putLatestIn(w.Scope, w.Layer != "", mark, w.Session, w.ID, resp.Version, resp.ContentHash, membersOf(resp), w.Revision, w.Now)
		if w.Layer == "" {
			s.logLayerChange(w, resp, mark)
		}
	case w.Version == "":
		s.resolutions.PutLatestAdvancing(mark, w.Session, w.ID, resp.Version, resp.ContentHash, w.Revision, w.Now)
	case w.Scoped:
		s.resolutions.putVersionIn(w.Scope, w.ID, w.Layer != "", ref, w.Version, resp.ContentHash, membersOf(resp), w.Now)
	default:
		s.resolutions.PutVersion(w.ID, w.Version, resp.ContentHash, w.Now)
	}
}

// refreshResolution restarts the TTL of the entry a revalidated cached
// delivery answered. A `latest` delivery also records a use of its mark and
// the session reference, in the same transaction (§6.5); a pin whose entry
// expires, a bare pin or a layer-qualified range, only restarts its TTL, and
// an immutable layer-qualified pin has none to restart.
//
// Spec: §6.5 (Resolution cache, Revision marks)
func (s *mcpServer) refreshResolution(w *resolutionWrite, resp loadArtifactResponse, mark revmark.Key) {
	key := resolutionKey(w.Scope, w.ID, w.Version)
	if w.Layer != "" {
		key = copyKey(w.Scope, w.ID, w.Layer, w.Version)
	}
	switch {
	case w.Version == "" && w.Scoped:
		// The revalidated delivery restarts the TTL and records a use of
		// the mark in one transaction (§6.5).
		s.resolutions.refreshAndTouch(key, mark, w.Now)
	case w.Version == "":
		s.resolutions.RefreshLatest(w.ID, w.Now)
	case w.Scoped && (w.Layer == "" || !immutablePin(w.Version)):
		s.resolutions.refreshKey(key, w.Now)
		return
	default:
		return
	}
	s.noteCachedSession(w, resp)
	if w.Layer == "" {
		s.logLayerChange(w, resp, mark)
	}
}

// logLayerChange writes a line on standard error when the serving layer of
// an accepted version 3 answer to a `latest` request that named no layer
// differs from the layer of the previous such answer for the artifact under
// the same credential scope, so an operator sees a move between copies. A
// version 2 answer attests no layer and is neither compared nor recorded.
//
// Spec: §6.5 (Revision marks), §4.6 (Same-ID copies)
func (s *mcpServer) logLayerChange(w *resolutionWrite, resp loadArtifactResponse, mark revmark.Key) {
	if w.Layer != "" || resp.RecordVersion != version.DeliveryRecordV3 {
		return
	}
	if previous, changed := s.resolutions.noteServingLayer(mark, resp.Layer); changed {
		log.Printf("podium-mcp: %s: served from layer %q (was %q)", resp.ID, resp.Layer, previous)
	}
}

// noteCachedSession records the session reference for a cached `latest`
// record delivered on a HEAD match or a 304. The registry pinned the session
// to that record on the revalidating lookup (§4.7.6), so the reference keeps
// the session's later pinned answers comparable with the record it was
// served. The cache path is never compared and never advances the mark. A
// cached revision that does not parse records nothing: the record already
// passed the delivery check.
//
// Spec: §6.5
func (s *mcpServer) noteCachedSession(w *resolutionWrite, resp loadArtifactResponse) {
	rev, err := revmark.ParseRevision(resp.ArtifactRevision)
	if err != nil {
		return
	}
	s.resolutions.NoteSession(s.markKey(w.MarkScope, copyRefOf(resp), resp.ID), w.Session, rev)
}

// checkFreshness compares the ingest time served on a fresh `latest` answer
// with the reference for its artifact under scope, the credential scope of the
// registry call that produced the answer: the session's first accepted answer
// in this process when one exists, otherwise the persisted revision mark. Only
// values recorded under the same scope take part, so another identity's
// accepted answer neither refuses this one nor appears in the refusal. It
// returns the parsed served revision and a nil envelope when the answer is
// admitted. An absent or non-canonical artifact_revision, or one below the
// reference, is refused with materialize.stale_resolution. Equality is
// admitted. The check reads no response header, so an answer marked
// X-Podium-Read-Only is checked like any other.
//
// Spec: §6.5, §4.7.10
func (s *mcpServer) checkFreshness(resp loadArtifactResponse, scope, session string) (uint64, map[string]any) {
	served, perr := revmark.ParseRevision(resp.ArtifactRevision)
	// Spec: §6.5 — a version 3 answer is compared under the key of its
	// layer; a version 2 answer attests no layer, so it is compared with the
	// greatest value of every layer, the reserved key included.
	var ref uint64
	var hasRef bool
	if resp.RecordVersion == version.DeliveryRecordV3 {
		ref, hasRef = s.resolutions.Reference(s.markKey(scope, copyRefOf(resp), resp.ID), session)
	} else {
		ref, hasRef = s.resolutions.ReferenceAnyLayer(s.markKey(scope, revmark.ReservedLayer, resp.ID), session)
	}
	if perr == nil && (!hasRef || served >= ref) {
		return served, nil
	}
	refText := ""
	if hasRef {
		refText = version.FormatArtifactRevision(time.UnixMicro(int64(ref)))
	}
	msg := fmt.Sprintf("latest answer for %s served revision %q below reference %q", resp.ID, resp.ArtifactRevision, refText)
	if perr != nil {
		msg = fmt.Sprintf("latest answer for %s carries no canonical artifact_revision: %v", resp.ID, perr)
	}
	const code = "materialize.stale_resolution"
	retryable, suggested := bridgeCodeMeta(code)
	return 0, errorEnvelope(code, msg, map[string]any{
		"artifact_id":        resp.ID,
		"served_version":     resp.Version,
		"served_revision":    resp.ArtifactRevision,
		"reference_revision": refText,
	}, retryable, suggested)
}

// effectiveSessionID returns the session the registry resolves a call under:
// the trimmed session_id argument when the host passed one, otherwise this
// process's own session ID (§3.3, §5). The registry request and the §6.5
// freshness check both read it, so they agree on the session.
func (s *mcpServer) effectiveSessionID(args map[string]any) string {
	if v, ok := args["session_id"]; ok && v != nil {
		if sid := strings.TrimSpace(fmt.Sprintf("%v", v)); sid != "" {
			return sid
		}
	}
	return s.sessionID
}

// markKey returns the §6.5 revision-mark key for id and the layer component
// layerRef under the configured registry and scope, the revision-mark scope
// of the registry call whose answer is compared or recorded. The scope comes
// from the credential attached to that call (scopesOf), never from one read
// again afterwards, so it is always known and a rotation during the call
// does not move the answer. layerRef is copyRefOf the answer.
//
// Spec: §6.5 (Revision marks)
func (s *mcpServer) markKey(scope, layerRef, id string) revmark.Key {
	return revmark.Key{Scope: scope, Registry: revmark.NormalizeRegistry(s.cfg.registry), ArtifactID: id, Layer: layerRef}
}

// cacheVerifiedRecord writes a verified record to the §6.5 content cache: the
// bucket-level bytes and SKILL.md keyed on the content hash, and the per-ID
// delivery files a cache-served load re-verifies.
func (s *mcpServer) cacheVerifiedRecord(resp loadArtifactResponse) error {
	if err := s.cache.put(resp.ContentHash, resp.Frontmatter, resp.ManifestBody, resp.Resources); err != nil {
		return err
	}
	if err := s.cache.putExtras(resp.ContentHash, cacheExtras{SkillRaw: resp.SkillRaw}); err != nil {
		return err
	}
	return s.cache.putDelivery(resp.ContentHash, copyRefOf(resp), resp.ID, deliveryFiles{
		RecordVersion:     resp.RecordVersion,
		Layer:             resp.Layer,
		Frontmatter:       resp.Frontmatter,
		Body:              resp.ManifestBody,
		DeliveryHash:      resp.DeliveryHash,
		DeliverySignature: resp.DeliverySignature,
		Sensitivity:       resp.Sensitivity,
		ArtifactRevision:  resp.ArtifactRevision,
		Version:           resp.Version,
		Type:              resp.Type,
		Attestations:      string(resp.Attestations),
		ContentDigest:     resp.ContentDigest,
	})
}

// destFromArgs returns the per-call materialization destination from a
// load_artifact call's arguments (§6.2 / §6.6). The host may name it
// `destination`, `materialize_root`, or `path`; the first set wins.
func destFromArgs(args map[string]any) string {
	for _, key := range []string{"destination", "materialize_root", "path"} {
		if v, ok := args[key].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

// absMaterializeRoot returns root as an absolute path so the materialized_at
// entries the bridge reports are absolute and ready to use (spec: §5.1 "The
// returned materialized_at paths are absolute and ready to use"). The
// destination may arrive relative via the per-call destination argument or
// PODIUM_MATERIALIZE_ROOT; absolutizing it once means every joined path is
// absolute regardless of the caller's working directory, so a host that
// resolves the paths against its own CWD (which can differ from the MCP server
// process CWD) lands on the correct location. The on-disk write absolutizes
// internally (materialize.WriteKeeping -> filepath.Abs), so this only aligns the
// reported paths with where the files actually land. A filepath.Abs failure
// (it only fails when the working directory is unknowable) leaves root
// unchanged so materialization still proceeds.
func absMaterializeRoot(root string) string {
	if root == "" {
		return root
	}
	if abs, err := filepath.Abs(root); err == nil {
		return abs
	}
	return root
}

// writeLoadedArtifact writes the output of one load_artifact under root. A
// load carries one artifact, so the §6.7 reconciliation of a shared inject or
// config-merge file is limited to that artifact: its earlier block or entry is
// replaced, and the blocks and entries every other artifact wrote stay in
// place. Write would strip them all, so each load would remove what the
// previous loads added to AGENTS.md, GEMINI.md, or a harness settings file.
// podium sync writes its whole selection in one batch and reconciles every
// Podium-owned block and entry instead.
//
// Spec: §6.6 step 5, §6.7
func writeLoadedArtifact(root, id string, out []adapter.File) error {
	return materialize.WriteKeeping(root, out, func(owner string) bool { return owner != id })
}

// deliverLoadArtifact runs §6.6 verification and materialization against an
// already-fetched (or cached) load_artifact response. The live-fetch and
// cache-served paths share it, so the verification and the §4.4.1 gates run
// uniformly regardless of cache mode.
//
// The order is normative. verifyServedArtifact runs first, so the §6.6 step-2
// delivery-hash recomputation and then the §4.7.9 signature policy pass before
// the §8.2 read event, the §4.4.1 sandbox and runtime gates, the cache, the
// §6.5 resolution index, or the §6.7 adapter read any manifest content. Those
// consumers read frontmatter that nothing binds to the served digest until the
// verification has run, and the read event applies the manifest's audit_redact
// directive from those bytes. A load the verification refuses therefore
// records no local artifact.loaded event and writes nothing, while a load a
// §4.4.1 gate refuses still records one.
//
// Spec: §6.6 step 2, §4.7.9, §4.7.10, §6.5
func (s *mcpServer) deliverLoadArtifact(resp loadArtifactResponse, opts ...deliverOpts) any {
	var o deliverOpts
	if len(opts) > 0 {
		o = opts[0]
	}
	if err := s.verifyServedArtifact(&resp, o); err != nil {
		return verifyFailureResult(err, requestOf(resp, o).ID)
	}
	// §5: the bridge serves no mcp-server artifact. The registry refuses a
	// load the bridge sends for one (§7.2.2), so this check covers a record
	// the content cache holds and a registry that does not apply the filter.
	// The served type is read after the verification, which binds it to the
	// record, and the refusal comes before the freshness check, the local
	// audit event, the cache, and any write, so a refused load leaves nothing
	// behind on the host.
	if hiddenFromBridge(resp.Type) {
		return bridgeNotFound(resp.ID)
	}
	// §6.5: a fresh `latest` answer is compared with the session reference or
	// the revision mark before the audit event, the gates, or any write.
	if w := o.resolution; w != nil && !w.RefreshOnly && w.Version == "" {
		rev, env := s.checkFreshness(resp, w.MarkScope, w.Session)
		if env != nil {
			return env
		}
		checked := *w
		checked.Revision = rev
		o.resolution = &checked
	}
	// §8.1 / §8.2: record the local artifact.loaded event with the in-flight
	// trace id and the manifest's audit_redact directive applied. Emitted here
	// (rather than at dispatch) so the verified frontmatter supplies the
	// sensitive field values the directive masks. Every load path passes
	// the per-call harness (harnessFromArgs); an empty one falls back to the
	// deployment default, as materialization does below.
	harnessID := o.harness
	if harnessID == "" {
		harnessID = s.cfg.harness
	}
	s.auditLoadArtifact(resp.ID, resp.Frontmatter, harnessID)
	// §4.4.1 sandbox profile enforcement.
	if err := s.enforceSandboxPolicy(resp); err != nil {
		return errorResult("materialize.sandbox_unsupported: " + err.Error())
	}
	// §4.4.1 runtime_requirements enforcement: a host that advertises
	// its capabilities refuses an artifact it cannot satisfy. The error
	// already carries the materialize.runtime_unavailable code.
	if err := s.enforceRuntimePolicy(resp); err != nil {
		return errorResult(err.Error())
	}

	// Cache the verified record (content cache is forever-immutable per
	// §6.5), then record the resolution. Every write happens here, after the
	// delivery check, the §4.7.9 policy, and the §4.4.1 gates, so no cache
	// path persists a value the verification did not pass.
	if err := s.cacheVerifiedRecord(resp); err != nil {
		// A verified answer is delivered whether or not the cache can keep
		// it. The resolution is still recorded, so the revision mark
		// advances; its entry names a record the cache does not hold, which
		// a later lookup misses.
		log.Printf("podium-mcp: cache: not caching %s: %v", resp.ID, err)
	}
	s.writeResolution(o.resolution, resp)

	// Materialize to host filesystem when a destination is configured,
	// either per call (§6.2 / §6.6) or via PODIUM_MATERIALIZE_ROOT. The
	// per-call destination wins when both are present.
	materialized := []string{}
	var warnings []string
	root := o.destination
	if root == "" {
		root = s.cfg.materializeRoot
	}
	// §5.1: absolutize the root so every materialized_at entry is absolute,
	// matching the sandbox-profile entry (already absolute) and the actual
	// on-disk write location.
	root = absMaterializeRoot(root)
	if root != "" {
		a, err := s.adapters.Get(harnessID)
		if err != nil {
			return errorResult("config.unknown_harness: " + err.Error())
		}
		// §6.6 step 5: the destination holds a complete copy or nothing, so
		// a sandbox profile the write would refuse, such as one under a
		// .podium that is a symbolic link, fails the load before any of the
		// artifact's files is written.
		profile := sandboxProfileOf(resp.Frontmatter)
		if err := materialize.CheckSandboxProfile(root, profile); err != nil {
			return materializeFailure(err)
		}
		// §4.3 target_harnesses: suppress the on-disk write when the
		// artifact opts out of this harness. The manifest content is
		// still returned to the caller; only materialization is skipped.
		if materializeTargetsHarness(resp.Frontmatter, harnessID) {
			src := adapter.Source{
				ArtifactID:    resp.ID,
				ArtifactBytes: []byte(resp.Frontmatter),
				Resources:     resourcesAsBytes(resp.Resources),
			}
			if resp.Type == "skill" {
				src.SkillBytes = []byte(synthesizeSkillMD(resp))
			}
			// §6.9 "Adapter cannot translate an artifact": when the
			// selected harness has no §6.7.1 equivalent for a field the
			// artifact uses (a ✗ cell), fail with a structured error
			// naming the field instead of writing an unannotated verbatim
			// copy. Spec: §6.9, §4.3.4 — a skill resolves from both
			// manifests, so a metadata-only invocation: user reaches the
			// guard as the adapter reads it.
			// Spec: §4.2 (Control characters in canonical IDs).
			if terr := adapter.ArtifactIDError(harnessID, resp.ID); terr != nil {
				return errorResult(terr.Error())
			}
			if art, perr := manifest.ResolveArtifact(src.ArtifactBytes, src.SkillBytes); perr == nil {
				if terr := adapter.TranslationError(harnessID, art); terr != nil {
					return errorResult(terr.Error())
				}
			}
			// §13.8: child span for the §6.7 adapter translation stage.
			adaptCtx, adaptSpan := tracing.Tracer().Start(s.reqCtx(), "adapter.translate")
			out, err := a.Adapt(adaptCtx, src)
			adaptSpan.End()
			if err != nil {
				return errorResult("adapter: " + err.Error())
			}
			// §6.6 step 4 — run the configured MaterializationHook chain
			// over the adapter output before the atomic write. Hooks may
			// rewrite or drop files and emit warnings; the chain is a no-op
			// when none are configured and runs whether or not an adapter
			// translated (harness: none still produces the canonical layout).
			hookCtx, merr := hookManifest(s.hooks, src.ArtifactBytes, src.SkillBytes, resp.Version)
			if merr != nil {
				return errorResult("materialize.hook_failed: " + merr.Error())
			}
			hookedOut, hookWarnings, herr := hook.Run(s.reqCtx(), s.hooks, hookCtx, out)
			if herr != nil {
				return errorResult("materialize.hook_failed: " + herr.Error())
			}
			warnings = append(warnings, hookWarnings...)
			out = hookedOut
			// §13.8: child span for the §6.6 materialization write stage.
			_, matSpan := tracing.Tracer().Start(s.reqCtx(), "materialize")
			ownWarnings, werr := s.writeOwned(s.reqCtx(), root, resp.ID, a, src, out)
			matSpan.End()
			warnings = append(warnings, ownWarnings...)
			if werr != nil {
				return ownershipResult(werr, resp.ID)
			}
			for _, f := range out {
				materialized = append(materialized, filepath.Join(root, filepath.FromSlash(f.Path)))
			}
		}
		// §4.4.1 — when the artifact requests a sandbox_profile whose
		// baseline Podium ships (seccomp-strict), deliver that baseline
		// alongside the materialized files so a host with sandbox
		// capability can honor it. The sandbox gate above has already
		// confirmed the host honors (or was told to ignore) the profile.
		if p, ok, err := materialize.WriteSandboxProfile(root, profile); err != nil {
			return materializeFailure(err)
		} else if ok {
			materialized = append(materialized, p)
		}
	}

	result := map[string]any{
		"id":              resp.ID,
		"type":            resp.Type,
		"version":         resp.Version,
		"content_hash":    resp.ContentHash,
		"manifest_body":   resp.ManifestBody,
		"materialized_at": materialized,
	}
	addDeprecationMembers(result, resp)
	addLayerMembers(result, resp)
	// §4.7.11: a failure of the attestation check under warn is delivered
	// with its warning text.
	if len(resp.attestationWarnings) > 0 {
		result["attestation_warning"] = strings.Join(resp.attestationWarnings, "; ")
	}
	// §6.6 step 4 — surface any warnings the hook chain emitted alongside the
	// materialized paths so the host sees them without failing the call.
	if len(warnings) > 0 {
		result["warnings"] = warnings
	}
	return result
}

// verifyServedArtifact runs the §6.6 step-1 reconstitution and the §6.6
// step-2 verification on a registry-served response and returns an error
// whose message leads with the §6.10 code the caller returns.
// deliverLoadArtifact and the §5.0 resources mirror both call it, so neither
// path can serve bytes the other would refuse.
//
// Reconstitution comes first because the delivery record frames the served
// manifest document and every bundled resource: a presigned manifest body and
// each large resource reach resp only through their fetch. The delivery-hash
// comparison then runs before the signature policy. The delivery signature
// attests delivery_hash, so verifying it says nothing about bytes that do not
// reproduce that hash, and running the comparison first makes a record whose
// bytes were altered report materialize.content_hash_mismatch whatever its
// signature, under every policy. A record whose bytes reproduce its hash then
// reports the signature outcome.
//
// Spec: §6.6 step 2, §4.7.9, §4.7.10, §5.0
func (s *mcpServer) verifyServedArtifact(resp *loadArtifactResponse, o deliverOpts) error {
	if err := s.fetchManifestBody(resp, o.manifestRefresh); err != nil {
		return fetchFailure(err)
	}
	if err := s.fetchLargeResources(resp, o.refresh); err != nil {
		return fetchFailure(err)
	}
	check := sign.DeliveryCheck{Policy: s.cfg.verifyPolicy, Verifier: s.cfg.verifier}
	if err := check.Verify(s.reqCtx(), deliveryRecordOf(*resp), resp.DeliveryHash, resp.DeliverySignature); err != nil {
		return err
	}
	// §4.7.11: the request binding, the well-formed rule, and the
	// attestation check run after the delivery check and before anything
	// of the record is cached, returned, or written.
	return s.attestationCheck(resp, requestOf(*resp, o))
}

// fetchFailure maps a §6.6 step-1 fetch error to its §6.10 code. A fetched
// body that does not match its link's content hash fails the §4.7.10 step 6
// check and reports materialize.content_hash_mismatch, as every other
// consumer reports it; every other fetch error reports materialize.fetch_failed.
//
// Spec: §4.7.10, §6.6 step 1
func fetchFailure(err error) error {
	if errors.Is(err, version.ErrLinkedHashMismatch) {
		return fmt.Errorf("materialize.content_hash_mismatch: %w", err)
	}
	return fmt.Errorf("materialize.fetch_failed: %w", err)
}

// deliveryRecordOf builds the §4.7.10 delivery record of resp as the consumer
// holds it after reconstitution. The record frames the served fields
// themselves: the served frontmatter (the synthesized document for a skill
// with no ARTIFACT.md), the served manifest body, the served SKILL.md, and the
// top-level sensitivity rather than any value parsed from the frontmatter, so
// every byte the consumer returns or materializes is covered. A large resource
// contributes the content hash its link carries and an inline resource the
// digest of its body, through version.ResourceHashes. A version 3 record also
// frames the content digest and, by the same membership rule, each large
// resource's link content digest, even an empty one, and the SHA-384 digest of
// every other body. fetchLargeResources merges each fetched body into
// resp.Resources, so the link value must win over the digest of that body:
// the registry framed the link value.
//
// Spec: §4.7.10
func deliveryRecordOf(resp loadArtifactResponse) version.DeliveryRecord {
	linkHashes := make(map[string]string, len(resp.LargeResources))
	linkDigests := make(map[string]string, len(resp.LargeResources))
	for path, link := range resp.LargeResources {
		linkHashes[path] = link.ContentHash
		linkDigests[path] = link.ContentDigest
	}
	rec := version.DeliveryRecord{
		RecordVersion:    resp.RecordVersion,
		ID:               resp.ID,
		Version:          resp.Version,
		Type:             resp.Type,
		ContentHash:      resp.ContentHash,
		Sensitivity:      resp.Sensitivity,
		ArtifactRevision: resp.ArtifactRevision,
		Frontmatter:      resp.Frontmatter,
		ManifestBody:     resp.ManifestBody,
		SkillRaw:         resp.SkillRaw,
		Resources:        version.ResourceHashes(resourcesAsBytes(resp.Resources), linkHashes),
	}
	// Spec: §4.7.10 — only a version 3 record frames the layer and the
	// digests.
	if resp.RecordVersion == version.DeliveryRecordV3 {
		rec.Layer = resp.Layer
		rec.ContentDigest = resp.ContentDigest
		rec.ResourceDigests = version.ResourceDigests(resourcesAsBytes(resp.Resources), linkDigests)
	}
	return rec
}

// hookManifest returns the manifest the configured hooks receive (§6.6): the
// ARTIFACT.md frontmatter decoded as YAML data, with the fields §4.3.4
// resolves for a skill replaced by their resolved values. With no hook
// configured nothing reads it, so it decodes nothing. A manifest that does
// not decode is an error rather than a nil map, because a hook that decides
// policy from the frontmatter would otherwise run without it; a workspace
// overlay artifact, to which no ingest rule applies (§6.4), and a version
// stored before ingest refused such frontmatter can carry one.
//
// Spec: §6.6
func hookManifest(hooks []hook.Hook, artifactMD, skillMD []byte, served string) (map[string]any, error) {
	if len(hooks) == 0 {
		return nil, nil
	}
	m, err := manifest.HookManifest(artifactMD, skillMD, served)
	if err != nil {
		return nil, fmt.Errorf("the manifest does not decode for the hooks: %w", err)
	}
	return m, nil
}

// overlayVersion is the version the workspace overlay serves for rec, which
// is empty for a record with no parsed artifact.
func overlayVersion(rec *filesystem.ArtifactRecord) string {
	if rec.Artifact == nil {
		return ""
	}
	return rec.Artifact.Version
}

// materializeTargetsHarness reports whether the artifact whose full
// ARTIFACT.md is in frontmatter should materialize for harnessID, per
// §4.3 target_harnesses. Frontmatter that fails to parse (it already
// passed ingest) defaults to targeting every harness so a parse quirk
// never silently suppresses a write.
func materializeTargetsHarness(frontmatter, harnessID string) bool {
	a, err := manifest.ParseArtifact([]byte(frontmatter))
	if err != nil || a == nil {
		return true
	}
	return manifest.TargetsHarness(a.TargetHarnesses, harnessID)
}

// harnessFromArgs returns args["harness"] as a string when set,
// otherwise the deployment default.
func harnessFromArgs(defaultID string, args map[string]any) string {
	if h, ok := args["harness"].(string); ok && h != "" {
		return h
	}
	return defaultID
}

// argString returns args[key] as a string, or "" when absent or not a
// string. Used to record a meta-tool's target in the local audit event.
func argString(args map[string]any, key string) string {
	if v, ok := args[key].(string); ok {
		return v
	}
	return ""
}

// loadArtifactFromOverlay produces a load_artifact response from a
// workspace overlay record, bypassing the registry per §6.4. The served
// content hash is the §4.7.6 canonical hash over the whole overlay
// package, computed the way the registry computes it. The overlay
// populates no §6.5 content cache, so the registry-served path stays the
// single writer of a bucket under that key.
func (s *mcpServer) loadArtifactFromOverlay(rec *filesystem.ArtifactRecord, args map[string]any) any {
	// §5: an overlay mcp-server artifact is refused as a registry-served one
	// is, before the audit event or any write.
	if rec.Artifact != nil && hiddenFromBridge(string(rec.Artifact.Type)) {
		return bridgeNotFound(rec.ID)
	}
	// §4.7.6: the overlay's served content_hash is the canonical serialization
	// of the whole package, the same value the registry would store for it, so
	// it moves when SKILL.md or a bundled resource changes and a promoted
	// overlay names the package by the digest the registry names it by.
	contentHash := "sha256:" + version.CanonicalContentHash(rec.AuthoredBytes, rec.SkillBytes, rec.Resources)

	resp := loadArtifactResponse{
		ID:          rec.ID,
		ContentHash: contentHash,
		Frontmatter: string(rec.ArtifactBytes),
		Layer:       layerid.Reserved,
		Resources:   resourcesAsStrings(rec.Resources),
	}
	if rec.Artifact != nil {
		resp.Type = string(rec.Artifact.Type)
		resp.Version = rec.Artifact.Version
		resp.ManifestBody = rec.Artifact.Body
		// Spec: §4.3.4, §4.4, §6.4 — a skill's manifest body is its SKILL.md
		// prose, the value ingest stores and the registry serves for the same
		// package. A skill's ARTIFACT.md has no prose body (at most a pointer
		// comment), so serving it would hand the agent different content for
		// an overlay load than for a registry load.
		if rec.Artifact.Type == manifest.TypeSkill && rec.Skill != nil {
			resp.ManifestBody = rec.Skill.Body
		}
	}
	// §8.1 / §8.2: the overlay load path emits its own artifact.loaded event,
	// matching the registry-served path (deliverLoadArtifact), so an overlay
	// artifact's audit_redact directive is honored on the local sink too.
	s.auditLoadArtifact(resp.ID, resp.Frontmatter, harnessFromArgs(s.cfg.harness, args))
	materialized := []string{}
	var warnings []string
	root := destFromArgs(args)
	if root == "" {
		root = s.cfg.materializeRoot
	}
	// §5.1: absolutize the root so the overlay path returns absolute
	// materialized_at entries, matching the registry-served path.
	root = absMaterializeRoot(root)
	if root != "" {
		harnessID := s.cfg.harness
		if h, ok := args["harness"].(string); ok && h != "" {
			harnessID = h
		}
		a, err := s.adapters.Get(harnessID)
		if err != nil {
			return errorResult("config.unknown_harness: " + err.Error())
		}
		// §4.3 target_harnesses: an overlay artifact that opts out of
		// this harness is not written; the response still carries its
		// manifest body. A record without a parsed artifact targets all.
		targets := rec.Artifact == nil || manifest.TargetsHarness(rec.Artifact.TargetHarnesses, harnessID)
		if targets {
			// §6.9 guard: refuse to materialize a field the selected
			// harness cannot translate (a §6.7.1 ✗ cell), or an ID that
			// holds a control character (§4.2).
			if terr := adapter.ArtifactIDError(harnessID, rec.ID); terr != nil {
				return errorResult(terr.Error())
			}
			if rec.Artifact != nil {
				if terr := adapter.TranslationError(harnessID, rec.Artifact); terr != nil {
					return errorResult(terr.Error())
				}
			}
			src := adapter.Source{
				ArtifactID:    rec.ID,
				ArtifactBytes: rec.ArtifactBytes,
				SkillBytes:    rec.SkillBytes,
				Resources:     rec.Resources,
			}
			out, err := a.Adapt(context.Background(), src)
			if err != nil {
				return errorResult("adapter: " + err.Error())
			}
			// §6.6 step 4 — the hook chain runs on the overlay path too, so
			// the workspace-overlay layer is subject to the same per-file
			// rewrite/drop contract as a registry-served artifact.
			hookCtx, merr := hookManifest(s.hooks, rec.ArtifactBytes, rec.SkillBytes, overlayVersion(rec))
			if merr != nil {
				return errorResult("materialize.hook_failed: " + merr.Error())
			}
			hookedOut, hookWarnings, herr := hook.Run(context.Background(), s.hooks, hookCtx, out)
			if herr != nil {
				return errorResult("materialize.hook_failed: " + herr.Error())
			}
			warnings = append(warnings, hookWarnings...)
			out = hookedOut
			ownWarnings, werr := s.writeOwned(context.Background(), root, rec.ID, a, src, out)
			warnings = append(warnings, ownWarnings...)
			if werr != nil {
				return ownershipResult(werr, rec.ID)
			}
			for _, f := range out {
				materialized = append(materialized, filepath.Join(root, filepath.FromSlash(f.Path)))
			}
		}
	}
	result := map[string]any{
		"id":              resp.ID,
		"type":            resp.Type,
		"version":         resp.Version,
		"content_hash":    resp.ContentHash,
		"manifest_body":   resp.ManifestBody,
		"layer":           resp.Layer,
		"materialized_at": materialized,
	}
	if len(warnings) > 0 {
		result["warnings"] = warnings
	}
	return result
}

// addDeprecationMembers copies the §7.2 deprecation members the registry
// returned into a load_artifact result, each only when set, so the model reads
// the §4.7.4 warning and the upgrade target in the tool output.
//
// Spec: §5 (Deprecation in the load_artifact result), §4.7.4
func addLayerMembers(result map[string]any, resp loadArtifactResponse) {
	if resp.Layer != "" {
		result["layer"] = resp.Layer
	}
	if len(resp.Overrides) > 0 {
		result["overrides"] = resp.Overrides
	}
}

func addDeprecationMembers(result map[string]any, resp loadArtifactResponse) {
	if resp.Deprecated {
		result["deprecated"] = true
	}
	if resp.ReplacedBy != "" {
		result["replaced_by"] = resp.ReplacedBy
	}
	if resp.DeprecationWarning != "" {
		result["deprecation_warning"] = resp.DeprecationWarning
	}
}

func resourcesAsStrings(in map[string][]byte) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = string(v)
	}
	return out
}

// loadArtifactResponse is the consumer's form of a registry
// /v1/load_artifact response. A served body reaches it only through
// version.ParseLoadResponse and applyServed, never through struct decoding,
// because the §4.7.10 procedure reads members by exact name. The JSON tags
// serve the refresh closures alone, which read fresh link URLs.
type loadArtifactResponse struct {
	// ETag is the entity tag of the registry response this record came
	// from, which the cache keeps with the record and sends back as
	// If-None-Match (§7.2). It is no member of the body.
	ETag        string `json:"-"`
	ID          string `json:"id"`
	Type        string `json:"type"`
	Version     string `json:"version"`
	ContentHash string `json:"content_hash"`
	// ContentDigest is the content digest a version 3 record frames, empty
	// for a version 2 record (§4.7.10).
	ContentDigest string `json:"content_digest,omitempty"`
	ManifestBody  string `json:"manifest_body"`
	Frontmatter   string `json:"frontmatter"`
	// SkillRaw is the verbatim SKILL.md for a type: skill artifact (§4.3.4),
	// delivered so materialization reproduces the authored skill file exactly
	// rather than reconstructing it from ARTIFACT.md frontmatter plus body.
	SkillRaw string `json:"skill_raw,omitempty"`
	// Layer is the layer of the served copy: the layer a version 3 record
	// frames, which the delivery hash covers, or the layer member of a
	// version 2 body, which lies outside the record. RecordVersion is the
	// record version the body carries, 2 or 3, and Overrides the §7.2
	// overrides member, outside the record.
	Layer         string   `json:"layer,omitempty"`
	RecordVersion int      `json:"-"`
	Overrides     []string `json:"overrides,omitempty"`
	Sensitivity   string   `json:"sensitivity,omitempty"`
	// Resources holds the decoded inline resource bodies. applyServed fills it
	// from version.ParseLoadResponse, which decodes resources_base64 values, and
	// fetchLargeResources merges each fetched large resource into it.
	Resources      map[string]string            `json:"resources,omitempty"`
	LargeResources map[string]largeResourceLink `json:"large_resources,omitempty"`
	// ManifestBodyURL delivers the canonical manifest document via a
	// presigned object-store URL when it exceeds the §4.2 inline cutoff
	// (§6.6). When set, the inline ManifestBody and the canonical-document
	// field (Frontmatter, or SkillRaw for a skill) arrive empty;
	// deliverLoadArtifact fetches the URL in §6.6 step 1 and reconstitutes
	// them before any policy gate or the delivery-hash check. Nil for a
	// below-cutoff body delivered inline.
	ManifestBodyURL *largeResourceLink `json:"manifest_body_url,omitempty"`
	// DeliveryHash is the registry's §4.7.10 digest over the record this
	// response delivers, which sign.DeliveryCheck.Verify recomputes. DeliverySignature
	// is the registry's signature over it, which the §4.7.9 policy governs.
	DeliveryHash      string `json:"delivery_hash"`
	DeliverySignature string `json:"delivery_signature,omitempty"`
	// ArtifactRevision is the §4.7.10 ingest time of the served version,
	// which the delivery record frames after the sensitivity.
	ArtifactRevision string `json:"artifact_revision"`
	// Deprecated, ReplacedBy, and DeprecationWarning are the §7.2 deprecation
	// members, outside the delivery record, which the load_artifact result
	// passes to the model (§5).
	Deprecated         bool   `json:"deprecated,omitempty"`
	ReplacedBy         string `json:"replaced_by,omitempty"`
	DeprecationWarning string `json:"deprecation_warning,omitempty"`
	// Attestations is the raw attestations member of the response, which
	// the §4.7.11 attestation check reads and the cache keeps with the
	// record; nil when the response carried none.
	Attestations json.RawMessage `json:"-"`
	// attestationWarnings are the warning texts the attestation check
	// reported under warn, which the load result carries in its
	// attestation_warning member.
	attestationWarnings []string
}

// largeResourceLink mirrors the registry's per-resource link. The
// MCP server fetches the URL during materialization, retrying on
// 403/expired (§6.6 step 1) up to three times. The field is named
// presigned_url to match the §7.6.2 wire example and the registry's
// load_artifact response.
type largeResourceLink struct {
	URL         string `json:"presigned_url"`
	ContentHash string `json:"content_hash"`
	// ContentDigest is the content_digest of a link of a version 3
	// response, empty for a version 2 response (§4.7.10 step 2).
	ContentDigest string `json:"content_digest,omitempty"`
	Size          int64  `json:"size"`
	ContentType   string `json:"content_type,omitempty"`
}

// enforceSandboxPolicy applies the §4.4.1 sandbox-profile gate.
// Default behavior:
//
//   - sandbox_profile=unrestricted (or omitted): always allow.
//   - sandbox_profile=other and host supports it: allow.
//   - sandbox_profile=other and host doesn't support it: refuse,
//     unless ignoreSandbox is set, in which case warn loudly and
//     allow.
//
// The legacy enforceSandbox flag is preserved for callers that
// want strict enforcement even for unrestricted profiles, but the
// spec says hosts MUST refuse a non-unrestricted profile by
// default — that's the new minimum.
func (s *mcpServer) enforceSandboxPolicy(resp loadArtifactResponse) error {
	a, err := manifest.ParseArtifact([]byte(resp.Frontmatter))
	if err != nil {
		// Fail closed: malformed frontmatter is a refusal.
		return fmt.Errorf("parse frontmatter: %v", err)
	}
	profile := string(a.SandboxProfile)
	if profile == "" {
		profile = string(manifest.SandboxUnrestricted)
	}
	if profile == string(manifest.SandboxUnrestricted) {
		return nil
	}
	for _, supported := range s.cfg.hostSandboxes {
		if supported == profile {
			return nil
		}
	}
	if s.cfg.ignoreSandbox {
		// §4.4.1 — explicit override: log loudly so operators see
		// the violation in the audit trail.
		fmt.Fprintf(os.Stderr,
			"WARN: PODIUM_IGNORE_SANDBOX bypassing sandbox check — artifact %s wants sandbox_profile=%s; host supports %v\n",
			resp.ID, profile, s.cfg.hostSandboxes)
		return nil
	}
	return fmt.Errorf("artifact requires sandbox_profile=%s; host supports %v",
		profile, s.cfg.hostSandboxes)
}

// sandboxProfileOf returns the sandbox_profile declared in the frontmatter,
// defaulting to unrestricted when absent or unparseable. Used to decide
// whether a shipped baseline profile (seccomp-strict) must be delivered.
func sandboxProfileOf(frontmatter string) string {
	a, err := manifest.ParseArtifact([]byte(frontmatter))
	if err != nil || a == nil || a.SandboxProfile == "" {
		return string(manifest.SandboxUnrestricted)
	}
	return string(a.SandboxProfile)
}

// enforceRuntimePolicy applies the §4.4.1 runtime_requirements gate. The
// host advertises its capabilities via PODIUM_HOST_PYTHON,
// PODIUM_HOST_NODE, and PODIUM_HOST_PACKAGES; an artifact that declares a
// requirement the host cannot satisfy is refused at load time with
// materialize.runtime_unavailable. The returned error already carries
// that code (it wraps materialize.ErrRuntimeUnavailable).
//
// The gate is active only once the host opts in by advertising at least
// one capability, or by setting PODIUM_ENFORCE_RUNTIME_REQUIREMENTS. An
// unconfigured host surfaces runtime_requirements to the caller without
// refusing, matching the spec's "where supported" framing: a host that
// cannot evaluate its own capabilities does not gate. This mirrors the
// sandbox gate, whose host capabilities default to unrestricted.
func (s *mcpServer) enforceRuntimePolicy(resp loadArtifactResponse) error {
	a, err := manifest.ParseArtifact([]byte(resp.Frontmatter))
	if err != nil {
		// Fail closed: malformed frontmatter is a refusal.
		return fmt.Errorf("%w: parse frontmatter: %v", materialize.ErrRuntimeUnavailable, err)
	}
	if a.RuntimeRequirements == nil {
		return nil
	}
	if !s.runtimeGateActive() {
		return nil
	}
	if s.cfg.ignoreRuntime {
		// §4.4.1 — explicit override: log loudly so operators see the
		// bypass in the audit trail.
		fmt.Fprintf(os.Stderr,
			"WARN: PODIUM_IGNORE_RUNTIME_REQUIREMENTS bypassing runtime check — artifact %s declares runtime_requirements; host advertises python=%q node=%q packages=%v\n",
			resp.ID, s.cfg.hostPython, s.cfg.hostNode, s.cfg.hostPackages)
		return nil
	}
	return materialize.CheckRuntimeRequirements(
		runtimeRequirementsMap(a.RuntimeRequirements),
		materialize.HostCapabilities{
			Python:         s.cfg.hostPython,
			Node:           s.cfg.hostNode,
			SystemPackages: s.cfg.hostPackages,
		},
	)
}

// runtimeGateActive reports whether the host has opted into runtime
// capability gating, either by advertising a capability or by the
// explicit enforce flag.
func (s *mcpServer) runtimeGateActive() bool {
	return s.cfg.enforceRuntime ||
		s.cfg.hostPython != "" ||
		s.cfg.hostNode != "" ||
		len(s.cfg.hostPackages) > 0
}

// runtimeRequirementsMap converts the typed manifest requirements into
// the map[string]any CheckRuntimeRequirements consumes. system_packages
// is carried as []string, which the check handles directly (and now also
// when it arrives as []any).
func runtimeRequirementsMap(r *manifest.RuntimeRequirements) map[string]any {
	if r == nil {
		return nil
	}
	m := map[string]any{}
	if r.Python != "" {
		m["python"] = r.Python
	}
	if r.Node != "" {
		m["node"] = r.Node
	}
	if len(r.SystemPackages) > 0 {
		m["system_packages"] = r.SystemPackages
	}
	return m
}

// splitCSV splits a comma-separated env-var value into trimmed
// non-empty entries.
func splitCSV(s string) []string {
	out := []string{}
	cur := ""
	flush := func() {
		t := strings.TrimSpace(cur)
		if t != "" {
			out = append(out, t)
		}
		cur = ""
	}
	for _, r := range s {
		if r == ',' {
			flush()
			continue
		}
		cur += string(r)
	}
	flush()
	return out
}

// resolveVerifier resolves the §4.7.9 verification material for the policy
// and provider name. A name other than registry-managed or noop refuses with
// config.invalid under every policy, before any material is read:
// sigstore-keyless is refused there too, because every delivery signature
// the bridge verifies is registry-managed (§4.7.10). Under never no material
// is resolved and the verifier is nil. noop under an enforcing policy refuses
// because it verifies nothing, and registry-managed refuses with
// config.signature_provider_unavailable when its key set does not resolve.
//
// Spec: §4.7.9, §4.7.10, §6.2, §6.9.
func resolveVerifier(policy sign.VerificationPolicy, name string) (sign.Provider, error) {
	switch name {
	case "noop", "registry-managed":
	default:
		return nil, fmt.Errorf("config.invalid: PODIUM_SIGNATURE_PROVIDER %q is not a podium-mcp provider; want registry-managed or noop (every delivery signature is registry-managed; sigstore-keyless applies to podium sign and podium verify only)", name)
	}
	if policy == sign.PolicyNever {
		return nil, nil
	}
	if name == "noop" {
		return nil, fmt.Errorf("config.signature_provider_unavailable: PODIUM_SIGNATURE_PROVIDER=noop verifies no signature and PODIUM_VERIFY_SIGNATURES=%s requires verification; select registry-managed, or set PODIUM_VERIFY_SIGNATURES=never", policy)
	}
	return sign.ResolveVerifier(policy, os.Getenv("PODIUM_SIGNATURE_VERIFY_KEY"), os.Getenv("PODIUM_SIGN_KEY_PATH"))
}

func resourcesAsBytes(in map[string]string) map[string][]byte {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string][]byte, len(in))
	for k, v := range in {
		out[k] = []byte(v)
	}
	return out
}

func synthesizeSkillMD(r loadArtifactResponse) string {
	// spec: §4.3.4 / §11 — the registry delivers the verbatim SKILL.md in
	// skill_raw, so the materialized skill file is byte-identical to the
	// authored source. The authored SKILL.md frontmatter (name, description,
	// compatibility, allowed-tools, …) cannot be reconstructed from
	// ARTIFACT.md frontmatter plus body, so prefer the raw bytes.
	if r.SkillRaw != "" {
		return r.SkillRaw
	}
	return r.Frontmatter + r.ManifestBody
}

// newRegistryRequest builds an authenticated registry request for the given
// method and path, encoding args as query parameters and attaching the §6.3
// credential, tenant, and session-correlation headers. Shared by fetchJSON and
// the §6.5 HEAD revalidation path.
func (s *mcpServer) newRegistryRequest(method, path string, args map[string]any) (*http.Request, error) {
	u, err := url.Parse(s.cfg.registry + path)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	for k, v := range args {
		// `harness` is a per-call override consumed locally; do not
		// forward to the registry since it is not a registry-side
		// argument.
		if k == "harness" {
			continue
		}
		// §7.2: an empty layer is treated as absent, so none is sent.
		if k == "layer" && argLayer(args) == "" {
			continue
		}
		// §7.2: attestation_outcome filters the registry's HTTP search, and
		// the search_artifacts meta-tool declares no such argument, so a
		// host that sends one gets the search §5 states rather than a
		// filtered registry stream fused with unfiltered overlay hits.
		if k == "attestation_outcome" {
			continue
		}
		q.Set(k, fmt.Sprintf("%v", v))
	}
	// §3.3 / §4.7.6 — correlate every meta-tool call in this bridge
	// process under one session_id so the registry resolves `latest`
	// consistently and can observe search-to-load within the session.
	// This is what backs the advertised sessionCorrelation capability
	// (§5). A host that passed its own session_id argument keeps it.
	if sid := s.effectiveSessionID(args); sid != "" {
		q.Set("session_id", sid)
	} else {
		q.Del("session_id")
	}
	u.RawQuery = q.Encode()
	// §13.8: build on the in-flight call's trace context so the otelhttp
	// transport injects W3C trace-context headers and the round-trip span
	// parents under the call's root span.
	req, err := http.NewRequestWithContext(s.reqCtx(), method, u.String(), nil)
	if err != nil {
		return nil, err
	}
	// §6.3: attach the caller credential per the selected identity
	// provider — the injected session token, or an oauth-device-code token
	// (cached in the keychain, acquired via the device flow on first use).
	// §6.10: an identity provider that refuses to issue the credential is a
	// credentialError; one the bridge cannot reach is returned as is, which
	// isRegistryUnreachable reads as the §7.4 degraded network.
	tok, err := s.callBearerToken()
	if err != nil {
		if idpRefused(err) {
			return nil, &credentialError{err: err}
		}
		return nil, err
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	// §6.3 PODIUM_TENANT_ID: forwards the tenant context to the
	// registry on every request so multi-tenant deployments can
	// route without parsing the JWT.
	if s.cfg.tenantID != "" {
		req.Header.Set("X-Podium-Tenant", s.cfg.tenantID)
	}
	// §7.2.2: name the client software on every control-plane request.
	req.Header.Set(audit.ClientHeader, s.client(s.callHarness(path, args)).Header())
	// Spec: §4.7.10 (Record version negotiation) — every load names the
	// highest delivery record version this build implements, on GET and HEAD
	// alike, so a HEAD computes the entity tag of the record version a GET
	// would serve. A registry before 0.8.0 ignores the header and serves
	// version 2.
	if path == "/v1/load_artifact" {
		req.Header.Set(deliveryRecordHeader, version.DeliveryRecordHeaderValue())
	}
	// Spec: §8.1 — a call with no span context sends its generated trace ID
	// here, so the registry's audit record shares it; a call with one sends
	// it in the traceparent the otelhttp transport injects.
	if s.callTraceID != "" {
		req.Header.Set(audit.TraceIDHeader, s.callTraceID)
	}
	return req, nil
}

// contentHashETag formats a cached content hash as the strong HTTP ETag the
// registry publishes (a quoted opaque string) so it can be sent back as an
// If-None-Match validator. spec: §12. An empty hash yields an empty string so
// the caller omits the header.
func contentHashETag(contentHash string) string {
	if contentHash == "" {
		return ""
	}
	return `"` + contentHash + `"`
}

// fetchJSONConditional makes an authenticated GET against the registry,
// optionally sending an If-None-Match validator. spec: §12 ETag caching of
// immutable artifact versions — when the bridge already holds the content for
// a resolved (id, version) it sends the content-hash ETag as If-None-Match;
// the registry answers 304 Not Modified when the artifact is unchanged, which
// the bridge serves from its content-addressed cache. notModified is true on a
// 304 (body is nil); otherwise the decoded body and any error are returned as
// for fetchJSON, with the entity tag of a 2xx response.
//
// scope is the §6.5 resolution-cache scope of the credential the request
// sent, which the caller records the answer under.
func (s *mcpServer) fetchJSONConditional(path string, args map[string]any, ifNoneMatch string) (body []byte, etag string, notModified bool, scope callScope, err error) {
	req, err := s.newRegistryRequest("GET", path, args)
	if err != nil {
		return nil, "", false, callScope{}, err
	}
	scope = s.scopesOf(req)
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	client := s.http
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", false, callScope{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotModified {
		// §12: the registry confirmed the cached content hash is current.
		_, _ = io.Copy(io.Discard, resp.Body)
		s.recordSuccess(time.Now())
		return nil, resp.Header.Get("ETag"), true, scope, nil
	}
	body, err = io.ReadAll(resp.Body)
	if err != nil {
		return nil, "", false, callScope{}, err
	}
	if resp.StatusCode >= 400 {
		return body, "", false, callScope{}, parseRegistryError(resp.StatusCode, body)
	}
	s.recordSuccess(time.Now())
	return body, resp.Header.Get("ETag"), false, scope, nil
}

// fetchJSON makes an authenticated GET against the registry and returns
// the response body.
func (s *mcpServer) fetchJSON(path string, args map[string]any) ([]byte, error) {
	req, err := s.newRegistryRequest("GET", path, args)
	if err != nil {
		return nil, err
	}
	client := s.http
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		// §6.10: decode the registry's structured envelope so the
		// namespaced code, details, retryable, and suggested_action
		// survive to the MCP client instead of collapsing into an
		// opaque "HTTP <status>: <body>" string.
		return body, parseRegistryError(resp.StatusCode, body)
	}
	// §13.9: a 2xx response is a successful registry call; stamp it so
	// the health tool can report the last-successful-call timestamp.
	s.recordSuccess(time.Now())
	return body, nil
}

// deprecationWarningHeader is the §7.2 header a registry HEAD revalidation
// carries when the load returns a §4.7.4 deprecation warning.
const deprecationWarningHeader = "X-Podium-Deprecation-Warning"

// deliveryRecordHeader is the §7.2 request header that selects the delivery
// record version.
const deliveryRecordHeader = "X-Podium-Delivery-Record"

// headETag issues an authenticated HEAD against the registry to revalidate a
// cached resolution without downloading the manifest body or presigning
// resources (§6.5 always-revalidate). It returns the full entity tag the
// registry computes for the requested load, which the caller compares with
// the tag the resolution entry of the reference stores; an empty tag
// confirms nothing.
//
// Spec: §6.5 (Resolution cache), §7.2 (Response caching)
func (s *mcpServer) headETag(path string, args map[string]any) (tag string, scope callScope, err error) {
	req, err := s.newRegistryRequest(http.MethodHead, path, args)
	if err != nil {
		return "", callScope{}, err
	}
	scope = s.scopesOf(req)
	client := s.http
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", callScope{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode >= 400 {
		return "", callScope{}, fmt.Errorf("HEAD %s: status %d", path, resp.StatusCode)
	}
	s.recordSuccess(time.Now())
	// Spec: §6.5, §7.2 — a HEAD that reports a deprecation warning does not
	// confirm the cached record, which may not carry it, so no hash is
	// returned and the caller fetches the artifact.
	if resp.Header.Get(deprecationWarningHeader) != "" {
		return "", scope, nil
	}
	return resp.Header.Get("ETag"), scope, nil
}

// proxyGet forwards a GET meta-tool call to the registry. spec: §12 — the
// "Registry as a single point of failure for hosts" mitigation states that a
// fresh load_domain / search_domains / search_artifacts "returns an explicit
// 'offline' status that hosts can surface." When the registry is unreachable
// (a transport-level failure rather than a structured >=400 response), the
// bridge returns a result carrying status "offline" merged with `offline`
// (e.g. an empty `results` list for search_domains) instead of an error, so
// the host can distinguish a transient outage from a request rejection. A
// structured registry error still passes through as a §6.10 error envelope.
func (s *mcpServer) proxyGet(path string, args, offline map[string]any) any {
	// §7.4 offline-only: "never contact the registry; structured error if
	// cache miss." The discovery meta-tools keep no content cache (§6.5 caches
	// canonical artifact bytes for load_artifact, not domain trees or search
	// results), so an offline-only call has nothing local to serve and returns
	// the structured offline cache-miss error without opening a connection.
	if s.cfg.cacheMode == "offline-only" {
		return errorResult(errOfflineCacheMiss.Error())
	}
	body, err := s.fetchJSON(path, args)
	if err != nil {
		// §7.4 / §12 degraded network: a transport-level failure (registry
		// unreachable) returns the offline envelope rather than an error, so
		// the host can tell a transient outage from a request rejection.
		// always-revalidate surfaces the explicit "offline" status; offline-first
		// serves silently with no status field (offlineEnvelope honors the mode).
		// The discovery tools have no content cache to fall back to, so the
		// envelope carries no served_from_cache results. A structured >=400
		// response means the registry answered and refused; it passes through as
		// a §6.10 error.
		if isRegistryUnreachable(err) {
			return s.offlineEnvelope(offline)
		}
		return errorResultFrom(err)
	}
	return jsonAny(body)
}

// isRegistryUnreachable reports whether err is a transport-level failure
// reaching the registry (DNS, dial, timeout, connection reset) rather than a
// structured >=400 response. A *registryError means the registry answered, so
// it is reachable. A *credentialError means no request was sent, because the
// caller's credential could not be obtained, so it is no outage either
// (§6.10 auth.token_expired). Anything else is treated as the registry being
// unreachable.
// spec: §12 — the offline status the discovery/search meta-tools surface
// during a transient outage.
func isRegistryUnreachable(err error) bool {
	if err == nil {
		return false
	}
	var re *registryError
	var cred *credentialError
	return !errors.As(err, &re) && !errors.As(err, &cred)
}

// offlineResult builds the §12 offline status envelope, merging any
// tool-specific keys (e.g. an empty `results` list) over the base status.
func offlineResult(extra map[string]any) map[string]any {
	m := map[string]any{"status": "offline"}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

// offlineEnvelope builds the degraded-network result for the discovery and
// search meta-tools, honoring the §7.4 per-mode distinction: always-revalidate
// surfaces the explicit "offline" status hosts can present, while offline-first
// serves cached results "silently" with no status field. The tool-specific
// keys in extra (for example an empty results list) are always carried.
// offline-only never reaches this path; it returns a structured cache-miss
// error before dialing the registry.
func (s *mcpServer) offlineEnvelope(extra map[string]any) map[string]any {
	if s.cfg.cacheMode == "offline-first" {
		m := map[string]any{}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	return offlineResult(extra)
}

func jsonAny(b []byte) any {
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		return errorResult("decode: " + err.Error())
	}
	return out
}

// currentToken reads the injected session token. §6.3.2.1 requires
// the MCP server to read fresh on every call so env-var or file
// rotations take effect at the next request without a restart or
// signal.
func (s *mcpServer) currentToken() string {
	// File source wins when configured; the file is the canonical
	// rotation surface for hosts that can write it with restrictive
	// permissions.
	if s.cfg.sessionTokenFile != "" {
		data, err := os.ReadFile(s.cfg.sessionTokenFile)
		if err == nil {
			return strings.TrimSpace(string(data))
		}
	}
	// Env var: re-read at call time so rotations land on the next
	// registry call without requiring SIGHUP.
	tokenSource := os.Getenv("PODIUM_SESSION_TOKEN_ENV")
	if tokenSource == "" {
		tokenSource = "PODIUM_SESSION_TOKEN"
	}
	if v := os.Getenv(tokenSource); v != "" {
		return strings.TrimSpace(v)
	}
	return strings.TrimSpace(s.cfg.sessionToken)
}

// ----- Content cache -------------------------------------------------------

// contentCache is the §6.5 content cache: maps content_hash -> manifest
// bytes + bundled resources. Content is forever-immutable by definition;
// we never expire entries.
type contentCache struct {
	dir string
	// rename publishes a written record; nil means os.Rename. A test sets
	// it to make publishing fail.
	rename func(oldpath, newpath string) error
}

func newContentCache(dir string) (*contentCache, error) {
	if dir == "" {
		// Cache disabled.
		return &contentCache{}, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("cache dir: %w", err)
	}
	return &contentCache{dir: dir}, nil
}

// put stores content under the cache. Returns nil when the cache is
// disabled.
func (c *contentCache) put(hash, frontmatter, body string, resources map[string]string) error {
	if c.dir == "" || hash == "" {
		return nil
	}
	bucket := filepath.Join(c.dir, sanitizeHash(hash))
	if err := os.MkdirAll(bucket, 0o755); err != nil {
		return err
	}
	// Every file goes through a temporary file in the bucket root and a
	// rename, so a failed or concurrent write never leaves a truncated file
	// that a reader of the bucket would take for the cached content. The
	// temporary files stay out of resources/, which a reader walks whole.
	if err := writeFileAtomicIn(bucket, filepath.Join(bucket, "frontmatter"), []byte(frontmatter)); err != nil {
		return err
	}
	if err := writeFileAtomicIn(bucket, filepath.Join(bucket, "body"), []byte(body)); err != nil {
		return err
	}
	for path, content := range resources {
		dest := filepath.Join(bucket, "resources", filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		if err := writeFileAtomicIn(bucket, dest, []byte(content)); err != nil {
			return err
		}
	}
	return nil
}

// cacheExtras is the bucket-level content beside the base frontmatter and
// body that a cache-served load needs. It is keyed on the content hash, which
// the authored package determines, so two IDs sharing a bucket share it.
type cacheExtras struct {
	// SkillRaw is the verbatim SKILL.md for a skill. The delivery record frames
	// it, and materialization writes it rather than a synthesized SKILL.md.
	SkillRaw string
}

// putExtras persists the cacheExtras side files next to the base
// frontmatter/body. Each file is written only when its field is non-empty.
// Call after put, which created the bucket.
func (c *contentCache) putExtras(hash string, ex cacheExtras) error {
	if c.dir == "" || hash == "" || ex.SkillRaw == "" {
		return nil
	}
	bucket := filepath.Join(c.dir, sanitizeHash(hash))
	return writeFileAtomicIn(bucket, filepath.Join(bucket, "skill_raw"), []byte(ex.SkillRaw))
}

// deliveryFiles is the per-ID part of a verified §4.7.10 delivery record: the
// served document and body, the delivery pair, the served sensitivity, and the
// served version and type.
// Two IDs whose authored packages are byte-identical share one content-hash
// bucket, and their served documents differ in the framed ID and, when they
// pinned different parents, in the merged document itself, so these files
// live under a per-ID directory rather than beside the bucket-level bytes.
type deliveryFiles struct {
	// RecordVersion and Layer are the record version of the cached record
	// and the layer a version 3 record frames, which a cache-served load
	// frames in its delivery check. The members that depend on the
	// caller's view are kept in the scoped resolution entry instead
	// (entryMembers).
	//
	// Spec: §6.5 (Content cache), §4.7.10
	RecordVersion     int
	Layer             string
	Frontmatter       string
	Body              string
	DeliveryHash      string
	DeliverySignature string
	Sensitivity       string
	// ArtifactRevision is the served §4.7.10 ingest time. A cache-served
	// record frames it in the delivery check, so it is cached with the record.
	ArtifactRevision string
	// Version and Type are the served version and type members the delivery
	// record frames. They are cached beside the record rather than read back
	// out of the served document, because an ARTIFACT.md overlay may omit
	// version (§4.3.4).
	//
	// Spec: §6.5, §6.6, §4.7.10
	Version string
	Type    string
	// Attestations is the raw attestations member of the cached response,
	// empty when it carried none. A delivery from the cache re-runs the
	// §4.7.11 check on it.
	//
	// Spec: §4.7.11 (Attestation check), §6.5
	Attestations string
	// ContentDigest is the content digest a version 3 record frames. A
	// cache-served load frames it in its delivery check, so it is cached
	// with the record; a version 3 record cached without one is a miss.
	//
	// Spec: §6.5 (Content cache), §4.7.10
	ContentDigest string
}

// putDelivery writes d as one record of the copy of layerRef and id in the
// bucket for hash: the files of the record go into a directory
// delivery/<deliverySegment(layerRef, id)>/<recordName>/, named by the
// delivery hash and the attestation members, with an id file holding the
// canonical ID verbatim so a reader can refuse a record of another ID, and a
// layer file and a record_version file so a reader can refuse a record of
// another copy. The signature, sensitivity, artifact_revision, version, and
// type files are written even when empty. Call only with a record that
// passed verification.
//
// The record is written into a fresh temporary directory and published with
// one rename, so a reader, in this process or in another one that shares
// the cache directory, sees a record whole or not at all, and two writers
// never mix their files. Publishing removes the other records of the copy,
// so the directory holds the record of the latest write (§6.5 Resolution
// cache); a lookup whose entry names a removed record is a miss.
//
// Spec: §6.5 (Content cache, Resolution cache)
func (c *contentCache) putDelivery(hash, layerRef, id string, d deliveryFiles) error {
	if c.dir == "" || hash == "" {
		return nil
	}
	seg := filepath.Join(c.dir, sanitizeHash(hash), "delivery", deliverySegment(layerRef, id))
	if err := os.MkdirAll(seg, 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(seg, stagingPrefix+"*")
	if err != nil {
		return err
	}
	if err := writeRecordFiles(tmp, id, d); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	name := recordName(d.DeliveryHash, json.RawMessage(d.Attestations))
	if err := c.publishRecord(seg, tmp, name, recordFiles(id, d)); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	pruneRecords(seg, name, time.Now())
	return nil
}

// stagingPrefix starts the name of a directory a writer has not published:
// a record being written, or a published record being replaced. Readers
// never name such a directory, and pruning leaves it to its writer until it
// is older than stagingMaxAge.
const stagingPrefix = ".staging-"

// stagingMaxAge is the age after which a staging directory is taken for the
// leftover of a writer that stopped, and removed.
const stagingMaxAge = 10 * time.Minute

// writeRecordFiles writes the files of the record d of id into dir.
func writeRecordFiles(dir, id string, d deliveryFiles) error {
	for name, content := range recordFiles(id, d) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// recordFileNames are the files of a published record. A writer writes
// every one of them, empty ones included, so a reader that finds one absent
// is reading a record being removed and misses (readDeliveryFiles).
var recordFileNames = []string{
	"record_version", "layer", "id", "frontmatter", "body", "delivery_hash",
	"delivery_signature", "sensitivity", "artifact_revision", "version", "type", "attestations",
	"content_digest",
}

// recordFiles returns the content of each file of the record d of id, keyed
// by the names in recordFileNames.
func recordFiles(id string, d deliveryFiles) map[string]string {
	// A record that names no version is a version 2 record, and only a
	// version 3 record frames a layer and a content digest the directory may
	// keep.
	recordVersion, layer, contentDigest := version.DeliveryRecordV2, "", ""
	if d.RecordVersion == version.DeliveryRecordV3 {
		recordVersion, layer, contentDigest = version.DeliveryRecordV3, d.Layer, d.ContentDigest
	}
	return map[string]string{
		"record_version":     strconv.Itoa(recordVersion),
		"layer":              layer,
		"id":                 id,
		"frontmatter":        d.Frontmatter,
		"body":               d.Body,
		"delivery_hash":      d.DeliveryHash,
		"delivery_signature": d.DeliverySignature,
		"sensitivity":        d.Sensitivity,
		"artifact_revision":  d.ArtifactRevision,
		"version":            d.Version,
		"type":               d.Type,
		"attestations":       d.Attestations,
		"content_digest":     contentDigest,
	}
}

// holdsRecord reports whether dir holds every file of a record with exactly
// the contents files gives.
func holdsRecord(dir string, files map[string]string) bool {
	for name, content := range files {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(b) != content {
			return false
		}
	}
	return true
}

// recordName is the directory name of the record with deliveryHash and the
// attestation members attestations: the hexadecimal SHA-256 digest of the
// two, with the members in compact form, so a lookup finds the record its
// entry confirms by name alone.
//
// Spec: §6.5 (Resolution cache)
func recordName(deliveryHash string, attestations json.RawMessage) string {
	var compact bytes.Buffer
	if len(attestations) > 0 && json.Compact(&compact, attestations) != nil {
		compact.Reset()
		compact.Write(attestations)
	}
	sum := sha256.Sum256([]byte(deliveryHash + "\x00" + compact.String()))
	return hex.EncodeToString(sum[:])
}

// publishRecord renames the written directory tmp to name in seg. A record
// already published under name that holds the same files is kept, and tmp
// is discarded: a rename does not replace a directory that holds files on
// any platform the cache runs on, and moving a record aside fails on
// Windows while another process holds one of its files open. A record
// under name that differs, as one with another signature or one that a
// stopped writer left partly removed, is moved aside first and replaced.
// Two records under one name share their delivery hash, which frames every
// file but the signature, so a reader that reads across the swap reads one
// record's content; between the two renames a reader misses. A concurrent
// writer of the same name can take the slot between them, which is retried
// a bounded number of times.
func (c *contentCache) publishRecord(seg, tmp, name string, files map[string]string) error {
	rename := c.rename
	if rename == nil {
		rename = os.Rename
	}
	final := filepath.Join(seg, name)
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if err = rename(tmp, final); err == nil {
			return nil
		}
		if _, serr := os.Stat(final); serr != nil {
			continue
		}
		if holdsRecord(final, files) {
			_ = os.RemoveAll(tmp)
			return nil
		}
		// tmp is a name MkdirTemp made unique, so the record moved aside
		// takes a name no other writer uses, under the staging prefix.
		aside := tmp + ".replaced-" + strconv.Itoa(attempt)
		if rename(final, aside) == nil {
			defer func() { _ = os.RemoveAll(aside) }()
		}
	}
	return err
}

// pruneRecords removes from seg every entry but the record named keep,
// leaving the staging directories younger than stagingMaxAge to the writers
// that own them. The work is bounded by the entries of one copy's
// directory, which a write leaves at one record and the staging
// directories of concurrent writers. Removal failures are left for a later
// write, since a reader of a record removed or left behind reads a whole
// record or misses.
func pruneRecords(seg, keep string, now time.Time) {
	entries, err := os.ReadDir(seg)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.Name() == keep {
			continue
		}
		if strings.HasPrefix(e.Name(), stagingPrefix) {
			info, err := e.Info()
			if err != nil || now.Sub(info.ModTime()) < stagingMaxAge {
				continue
			}
		}
		_ = os.RemoveAll(filepath.Join(seg, e.Name()))
	}
}

// writeFileAtomic writes data to path through a temporary file in the same
// directory and a rename.
func writeFileAtomic(path string, data []byte) error {
	return writeFileAtomicIn(filepath.Dir(path), path, data)
}

// writeFileAtomicIn is writeFileAtomic with the temporary file in tmpDir,
// which must be on the file system of path so the rename stays atomic.
func writeFileAtomicIn(tmpDir, path string, data []byte) error {
	// The temporary name is short and fixed rather than derived from the
	// target's, so a target whose name is near the file system's limit
	// (255 bytes on the common ones) can still be written.
	tmp, err := os.CreateTemp(tmpDir, ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

// validatorFor returns the If-None-Match value of a revalidation of the
// cached record under hash: tag, the entity tag the resolution entry stores
// (§6.5), or the content-hash entity tag when the entry stores none.
// The registry's tag of a version that carries attestation members covers
// them, so only the stored tag can be answered 304 for such a version. A
// kept tag is sent only in a form the registry writes for hash: a planted
// `*` would be answered 304 whatever the registry now resolves, and a tag
// with a line break would fail the request.
//
// Spec: §7.2
func validatorFor(hash, tag string) string {
	if tagNamesHash(tag, hash) {
		return tag
	}
	return contentHashETag(hash)
}

// tagNamesHash reports whether tag is the entity tag the registry writes for
// a version with content hash hash: "<hash>", or "<hash>+" followed by 32
// lowercase hexadecimal digits.
//
// Spec: §7.2
func tagNamesHash(tag, hash string) bool {
	plain := contentHashETag(hash)
	if plain == "" {
		return false
	}
	if tag == plain {
		return true
	}
	prefix := strings.TrimSuffix(plain, `"`) + "+"
	if !strings.HasPrefix(tag, prefix) || !strings.HasSuffix(tag, `"`) {
		return false
	}
	fp := tag[len(prefix) : len(tag)-1]
	if len(fp) != 32 {
		return false
	}
	for _, c := range fp {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// deliverySegment maps a copy of a canonical artifact ID to the directory
// name its delivery files live under: the lowercase hex SHA-256 of the
// layer component, a NUL byte, and the ID. The layer component is the §4.2
// layer reference of the layer a version 3 record frames, or the reserved
// component for a version 2 record (copyRefOf). Two copies can share a
// content hash and differ in their delivery record, so each keeps its own
// directory. A canonical ID contains "/" and may contain "_", so a
// separator-replacing mapping is not injective, and an encoding that keeps
// the ID's bytes in one path component exceeds the 255-byte component limit
// for a long ID. The digest is one fixed-length component for every input,
// and the id and layer files putDelivery writes resolve the residual
// collision. A directory an earlier release wrote, named by the ID alone, is
// never read.
//
// Spec: §6.5 (Content cache)
func deliverySegment(layerRef, id string) string {
	sum := sha256.Sum256([]byte(layerRef + "\x00" + id))
	return hex.EncodeToString(sum[:])
}

// has reports whether the cache already holds the content_hash. Used
// by future cache-revalidation paths.
func (c *contentCache) has(hash string) bool {
	if c.dir == "" || hash == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(c.dir, sanitizeHash(hash), "frontmatter"))
	return err == nil
}

// sanitizeHash maps a content hash to its on-disk content-bucket name. The
// §6.5 disk-cache layout is `${PODIUM_CACHE_DIR}/<sha256>/`, so the bucket name
// is the bare hex digest with the `sha256:` algorithm prefix stripped.
func sanitizeHash(h string) string {
	out := strings.TrimPrefix(h, "sha256:")
	// Defense-in-depth: never let a separator escape the cache root for a
	// non-sha256 or malformed hash.
	out = strings.ReplaceAll(out, ":", "-")
	out = strings.ReplaceAll(out, "/", "_")
	out = strings.ReplaceAll(out, "..", "_")
	if out == "" {
		// Pathologically empty: hash the empty string so we still
		// produce a stable bucket name.
		h := sha256.Sum256(nil)
		out = hex.EncodeToString(h[:])
	}
	return out
}
