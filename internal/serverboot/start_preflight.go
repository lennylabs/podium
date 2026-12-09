package serverboot

import (
	"errors"
	"fmt"
	"io/fs"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/identity"
	"github.com/lennylabs/podium/pkg/layer/source"
	"github.com/lennylabs/podium/pkg/registry/filesystem"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/tracing"
	"github.com/lennylabs/podium/pkg/webhook"
)

// startPreflight holds what the configuration-alone startup refusals resolve.
// run builds from these values, so the registry uses the value each check
// accepted rather than resolving it a second time.
type startPreflight struct {
	// provider is the §9.1 identity provider selectIdentityProvider built,
	// nil when the configuration selects none.
	provider identity.Provider
	// runtimeKeysPath is PODIUM_RUNTIME_KEYS_PATH, and runtimeKeys the
	// §6.3.2 trusted runtime key set read from it (empty when it is unset).
	runtimeKeysPath string
	runtimeKeys     identity.RuntimeKeyVerifierStore
	// urlPolicy is the §7.3.2 webhook target policy.
	urlPolicy *webhook.URLPolicy
	// scrubber is the §8.2 query-text scrubber, nil when scrubbing is off.
	scrubber *audit.PIIScrubber
}

// preflightStart makes the startup refusals of run that the configuration
// alone decides and that validate does not make. run calls it after validate
// and before it binds its listener, writes the standalone default files,
// opens the metadata store, or loads or generates a signing key, so a start
// it refuses writes nothing. A check may read a file the configuration names,
// such as the runtime key set or the audit headers file, and none writes one.
//
// These checks live here rather than in validate because validate also gates
// the one-shot commands (sign-stored-rows, the layer key migration, and the
// SCIM directory commands), which bind no listener, write no default file,
// and install no identity provider, webhook worker, or tracer.
//
// A refusal that needs the store, the network, or a write stays in run: the
// §13.4 and §13.10 store refusals, the signing and anchor key loads and the
// comparison of two key files that hold one key, the audit file
// destination's open, the bootstrap ingest of a layer path that exists, and
// the oidc-jwt discovery fetch.
//
// Spec: §13.12 (Values the registry refuses)
func preflightStart(cfg *Config) (startPreflight, error) {
	if err := standaloneStrictRefusal(cfg); err != nil {
		return startPreflight{}, err
	}
	// §13.12 signing: the default key path and the store's location decide
	// whether a generated key would share the store's fate.
	if err := refuseUnpersistedSigningKey(cfg); err != nil {
		return startPreflight{}, err
	}
	fileDest, err := auditConfigError(cfg)
	if err != nil {
		return startPreflight{}, err
	}
	if err := sharedAnchorKeyPathError(cfg, fileDest); err != nil {
		return startPreflight{}, err
	}
	scrubber, err := cfg.piiRedaction.BuildScrubber()
	if err != nil {
		return startPreflight{}, fmt.Errorf("pii redaction config: %w", err)
	}
	if err := cfg.declaredLayerEntriesErr(); err != nil {
		return startPreflight{}, err
	}
	if err := cfg.layerPathsErr(); err != nil {
		return startPreflight{}, err
	}
	// The tenant a single-tenant token binds to is known only once the store
	// opens, and no refusal depends on it, so the check passes none.
	if _, err := parseSCIMTokens(envValue("PODIUM_SCIM_TOKENS"), cfg.multiTenant, ""); err != nil {
		return startPreflight{}, err
	}
	urlPolicy, err := webhookURLPolicy(envValue("PODIUM_WEBHOOK_ALLOWED_TARGETS"))
	if err != nil {
		return startPreflight{}, err
	}
	if err := tracing.CheckConfig(); err != nil {
		return startPreflight{}, fmt.Errorf("tracing: %w", err)
	}
	pre := startPreflight{urlPolicy: urlPolicy, scrubber: scrubber}
	if err := pre.resolveIdentity(cfg); err != nil {
		return startPreflight{}, err
	}
	// §13.12 (Evaluation): under cnsa2 every violation the configuration
	// shows refuses the start at once, before the listener binds.
	if err := refuseCryptoProfile(cfg, pre.runtimeKeys.All(), fileDest); err != nil {
		return startPreflight{}, err
	}
	return pre, nil
}

