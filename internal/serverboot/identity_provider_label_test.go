package serverboot

import (
	"errors"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/identity"
	"github.com/lennylabs/podium/pkg/registry/server"
)

// Spec: §6.3 / §13.10 (External authentication) / §13.12 — the registry starts
// with a recognized provider, external, none, or an unset value, and refuses
// every other PODIUM_IDENTITY_PROVIDER value with
// config.identity_provider_unverified. The refusal names the value, every
// verified provider, and the external declaration, so a mistyped provider
// name is reported rather than started as a registry that verifies no caller.
func TestIdentityProviderLabelGuard(t *testing.T) {
	t.Parallel()
	// A unique id keeps this registration from colliding with the custom
	// providers other tests register; Has keeps -count=N reruns working.
	const customID = "acme-label-guard"
	if !identity.Default.Has(customID) {
		if err := identity.Default.Register(customID, func(identity.Config) (identity.Provider, error) {
			return acmeIdentity{}, nil
		}); err != nil {
			t.Fatalf("Register: %v", err)
		}
	}
	admitted := []string{"", "none", server.ExternalIdentityProvider, "oauth-device-code", customID}
	admitted = append(admitted, verifiedProviders...)
	for _, id := range admitted {
		if err := identityProviderLabelGuard(id, identityProviderEnv); err != nil {
			t.Errorf("identityProviderLabelGuard(%q) = %v, want nil", id, err)
		}
	}
	// The refused values cover a one-character typo of a verified provider,
	// the free-form label earlier releases started with, and case variants,
	// which the registry does not fold.
	for _, id := range []string{"oidc-jwy", "oidc", "oidc_jwt", "External", "OIDC-JWT", "trusted-header"} {
		err := identityProviderLabelGuard(id, identityProviderEnv)
		if err == nil {
			t.Errorf("identityProviderLabelGuard(%q) = nil, want config.identity_provider_unverified", id)
			continue
		}
		msg := err.Error()
		want := []string{"config.identity_provider_unverified", `"` + id + `"`, "PODIUM_IDENTITY_PROVIDER=external"}
		want = append(want, verifiedProviders...)
		for _, w := range want {
			if !strings.Contains(msg, w) {
				t.Errorf("%q: message does not contain %q:\n%s", id, w, msg)
			}
		}
	}
}

// Spec: §13.10 (External authentication) — the unknown-value refusal runs ahead
// of the other identity and bind checks, so a typo that would otherwise trip
// config.public_mode_with_idp, config.multitenant_no_verifier, or a bind check
// is reported as the typo it is.
func TestValidate_UnknownIdentityProviderPrecedesOtherChecks(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		cfg  Config
	}{
		{"single-tenant loopback", Config{bind: "127.0.0.1:8080"}},
		{"non-loopback bind", Config{bind: "0.0.0.0:8080"}},
		{"public mode", Config{bind: "127.0.0.1:8080", publicMode: true}},
		{"multi-tenant", Config{bind: "127.0.0.1:8080", multiTenant: true}},
		{"web UI on a non-loopback bind", Config{bind: "0.0.0.0:8080", webUI: true}},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			cfg := c.cfg
			cfg.identityProvider = "oidc-jwy"
			err := cfg.validate()
			if err == nil || !strings.Contains(err.Error(), "config.identity_provider_unverified") {
				t.Fatalf("validate() = %v, want config.identity_provider_unverified", err)
			}
			if !strings.Contains(err.Error(), `"oidc-jwy"`) {
				t.Errorf("validate() does not name the value:\n%v", err)
			}
		})
	}
}

// Spec: §13.10 (External authentication) — external starts a registry on a
// loopback bind, refuses a non-loopback bind with config.public_bind_refused
// unless PODIUM_ALLOW_PUBLIC_BIND is set, and does not satisfy multi-tenant
// mode, which requires a request-time verifier.
func TestValidate_ExternalIdentityProvider(t *testing.T) {
	t.Parallel()
	base := Config{identityProvider: server.ExternalIdentityProvider, storeType: "sqlite", objectStore: "filesystem"}

	loopback := base
	loopback.bind = "127.0.0.1:8080"
	if err := loopback.validate(); err != nil {
		t.Errorf("external on loopback: validate() = %v, want nil", err)
	}

	public := base
	public.bind = "0.0.0.0:8080"
	err := public.validate()
	if !errors.Is(err, server.ErrPublicBindNonLoopback) {
		t.Fatalf("external on 0.0.0.0: validate() = %v, want config.public_bind_refused", err)
	}
	for _, w := range []string{"PODIUM_IDENTITY_PROVIDER=external", "0.0.0.0:8080", "PODIUM_ALLOW_PUBLIC_BIND"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("bind refusal does not contain %q:\n%v", w, err)
		}
	}

	allowed := public
	allowed.allowPublicBind = true
	if err := allowed.validate(); err != nil {
		t.Errorf("external on 0.0.0.0 with PODIUM_ALLOW_PUBLIC_BIND: validate() = %v, want nil", err)
	}

	mt := loopback
	mt.multiTenant = true
	if err := mt.validate(); err == nil || !strings.Contains(err.Error(), "config.multitenant_no_verifier") {
		t.Errorf("external multi-tenant: validate() = %v, want config.multitenant_no_verifier", err)
	}
}

