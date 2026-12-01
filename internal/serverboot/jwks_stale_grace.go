package serverboot

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/lennylabs/podium/pkg/identity"
)

const (
	// jwksStaleGraceEnv and jwksStaleGraceKey name the §13.12 setting in the
	// environment and in registry.yaml.
	jwksStaleGraceEnv = "PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS"
	jwksStaleGraceKey = "identity_provider.jwks_stale_grace_seconds"
	// maxJWKSStaleGraceSeconds is the §13.12 upper bound of the grace. It
	// keeps a typo from trusting a withdrawn key for months, and it keeps
	// the TTL plus the grace far from time.Duration overflow.
	maxJWKSStaleGraceSeconds = 86400
)

// jwksStaleGraceConfig is the resolved §6.3.3 / §13.12 stale-JWKS grace: the
// grace the oidc-jwt verifier runs with, where it came from, and the refusal
// validate returns when the value set is not an integer from 0 to
// maxJWKSStaleGraceSeconds.
type jwksStaleGraceConfig struct {
	grace time.Duration
	// source is the environment variable, "registry.yaml:<key>", or "default",
	// for `podium config show`.
	source string
	// raw is the value as set, kept so `podium config show` reports an
	// invalid value as written rather than as the default.
	raw string
	err error
}

// display is the value `podium config show` prints: the resolved seconds, or
// the value as set marked invalid when validate would refuse the start.
func (g jwksStaleGraceConfig) display() string {
	if g.err != nil {
		return g.raw + " (invalid)"
	}
	return strconv.Itoa(int(g.grace / time.Second))
}

// resolveJWKSStaleGrace resolves the grace from the environment value, then
// the registry.yaml value, then the default. A set value that is not an
// integer from 0 to maxJWKSStaleGraceSeconds is carried as a config.invalid
// refusal naming the setting it came from; it never falls back to the
// default, because the default is the longer window for a value such as 0s.
//
// Spec: §13.12
func resolveJWKSStaleGrace(envValue, fileValue string) jwksStaleGraceConfig {
	if raw := strings.TrimSpace(envValue); raw != "" {
		return parseJWKSStaleGrace(raw, jwksStaleGraceEnv, jwksStaleGraceEnv)
	}
	if raw := strings.TrimSpace(fileValue); raw != "" {
		return parseJWKSStaleGrace(raw, "registry.yaml "+jwksStaleGraceKey, fileSource(jwksStaleGraceKey))
	}
	return jwksStaleGraceConfig{grace: identity.DefaultJWKSStaleGrace, source: "default"}
}

// parseJWKSStaleGrace parses one set value. name is what the refusal names and
// from is what `podium config show` reports as the source.
func parseJWKSStaleGrace(raw, name, from string) jwksStaleGraceConfig {
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 || n > maxJWKSStaleGraceSeconds {
		return jwksStaleGraceConfig{
			grace:  identity.DefaultJWKSStaleGrace,
			source: from,
			raw:    raw,
			err: fmt.Errorf("config.invalid: %s must be an integer from 0 to %d seconds, such as 300, got %q",
				name, maxJWKSStaleGraceSeconds, raw),
		}
	}
	return jwksStaleGraceConfig{grace: time.Duration(n) * time.Second, source: from, raw: raw}
}