// resolveIdentity reads the runtime key set, builds the selected identity
// provider, and makes the identity refusals the configuration decides: the
// injected-session-token audience and key set, the oidc-jwt issuer scheme and
// audience, and a registered provider that has no request-time verifier.
//
// Spec: §6.3.2, §6.3.3, §13.10, §13.12
func (p *startPreflight) resolveIdentity(cfg *Config) error {
	p.runtimeKeysPath = envValue("PODIUM_RUNTIME_KEYS_PATH")
	keys, err := loadRuntimeKeys(p.runtimeKeysPath)
	if err != nil {
		return err
	}
	p.runtimeKeys = keys
	prov, err := selectIdentityProvider(cfg)
	if err != nil {
		return fmt.Errorf("identity provider %q: %w", cfg.identityProvider, err)
	}
	p.provider = prov
	source := cfg.identityProviderSource()
	// §6.3.2: the verifier validates aud against this registry's endpoint on
	// every call, and a verifying registry over an empty key set rejects
	// every call and can accept no first key.
	if err := injectedTokenAudienceGuard(cfg.identityProvider, source, cfg.oauthAudiences); err != nil {
		return err
	}
	if err := runtimeKeyBootstrapGuard(cfg.identityProvider, source, p.runtimeKeysPath, keys); err != nil {
		return err
	}
	// §6.3.3: an https issuer and a configured audience.
	if err := oidcJWTConfigGuard(cfg.identityProvider, source, cfg.settingName("identity_provider.issuer", "PODIUM_OAUTH_ISSUER"), cfg.oauthIssuer, cfg.oauthAudiences); err != nil {
		return err
	}
	// run installs a request-time verifier exactly when
	// expectsRequestVerifier holds, so the configuration decides the guard.
	return identityVisibilityGuard(cfg.identityProvider, source, prov != nil, cfg.publicMode, expectsRequestVerifier(cfg))
}

// loadRuntimeKeys reads the §6.3.2 trusted runtime key set from path, or
// returns an empty set when path is empty. There is no request-time
// registration API, so an unreadable or unparseable file is a configuration
// failure rather than a degraded mode: it would silently narrow the trusted
// set and reject every runtime-signed call. It refuses under every identity
// provider.
//
// Spec: §6.3.2, §13.12 (PODIUM_RUNTIME_KEYS_PATH)
func loadRuntimeKeys(path string) (identity.RuntimeKeyVerifierStore, error) {
	if path == "" {
		return identity.NewRuntimeKeyRegistry(), nil
	}
	persisted, err := identity.LoadFilePersistedRuntimeKeyRegistry(path)
	if errors.Is(err, identity.ErrKeyBelowMinimum) || errors.Is(err, identity.ErrUnsupportedKey) {
		// Spec: §6.3.2 (Runtime key algorithms) — a record that breaks the
		// rule refuses the start, and the message names the record's issuer
		// (in the wrapped error), the reason, and the remedy.
		return nil, fmt.Errorf("config.runtime_keys_unavailable: PODIUM_RUNTIME_KEYS_PATH=%q holds a runtime record that breaks the runtime key rule: %w; replace the record's key with an ES384 key, an RS256 key of at least 2048 bits, or an ML-DSA-87 key (re-register it with 'podium admin runtime register --keys-file'), or remove the record, then restart the registry", path, err)
	}
	if err != nil {
		return nil, fmt.Errorf("config.runtime_keys_unavailable: PODIUM_RUNTIME_KEYS_PATH=%q could not be read as a trusted runtime key set: %w", path, err)
	}
	return persisted, nil
}

// declaredLayerEntriesErr returns the first refusal layerConfigFromEntry makes
// for a declared layer: a missing id or source, both sources, a visibility
// entry, a git source's repo, force-push policy, credentials, and git
// provider, and a local source's path. bootstrapDeclaredLayers makes the same
// refusals entry by entry while it writes, so without this check an entry
// after the first would refuse the start once the earlier entries were
// written to the store.
//
// Spec: §4.6, §7.3.1 (Declared layers), §13.12
func (c *Config) declaredLayerEntriesErr() error {
	for i, entry := range c.declaredLayers {
		if _, _, err := layerConfigFromEntry("", entry, (i+1)*store.LayerOrderStep, c); err != nil {
			return err
		}
	}
	return nil
}

// bootListenHook, when set, receives the address each run is about to bind,
// just before the bind, and a non-nil error it returns ends the run before
// the bind. It is a test seam: the refusal tests assert that a start the
// configuration refuses never reaches the bind (§13.12), and abort a run
// that does, so a regression starts no registry. Production leaves it nil.
var bootListenHook func(addr string) error

// layerPathsErr refuses a PODIUM_LAYER_PATH, and a declared local layer's
// source.local.path, that does not exist. Each is a path the configuration
// names, and a stat reads and writes nothing, so the refusal comes before the
// store opens rather than at the layer's startup ingest. Each refusal carries
// the message its ingest would have: bootstrapLayerPath's for the layer path,
// and the ingest's ingest.source_unreachable for a declared layer.
//
// Spec: §7.3.1 (Declared layers), §13.10 (--layer-path modes), §13.12
func (c *Config) layerPathsErr() error {
	if c.layerPath != "" {
		if err := filesystem.CheckRoot(c.layerPath); err != nil {
			return fmt.Errorf("open layer path %s: %w", c.layerPath, err)
		}
	}
	for _, entry := range c.declaredLayers {
		if entry.Source.Local == nil {
			continue
		}
		path := entry.Source.Local.Path
		if _, err := fs.Stat(source.ConfinedFS(path), "."); errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("ingest declared layer %s from %s: %w: %v", entry.ID, path, source.ErrSourceUnreachable, err)
		}
	}
	return nil
}
