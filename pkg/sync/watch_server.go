package sync

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	neturl "net/url"
	"strings"
	"time"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/outbound"
)

// serverWatchReconnectDelay is the pause before re-opening a dropped
// event stream. Bounded so a flapping connection does not busy-loop.
const serverWatchReconnectDelay = 500 * time.Millisecond

// runServerWatch is the server-source watcher goroutine (§7.5.4). It runs an
// initial sync, then subscribes to the registry's §7.5 change-event stream
// (`artifact.published`, `artifact.deprecated`, `layer.config_changed`) and
// reruns the sync on every event. It owns the events channel and closes it
// on exit. Reruns are debounced so a burst of events coalesces into one
// sync.
func runServerWatch(ctx context.Context, opts WatchOptions, events chan<- WatchEvent) {
	defer close(events)

	emit := func(res *Result, err error) {
		select {
		case events <- WatchEvent{Result: res, Err: err}:
		case <-ctx.Done():
		}
	}

	// Initial sync materializes the current effective view.
	res, err := Run(opts.Sync)
	emit(res, err)
	// Spec: §7.5 — a delivery check that cannot be resolved stops the watcher
	// before it subscribes. The resolution is memoized, so no later cycle
	// could succeed, and returning here rather than in the caller keeps the
	// buffered events channel from racing the subscription.
	var cfgErr *DeliveryConfigError
	if errors.As(err, &cfgErr) {
		return
	}

	// Spec: §7.2.2. Run defaults AdapterID to none on its own copy of the
	// options, so the subscription applies the same default here and both
	// streams of one watch report the same harness.
	adapterID := opts.Sync.AdapterID
	if adapterID == "" {
		adapterID = "none"
	}
	trigger := make(chan struct{}, 1)
	go streamServerEvents(ctx, opts.Sync.RegistryPath, opts.Sync.HTTPClient, opts.Sync.Token, ClientHeaderValue(adapterID), trigger)

	var timer *time.Timer
	var timerC <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-trigger:
			if !ok {
				// The stream goroutine exited; it only does so when ctx is
				// done, so stop here rather than rerun on a closed channel.
				return
			}
			if timer == nil {
				timer = time.NewTimer(opts.Debounce)
				timerC = timer.C
			} else {
				timer.Reset(opts.Debounce)
			}
		case <-timerC:
			timer = nil
			timerC = nil
			res, err := Run(opts.Sync)
			emit(res, err)
		}
	}
}

// streamServerEvents subscribes to /v1/events for the §7.5.4 change events
// and signals trigger on each one. It reconnects after a dropped stream
// until ctx is canceled, then closes trigger. The §7.5 event types are
// requested server-side so every delivered line (apart from heartbeats) is
// relevant to the watcher. clientHeader is the §7.2.2 X-Podium-Client value
// each subscription sends.
//
// A reconnect resumes after the last event the watcher received (§7.6
// Resume), so a reconnect that a load balancer routes to another replica
// misses no event the registry's log retains. A reconnect before any event
// arrived has nothing to resume from, so it re-resolves once after the stream
// opens, which covers whatever the registry recorded while the watcher was
// disconnected.
//
// Spec: §7.5.4, §7.6 (Resume)
func streamServerEvents(ctx context.Context, registry string, client *http.Client, token, clientHeader string, trigger chan<- struct{}) {
	defer close(trigger)

	// A streaming subscription must not carry an overall client timeout, or
	// the long-lived connection would be cut mid-stream. Cancellation runs
	// through the request context instead.
	stream := ConsumerClient(registry, 0)
	if client != nil {
		stream = outbound.Default().ConsumerClient(registry, outbound.WithTransport(client.Transport))
	}
	base := strings.TrimRight(registry, "/")
	sub := &serverSubscription{
		url:          base + "/v1/events?type=artifact.published&type=artifact.deprecated&type=layer.config_changed",
		token:        token,
		clientHeader: clientHeader,
		trigger:      trigger,
	}

	for reopen := false; ctx.Err() == nil; reopen = true {
		sub.read(ctx, stream, reopen)
		if ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(serverWatchReconnectDelay):
		}
	}
}

// serverSubscription is the watcher's subscription across reconnects.
type serverSubscription struct {
	url, token, clientHeader string
	trigger                  chan<- struct{}
	// lastID is the id of the last change event received, which the next
	// connection resumes after.
	lastID string
}

// fire signals a rerun; a full trigger buffer already has one pending.
func (sub *serverSubscription) fire() {
	select {
	case sub.trigger <- struct{}{}:
	default:
	}
}

// read opens one /v1/events connection and signals trigger for every change
// event and for a _resync line, until the stream ends or ctx is done. reopen
// marks a connection that follows a dropped one.
func (sub *serverSubscription) read(ctx context.Context, client *http.Client, reopen bool) {
	url := sub.url
	if sub.lastID != "" {
		url += "&after=" + neturl.QueryEscape(sub.lastID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return
	}
	// spec: §6.3.2 — /v1/events is not exempt from identity verification, so the
	// subscription carries the same credential the one-shot sync fetch sends. A
	// registry with an identity provider configured rejects it otherwise, and the
	// watcher would reconnect forever without ever triggering a run.
	if sub.token != "" {
		req.Header.Set("Authorization", "Bearer "+sub.token)
	}
	if sub.clientHeader != "" {
		req.Header.Set(audit.ClientHeader, sub.clientHeader)
	}
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Returning silently here is why a rejected subscription looked like an
		// idle one: the caller reconnects on a fixed delay, so an auth failure
		// presents as a watcher that never triggers rather than as an error.
		log.Printf("watch: /v1/events subscription rejected: HTTP %d; retrying in %s", resp.StatusCode, serverWatchReconnectDelay)
		return
	}
	if reopen && sub.lastID == "" {
		sub.fire()
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		if ctx.Err() != nil {
			return
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var ev struct {
			Event string `json:"event"`
			ID    string `json:"id"`
		}
		if json.Unmarshal([]byte(line), &ev) != nil || ev.Event == "" || ev.Event == "_heartbeat" {
			continue
		}
		if ev.ID != "" {
			sub.lastID = ev.ID
		}
		sub.fire()
	}
}
