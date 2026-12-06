package serverboot

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/lennylabs/podium/internal/clock"
	"github.com/lennylabs/podium/internal/duration"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
)

// The §13.12 PODIUM_AUDIT_VOLUME_FLUSH_INTERVAL default and bound, and the
// timings §4.7.8 fixes.
const (
	defaultAuditVolumeFlushInterval = 10 * time.Second
	minAuditVolumeFlushInterval     = time.Second
	// auditVolumeRetentionEvery is how often the deletion of earlier days'
	// counts runs after the one at startup. §4.7.8 fixes it at 24 hours.
	auditVolumeRetentionEvery = 24 * time.Hour
	// auditVolumeFinalFlushTimeout bounds the flush at a graceful shutdown,
	// including its wait for a periodic flush in progress. §4.7.8 fixes it at
	// 10 seconds, as §8.7 does for the usage flush.
	auditVolumeFinalFlushTimeout = 10 * time.Second
)

// auditVolumeConfig is the §4.7.8 flush configuration from
// PODIUM_AUDIT_VOLUME_FLUSH_INTERVAL. setting keeps the value as set and its
// refusal, so `podium config show --server` shows an invalid value marked as
// such and validate refuses the start with err.
type auditVolumeConfig struct {
	flushInterval time.Duration
	// retentionEvery is how often the deletion pass runs after the one at
	// startup; zero is auditVolumeRetentionEvery. A test shortens it.
	retentionEvery time.Duration
	setting        usageSetting
}

// auditVolumeConfigFromEnv reads PODIUM_AUDIT_VOLUME_FLUSH_INTERVAL through
// getenv. An unset or blank value takes the default, and so does an invalid
// one, whose refusal the setting carries.
//
// Spec: §4.7.8, §13.12
func auditVolumeConfigFromEnv(getenv func(string) string) auditVolumeConfig {
	c := auditVolumeConfig{flushInterval: defaultAuditVolumeFlushInterval,
		setting: usageSetting{env: "PODIUM_AUDIT_VOLUME_FLUSH_INTERVAL"}}
	raw := strings.TrimSpace(getenv(c.setting.env))
	if raw == "" {
		return c
	}
	c.setting.raw = raw
	d, err := duration.Parse(raw)
	if err != nil || d < minAuditVolumeFlushInterval {
		c.setting.err = fmt.Errorf("config.invalid: PODIUM_AUDIT_VOLUME_FLUSH_INTERVAL must be a duration of at least 1s, got %q", raw)
		return c
	}
	c.flushInterval = d
	return c
}

// settings returns the row `podium config show --server` prints for the
// flush interval.
func (c auditVolumeConfig) settings() []Setting {
	flush := c.flushInterval
	if flush <= 0 {
		flush = defaultAuditVolumeFlushInterval
	}
	return []Setting{{"audit_volume.flush_interval", c.setting.display(flush.String()), c.setting.source()}}
}

// startAuditVolume runs the §4.7.8 flush loop and the deletion of earlier
// days' counts until ctx is cancelled. Both write the store, so they run as
// background writers the shutdown waits for (§13.12). The deletion runs once
// before startAuditVolume returns. The returned function flushes once more,
// for the graceful shutdown, under its own deadline because ctx is already
// cancelled then; it waits for a periodic flush in progress, because Flush
// serializes.
//
// Spec: §4.7.8, §13.12
func startAuditVolume(ctx context.Context, cfg auditVolumeConfig, st store.Store, meter *server.AuditVolumeMeter, c clock.Clock, writers *backgroundWriters) (finalFlush func()) {
	interval := cfg.flushInterval
	if interval <= 0 {
		interval = defaultAuditVolumeFlushInterval
	}
	writers.Go("audit volume flush", func() {
		usageLoop(ctx, interval, func(ctx context.Context) {
			if err := meter.Flush(ctx, st); err != nil {
				log.Printf("audit volume: flush failed; the events stay buffered for the next flush: %v", err)
			}
		})
	})
	every := cfg.retentionEvery
	if every <= 0 {
		every = auditVolumeRetentionEvery
	}
	writers.Go("audit volume retention", func() {
		usageLoop(ctx, every, func(ctx context.Context) { runAuditVolumeRetention(ctx, st, c) })
	})
	runAuditVolumeRetention(ctx, st, c)
	return func() {
		fctx, cancel := context.WithTimeout(context.Background(), auditVolumeFinalFlushTimeout)
		defer cancel()
		if err := meter.Flush(fctx, st); err != nil {
			log.Printf("audit volume: final flush failed; the events since the last flush are lost: %v", err)
		}
	}
}

// runAuditVolumeRetention deletes the stored counts of every UTC day earlier
// than the current one. Every replica runs it, and the deletion is idempotent.
//
// Spec: §4.7.8
func runAuditVolumeRetention(ctx context.Context, st store.Store, c clock.Clock) {
	today := c.Now().UTC().Format(store.UsageDayLayout)
	n, err := st.DeleteAuditVolumeBefore(ctx, today)
	if err != nil {
		log.Printf("audit volume: deleting the counts before %s failed: %v", today, err)
		return
	}
	if n > 0 {
		log.Printf("audit volume: deleted %d counts before %s", n, today)
	}
}
