package serverboot

import (
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/registry/core"
)

// Spec: §4.7.6, §13.12 — PODIUM_SESSION_PIN_LIMIT is a positive integer,
// 100000 when unset, and PODIUM_SESSION_PIN_IDLE_TIMEOUT a duration of at
// least 1s, 24h when unset. A value out of range refuses the start with
// config.invalid naming the variable, and `podium config show --server`
// reports each value with its source, or the value as set marked invalid.
func TestSessionPinConfigFromEnv(t *testing.T) {
	t.Parallel()
	env := func(limit, idle string) func(string) string {
		return func(k string) string {
			switch k {
			case sessionPinLimitEnv:
				return limit
			case sessionPinIdleTimeoutEnv:
				return idle
			}
			return ""
		}
	}
	shown := func(c sessionPinConfig) map[string]Setting {
		out := map[string]Setting{}
		for _, s := range (&Config{sessionPins: c}).Settings() {
			if strings.HasPrefix(s.Name, "session_pins.") {
				out[s.Name] = s
			}
		}
		return out
	}

	c := sessionPinConfigFromEnv(env("", ""))
	if c.limitErr != nil || c.idleErr != nil || c.bounds() != (core.SessionPinBounds{Limit: core.DefaultSessionPinLimit, IdleTimeout: core.DefaultSessionPinIdleTimeout}) {
		t.Errorf("unset = %+v, want the defaults", c)
	}
	s := shown(c)
	if s["session_pins.limit"] != (Setting{Name: "session_pins.limit", Value: "100000", Source: "default"}) ||
		s["session_pins.idle_timeout"] != (Setting{Name: "session_pins.idle_timeout", Value: "24h0m0s", Source: "default"}) {
		t.Errorf("unset shown = %+v", s)
	}

	c = sessionPinConfigFromEnv(env(" 500 ", "90m"))
	if c.limitErr != nil || c.idleErr != nil || c.bounds() != (core.SessionPinBounds{Limit: 500, IdleTimeout: 90 * time.Minute}) {
		t.Errorf("set = %+v, want 500 and 90m", c)
	}
	s = shown(c)
	if s["session_pins.limit"] != (Setting{Name: "session_pins.limit", Value: "500", Source: sessionPinLimitEnv}) ||
		s["session_pins.idle_timeout"] != (Setting{Name: "session_pins.idle_timeout", Value: "1h30m0s", Source: sessionPinIdleTimeoutEnv}) {
		t.Errorf("set shown = %+v", s)
	}

	for _, tc := range []struct{ limit, idle, variable string }{
		{"0", "", sessionPinLimitEnv},
		{"-3", "", sessionPinLimitEnv},
		{"many", "", sessionPinLimitEnv},
		{"", "500ms", sessionPinIdleTimeoutEnv},
		{"", "soon", sessionPinIdleTimeoutEnv},
	} {
		c := sessionPinConfigFromEnv(env(tc.limit, tc.idle))
		cfg := &Config{sessionPins: c}
		if err := cfg.validate(); err == nil || !strings.Contains(err.Error(), "config.invalid: "+tc.variable) {
			t.Errorf("%+v: validate = %v, want config.invalid naming %s", tc, err, tc.variable)
		}
		errs := cfg.SettingErrors()
		if len(errs) != 1 || !strings.Contains(errs[0].Error(), tc.variable) {
			t.Errorf("%+v: SettingErrors = %v", tc, errs)
		}
		bad := tc.limit + tc.idle
		found := false
		for _, st := range shown(c) {
			found = found || st.Value == bad+" (invalid)"
		}
		if !found {
			t.Errorf("%+v: config show = %+v, want %q marked invalid", tc, shown(c), bad)
		}
	}
}
