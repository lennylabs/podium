package serverboot

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/lennylabs/podium/internal/clock"
	"github.com/lennylabs/podium/internal/duration"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
)

// The §13.12 usage settings' defaults and bounds.
const (
	defaultUsageFlushInterval = time.Minute
	minUsageFlushInterval     = time.Second
	defaultUsageRetentionDays = 365
	// usageRetentionEvery is how often the §8.7 retention pass runs after
	// the one at startup. §8.7 fixes it at 24 hours.
	usageRetentionEvery = 24 * time.Hour
	// usageFinalFlushTimeout bounds the flush at a graceful shutdown, so a
	// store that hangs does not hold the process open. §8.7 fixes it at 10
	// seconds, and it covers the final flush's wait for a periodic flush in
	// progress as well as its own add.
	usageFinalFlushTimeout = 10 * time.Second
	// maxUsageClientKeys is the upper bound of PODIUM_USAGE_MAX_CLIENT_KEYS.
	maxUsageClientKeys = 1000
)

// usageConfig is the §8.7 configuration from PODIUM_USAGE_FLUSH_INTERVAL,
// PODIUM_USAGE_RETENTION_DAYS, and PODIUM_USAGE_MAX_CLIENT_KEYS. Each
// setting keeps the value as set and the refusal of a value that does not
// parse or is out of range, so `podium config show --server` shows each
// setting and marks an invalid one; err is the first refusal, which validate
// refuses the start with.
type usageConfig struct {
	flushInterval time.Duration
	// retentionEvery is how often the retention pass runs after the one at
	// startup; zero is usageRetentionEvery, the interval §8.7 fixes. A test
	// sets it to run the periodic pass without waiting a day.
	retentionEvery time.Duration
	retentionDays  int
	maxClientKeys  int
	// flush, retention, and maxKeys are the settings as set.
	flush, retention, maxKeys usageSetting
	err                       error
}

// usageSetting is one usage setting as set: its raw value, empty when unset
// or blank, and the refusal of a value the registry cannot use.
type usageSetting struct {
	env, raw string
	err      error
}

// source is the source `podium config show --server` prints for the setting.
func (u usageSetting) source() string {
	if u.raw == "" {
		return "default"
	}
	return u.env
}

// display is the value `podium config show --server` prints: effective, or
// the value as set marked invalid.
func (u usageSetting) display(effective string) string {
	if u.err != nil {
		return u.raw + " (invalid)"
	}
	return effective
}

// usageConfigFromEnv reads the §13.12 usage settings through getenv. An unset
// or blank value takes its default, and so does an invalid one, whose refusal
// the setting carries.
//
// Spec: §8.7, §13.12
func usageConfigFromEnv(getenv func(string) string) usageConfig {
	c := usageConfig{flushInterval: defaultUsageFlushInterval, retentionDays: defaultUsageRetentionDays, maxClientKeys: core.DefaultUsageMaxClientKeys,
		flush:     usageSetting{env: "PODIUM_USAGE_FLUSH_INTERVAL"},
		retention: usageSetting{env: "PODIUM_USAGE_RETENTION_DAYS"},
		maxKeys:   usageSetting{env: "PODIUM_USAGE_MAX_CLIENT_KEYS"},
	}
	if raw := strings.TrimSpace(getenv(c.flush.env)); raw != "" {
		c.flush.raw = raw
		d, err := duration.Parse(raw)
		if err != nil || d < minUsageFlushInterval {
			c.flush.err = fmt.Errorf("config.invalid: PODIUM_USAGE_FLUSH_INTERVAL must be a duration of at least 1s, got %q", raw)
		} else {
			c.flushInterval = d
		}
	}
	if raw := strings.TrimSpace(getenv(c.retention.env)); raw != "" {
		c.retention.raw = raw
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			c.retention.err = fmt.Errorf("config.invalid: PODIUM_USAGE_RETENTION_DAYS must be a positive integer, got %q", raw)
		} else {
			c.retentionDays = n
		}
	}
	if raw := strings.TrimSpace(getenv(c.maxKeys.env)); raw != "" {
		c.maxKeys.raw = raw
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > maxUsageClientKeys {
			c.maxKeys.err = fmt.Errorf("config.invalid: PODIUM_USAGE_MAX_CLIENT_KEYS must be an integer from 1 to %d, got %q", maxUsageClientKeys, raw)
		} else {
			c.maxClientKeys = n
		}
	}
	if errs := c.errs(); len(errs) > 0 {
		c.err = errs[0]
	}
	return c
}

