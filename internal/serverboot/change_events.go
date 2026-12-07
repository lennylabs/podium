package serverboot

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/lennylabs/podium/internal/duration"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
)

// The §13.12 change-event settings' defaults and bounds.
const (
	defaultChangeEventPoll      = time.Second
	minChangeEventPoll          = 100 * time.Millisecond
	defaultChangeEventRetention = 24 * time.Hour
	minChangeEventRetention     = time.Minute
	// changeEventSweepEvery is how often the retention sweep runs after the
	// one at startup. §7.6 fixes it at one minute.
	changeEventSweepEvery = time.Minute
)

// changeEventConfig is the §7.6 change-event log configuration from
// PODIUM_CHANGE_EVENT_POLL_INTERVAL and PODIUM_CHANGE_EVENT_RETENTION. Each
// setting keeps the value as set and its refusal, so `podium config show
// --server` shows an invalid value marked; err is the first refusal, which
// validate refuses the start with.
type changeEventConfig struct {
	pollInterval time.Duration
	retention    time.Duration
	// sweepEvery is how often the retention sweep runs after the one at
	// startup; zero is changeEventSweepEvery. A test shortens it.
	sweepEvery   time.Duration
	poll, retain usageSetting
	err          error
}

// changeEventConfigFromEnv reads the §13.12 change-event settings through
// getenv. An unset or blank value takes its default, and so does an invalid
// one, whose refusal the setting carries.
//
// Spec: §7.6, §13.12 (Change events)
func changeEventConfigFromEnv(getenv func(string) string) changeEventConfig {
	c := changeEventConfig{pollInterval: defaultChangeEventPoll, retention: defaultChangeEventRetention,
		poll:   usageSetting{env: "PODIUM_CHANGE_EVENT_POLL_INTERVAL"},
		retain: usageSetting{env: "PODIUM_CHANGE_EVENT_RETENTION"},
	}
	c.pollInterval, c.poll = parseMinDuration(getenv, c.poll, defaultChangeEventPoll, minChangeEventPoll, "100ms")
	c.retention, c.retain = parseMinDuration(getenv, c.retain, defaultChangeEventRetention, minChangeEventRetention, "1m")
	for _, s := range []usageSetting{c.poll, c.retain} {
		if s.err != nil {
			c.err = s.err
			break
		}
	}
	return c
}

// parseMinDuration reads one duration setting of at least min.
func parseMinDuration(getenv func(string) string, s usageSetting, def, minimum time.Duration, minText string) (time.Duration, usageSetting) {
	raw := strings.TrimSpace(getenv(s.env))
	if raw == "" {
		return def, s
	}
	s.raw = raw
	d, err := duration.Parse(raw)
	if err != nil || d < minimum {
		s.err = fmt.Errorf("config.invalid: %s must be a duration of at least %s, got %q", s.env, minText, raw)
		return def, s
	}
	return d, s
}

// settings returns the rows `podium config show --server` prints.
//
// Spec: §13.12 (Change events)
func (c changeEventConfig) settings() []Setting {
	poll, retention := c.pollInterval, c.retention
	if poll <= 0 {
		poll = defaultChangeEventPoll
	}
	if retention <= 0 {
		retention = defaultChangeEventRetention
	}
	return []Setting{
		{"change_events.poll_interval", c.poll.display(poll.String()), c.poll.source()},
		{"change_events.retention", c.retain.display(retention.String()), c.retain.source()},
	}
}

// errs returns the refusal of each invalid change-event setting.
func (c changeEventConfig) errs() []error {
	var out []error
	for _, s := range []usageSetting{c.poll, c.retain} {
		if s.err != nil {
			out = append(out, s.err)
		}
	}
	return out
}

// startChangeEventRetention runs the §7.6 retention sweep once now and then
// every changeEventSweepEvery until ctx is cancelled. The sweep writes the
// store, so it runs as a background writer the shutdown waits for (§13.12).
// It deletes a prefix of the log, so replicas that run it at the same time
// leave what one run leaves, and the store's clock decides what expired, so a
// replica's own clock takes no part.
//
// Spec: §7.6 (Retention), §8.4, §13.12 (Shutdown)
func startChangeEventRetention(ctx context.Context, cfg changeEventConfig, st store.ChangeEventLog, writers *backgroundWriters) {
	retention := cfg.retention
	if retention <= 0 {
		retention = defaultChangeEventRetention
	}
	every := cfg.sweepEvery
	if every <= 0 {
		every = changeEventSweepEvery
	}
	runChangeEventRetention(ctx, st, retention)
	writers.Go("change-event retention", func() {
		usageLoop(ctx, every, func(ctx context.Context) { runChangeEventRetention(ctx, st, retention) })
	})
}

// runChangeEventRetention deletes the events recorded more than retention
// ago and every event recorded before them.
func runChangeEventRetention(ctx context.Context, st store.ChangeEventLog, retention time.Duration) {
	n, err := st.DeleteExpiredChangeEvents(ctx, retention)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("change events: retention sweep failed: %v", err)
		}
		return
	}
	if n > 0 {
		log.Printf("change events: retention sweep removed %d events recorded more than %s ago", n, retention)
	}
}

// endEventStreamsOnStop returns the drainer's stop action: it ends the
// replica's change-event streams and cancels its feed at once, and waits for
// the feed as a background store writer, so the shutdown waits for it within
// PODIUM_SHUTDOWN_TIMEOUT before the store closes and never longer. Nothing
// here blocks: a feed read that an unresponsive store holds past its
// cancellation must not delay the drain delay or the second-signal escape.
//
// Spec: §7.6 (Stop), §13.12 (Shutdown)
func endEventStreamsOnStop(srv *server.Server, writers *backgroundWriters) func() {
	return func() {
		srv.EndEventStreams()
		feed := srv.EventFeedExited()
		writers.Go("change-event feed", func() { <-feed })
	}
}
