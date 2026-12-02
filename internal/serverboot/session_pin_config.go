package serverboot

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/lennylabs/podium/internal/duration"
	"github.com/lennylabs/podium/pkg/registry/core"
)

// sessionPinLimitEnv and sessionPinIdleTimeoutEnv name the §13.12 bounds of
// the §4.7.6 session pins.
const (
	sessionPinLimitEnv       = "PODIUM_SESSION_PIN_LIMIT"
	sessionPinIdleTimeoutEnv = "PODIUM_SESSION_PIN_IDLE_TIMEOUT"
)

// minSessionPinIdleTimeout is the shortest PODIUM_SESSION_PIN_IDLE_TIMEOUT the
// registry accepts.
const minSessionPinIdleTimeout = time.Second

// sessionPinConfig is the resolved pair of session-pin bounds: each value,
// where it came from, the value as set, and the refusal validate returns for
// a value out of range.
type sessionPinConfig struct {
	limit                 int
	idle                  time.Duration
	limitRaw, limitSource string
	idleRaw, idleSource   string
	limitErr, idleErr     error
}

// sessionPinConfigFromEnv reads PODIUM_SESSION_PIN_LIMIT and
// PODIUM_SESSION_PIN_IDLE_TIMEOUT through getenv. An unset or blank value
// takes its default. A limit that is not a positive integer, and an idle
// timeout that is not a duration of at least 1s, are carried as config.invalid
// refusals, so a typo refuses the start rather than leaving a bound the
// operator did not set.
//
// Spec: §4.7.6, §13.12
func sessionPinConfigFromEnv(getenv func(string) string) sessionPinConfig {
	c := sessionPinConfig{limit: core.DefaultSessionPinLimit, idle: core.DefaultSessionPinIdleTimeout,
		limitSource: "default", idleSource: "default"}
	if raw := strings.TrimSpace(getenv(sessionPinLimitEnv)); raw != "" {
		c.limitRaw, c.limitSource = raw, sessionPinLimitEnv
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			c.limitErr = fmt.Errorf("config.invalid: %s must be a positive integer, such as %d, got %q", sessionPinLimitEnv, core.DefaultSessionPinLimit, raw)
		} else {
			c.limit = n
		}
	}
	if raw := strings.TrimSpace(getenv(sessionPinIdleTimeoutEnv)); raw != "" {
		c.idleRaw, c.idleSource = raw, sessionPinIdleTimeoutEnv
		d, err := duration.Parse(raw)
		if err != nil || d < minSessionPinIdleTimeout {
			c.idleErr = fmt.Errorf("config.invalid: %s must be a duration of at least 1s, such as 24h, got %q", sessionPinIdleTimeoutEnv, raw)
		} else {
			c.idle = d
		}
	}
	return c
}

// bounds returns the core bounds; a zero field selects its default.
func (c sessionPinConfig) bounds() core.SessionPinBounds {
	return core.SessionPinBounds{Limit: c.limit, IdleTimeout: c.idle}
}

// limitDisplay and idleDisplay are the values `podium config show` prints:
// the bound, or the value as set marked invalid.
func (c sessionPinConfig) limitDisplay() string {
	if c.limitErr != nil {
		return c.limitRaw + " (invalid)"
	}
	return strconv.Itoa(c.limit)
}

func (c sessionPinConfig) idleDisplay() string {
	if c.idleErr != nil {
		return c.idleRaw + " (invalid)"
	}
	return c.idle.String()
}