// errs returns the refusal of each invalid usage setting, in the order
// `podium config show --server` lists them.
func (c usageConfig) errs() []error {
	var out []error
	for _, u := range []usageSetting{c.flush, c.retention, c.maxKeys} {
		if u.err != nil {
			out = append(out, u.err)
		}
	}
	return out
}

// settings returns the rows `podium config show --server` prints for the
// usage settings.
//
// Spec: §8.7, §13.12
func (c usageConfig) settings() []Setting {
	flush := c.flushInterval
	if flush <= 0 {
		flush = defaultUsageFlushInterval
	}
	days, keys := c.retentionDays, c.maxClientKeys
	if days <= 0 {
		days = defaultUsageRetentionDays
	}
	if keys <= 0 {
		keys = core.DefaultUsageMaxClientKeys
	}
	return []Setting{
		{"usage.flush_interval", c.flush.display(flush.String()), c.flush.source()},
		{"usage.retention_days", c.retention.display(strconv.Itoa(days)), c.retention.source()},
		{"usage.max_client_keys", c.maxKeys.display(strconv.Itoa(keys)), c.maxKeys.source()},
	}
}

// startUsageCounts runs the §8.7 flush loop and retention pass until ctx is
// cancelled. Both loops write the store, so they run as background writers:
// the shutdown waits for a flush or a retention pass in flight before it
// closes the store (§13.12). The returned function flushes once more, for the
// graceful shutdown, under its own deadline because ctx is already cancelled
// then.
//
// Spec: §8.7, §13.12
func startUsageCounts(ctx context.Context, cfg usageConfig, st store.Store, counter *core.UsageCounter, c clock.Clock, writers *backgroundWriters) (finalFlush func()) {
	writers.Go("usage flush", func() {
		usageLoop(ctx, cfg.flushInterval, func(ctx context.Context) {
			if err := counter.Flush(ctx, st); err != nil {
				log.Printf("usage: flush failed; the counts stay buffered for the next flush: %v", err)
			}
		})
	})
	every := cfg.retentionEvery
	if every <= 0 {
		every = usageRetentionEvery
	}
	writers.Go("usage retention", func() {
		usageLoop(ctx, every, func(ctx context.Context) { runUsageRetention(ctx, st, cfg.retentionDays, c) })
	})
	runUsageRetention(ctx, st, cfg.retentionDays, c)
	return func() {
		fctx, cancel := context.WithTimeout(context.Background(), usageFinalFlushTimeout)
		defer cancel()
		if err := counter.Flush(fctx, st); err != nil {
			log.Printf("usage: final flush failed; the counts since the last flush are lost: %v", err)
		}
	}
}

// usageLoop runs fn every interval until ctx is cancelled.
func usageLoop(ctx context.Context, interval time.Duration, fn func(context.Context)) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			fn(ctx)
		}
	}
}

// runUsageRetention deletes the rows of every day before the retained window,
// the last retentionDays UTC days counting today.
func runUsageRetention(ctx context.Context, st store.Store, retentionDays int, c clock.Clock) {
	today := c.Now().UTC().Truncate(24 * time.Hour)
	cutoff := today.AddDate(0, 0, 1-retentionDays).Format(store.UsageDayLayout)
	n, err := st.DeleteUsageBefore(ctx, cutoff)
	if err != nil {
		log.Printf("usage: retention pass failed: %v", err)
		return
	}
	if n > 0 {
		log.Printf("usage: retention pass removed %d rows before %s", n, cutoff)
	}
}