// Spec: §13.10 (External authentication) — every rule other than the bind
// refusal treats external as a configured identity provider: the unset default
// layer visibility resolves to private, and the start banner names it.
func TestConfig_ExternalIdentityProviderIsConfigured(t *testing.T) {
	t.Setenv("PODIUM_IDENTITY_PROVIDER", server.ExternalIdentityProvider)
	t.Setenv("PODIUM_DEFAULT_LAYER_VISIBILITY", "")
	t.Setenv("PODIUM_CONFIG_FILE", "")
	t.Setenv("HOME", t.TempDir())
	c := LoadConfig()
	if !c.hasIdentityProvider() {
		t.Error("hasIdentityProvider = false, want true")
	}
	if c.defaultLayerVisibility != "private" {
		t.Errorf("default layer visibility = %q, want private", c.defaultLayerVisibility)
	}
	if got := c.modeBanner(); got != server.ExternalIdentityProvider {
		t.Errorf("modeBanner = %q, want external", got)
	}
}

// Spec: §13.12, §6.3, §6.3.1 — the config.identity_provider_unverified and
// config.multitenant_no_verifier refusals name
// where the value came from, in the form `podium config show --server` prints
// a source: the registry.yaml key when the file set it, and
// PODIUM_IDENTITY_PROVIDER otherwise.
func TestIdentityProviderRefusals_NameTheValueSource(t *testing.T) {
	t.Setenv(identityProviderEnv, "")
	fromFile := &Config{identityProvider: "oidc-jwy"}
	fromFile.setFromFile("identity_provider", "identity_provider.type")
	if got := fromFile.identityProviderSource(); got != "registry.yaml:identity_provider.type" {
		t.Errorf("source of a file value = %q, want registry.yaml:identity_provider.type", got)
	}
	if got := (&Config{identityProvider: "oidc-jwy"}).identityProviderSource(); got != identityProviderEnv {
		t.Errorf("source of a value with no recorded source = %q, want %s", got, identityProviderEnv)
	}

	label := identityProviderLabelGuard("oidc-jwy", fromFile.identityProviderSource())
	visibility := identityVisibilityGuard("oauth-device-code", fromFile.identityProviderSource(), true, false, false)
	multiTenant := multiTenantVerifierGuard(true, false, "external", fromFile.identityProviderSource(), "PODIUM_PUBLIC_MODE")
	for _, tc := range []struct {
		err  error
		want []string
	}{
		{label, []string{`registry.yaml:identity_provider.type="oidc-jwy"`, "set registry.yaml:identity_provider.type to external"}},
		{visibility, []string{`registry.yaml:identity_provider.type="oauth-device-code"`, "unset registry.yaml:identity_provider.type"}},
		{multiTenant, []string{"config.multitenant_no_verifier", `registry.yaml:identity_provider.type="external"`, "set registry.yaml:identity_provider.type to one of"}},
	} {
		if tc.err == nil {
			t.Fatal("the guard admitted a value it refuses")
		}
		for _, w := range tc.want {
			if !strings.Contains(tc.err.Error(), w) {
				t.Errorf("message does not contain %q:\n%s", w, tc.err)
			}
		}
		if strings.Contains(tc.err.Error(), identityProviderEnv) {
			t.Errorf("message names %s for a value the file set:\n%s", identityProviderEnv, tc.err)
		}
	}
}

// Spec: §13.12, §6.3.2, §13.10 (Identity provider removed between starts) —
// the runtime-key refusal and the removal posture name the registry.yaml key
// that set the identity provider or public mode.
func TestIdentityRefusals_NameTheFileKey(t *testing.T) {
	t.Setenv(identityProviderEnv, "")
	t.Setenv("PODIUM_PUBLIC_MODE", "")
	err := runtimeKeyBootstrapGuard("injected-session-token", "registry.yaml:identity_provider.type", "/keys.json", nil)
	if err == nil || !strings.Contains(err.Error(), "config.runtime_keys_unavailable: registry.yaml:identity_provider.type=injected-session-token") {
		t.Errorf("runtimeKeyBootstrapGuard = %v, want it to name the file key", err)
	}

	external := &Config{identityProvider: "external"}
	external.setFromFile("identity_provider", "identity_provider.type")
	if got := identityRemovalPosture(external).cause; !strings.HasPrefix(got, `registry.yaml:identity_provider.type="external" leaves`) {
		t.Errorf("posture cause = %q, want the file key", got)
	}
	public := &Config{publicMode: true}
	public.setFromFile("public_mode", "public_mode")
	if got := identityRemovalPosture(public).cause; got != "public mode (registry.yaml:public_mode) is on" {
		t.Errorf("posture cause = %q, want the file key", got)
	}
	if got := identityRemovalPosture(&Config{publicMode: true}).cause; got != "public mode (PODIUM_PUBLIC_MODE) is on" {
		t.Errorf("posture cause with no recorded source = %q, want PODIUM_PUBLIC_MODE", got)
	}
	err = multiTenantVerifierGuard(true, true, "", identityProviderEnv, public.publicModeSource())
	if err == nil || !strings.Contains(err.Error(), "public mode (registry.yaml:public_mode) verifies no caller") || !strings.Contains(err.Error(), "unset registry.yaml:public_mode and") {
		t.Errorf("multiTenantVerifierGuard = %v, want the public_mode file key", err)
	}
}
