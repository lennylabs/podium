package serverboot

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"time"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/embedding"
	"github.com/lennylabs/podium/pkg/metrics"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// vectorDrainWorker reconciles the §4.7.2 transactional vector outbox: it
// embeds each pending row's composed text and writes the vector to the external
// backend, retrying with exponential backoff on failure. After each pass it
// publishes the outbox depth to the §13.8 podium_vector_outbox_depth gauge and
// emits a vector.outbox_lagging audit event when its write of the deployment's
// lagging state records the outbox's entry into it (§13.1.3).
type vectorDrainWorker struct {
	outbox    store.VectorOutbox
	vec       vector.Provider
	embedder  embedding.Provider
	interval  time.Duration
	batch     int
	lagDepth  int
	lagAge    time.Duration
	metrics   *metrics.Registry
	onLagging func(depth int, oldestAge time.Duration)
	// onWritten runs once per pass that listed the outbox, after every row of
	// the pass is drained, with the rows whose vectors reached the backend and
	// were marked done; written is empty on a pass that wrote nothing. The
	// §7.3.1 overlap computation hooks here so it runs once the artifacts'
	// vectors are in the managed index, reads the served set once per pass
	// rather than once per row, and retries on later passes a computation
	// whose stored vector the backend did not return yet. Nil runs nothing.
	onWritten func(ctx context.Context, written []outboxWrite)
	// redact removes credentials from a drain error before the row records
	// it and the log line carries it (§4.7). The zero value still removes URL
	// userinfo, query strings, and connection-string passwords.
	redact outboxRedactor
	// layers resolves the layer a row's vector is written for and whether
	// that layer is still registered (§4.7). Nil writes every row with the
	// layer it records.
	layers outboxLayerStore
	// rekey is the §13.4 re-key work list, whose entry each write releases.
	// Nil releases nothing.
	rekey store.VectorRekey
	// drainRekey runs one pass of the re-key drain before each outbox pass.
	// Nil runs none.
	drainRekey func(ctx context.Context)
	// lag holds the deployment's outbox lagging state, which every replica
	// that shares the store writes (§13.1.3), so one entry records one event
	// however many replicas drain. Nil records no event.
	lag lagStateWriter
	// lagStateFailing records that the last read or write of the lagging
	// state failed, so a store that keeps failing, such as a read-only one,
	// logs once until a pass succeeds again rather than once per pass.
	lagStateFailing bool
}

// lagStateWriter reads and writes the deployment flag that holds the §4.7
// outbox lagging state. The store implements it.
type lagStateWriter interface {
	DeploymentFlag(ctx context.Context, name string) (bool, error)
	SetDeploymentFlag(ctx context.Context, name string, value bool, now time.Time) (bool, error)
}

// outboxLayerStore is the store read the drain worker needs to keep a row's
// vector inside a registered layer.
type outboxLayerStore interface {
	GetLayerConfig(ctx context.Context, tenantID, id string) (store.LayerConfig, error)
	ListDeletedLayerConfigs(ctx context.Context, tenantID string) ([]store.LayerConfig, error)
	GetManifest(ctx context.Context, tenantID, layerID, artifactID, version string) (store.ManifestRecord, error)
}

// rowAction is what a drain pass does with one outbox row.
type rowAction int

const (
	// rowWrite writes the row's vector.
	rowWrite rowAction = iota
	// rowDrop marks the row done without writing it.
	rowDrop
	// rowHold leaves the row pending without writing it, for a later pass.
	rowHold
)

// rowLayer returns the layer the row's vector is written for and what the
// pass does with the row. A row that records no layer takes its manifest's
// layer. A row whose layer is unregistered but not yet purged is held: a
// restore makes it writable again, and the §8.4 purge deletes it with the
// layer. A row whose manifest is gone, or whose layer has no record, purged
// or never registered, is dropped, so a drained row never writes a vector of
// a layer that is not registered.
//
// Spec: §4.7, §8.4
func (w *vectorDrainWorker) rowLayer(ctx context.Context, p store.VectorPending) (string, rowAction, error) {
	if w.layers == nil {
		return p.Layer, rowWrite, nil
	}
	layerID := p.Layer
	if layerID == "" {
		// Spec: §13.4 (Key migrations) — the key migration gave every row
		// whose manifest names a layer that layer, so a row that records none
		// can only belong to a manifest stored with no layer.
		m, err := w.layers.GetManifest(ctx, p.TenantID, "", p.ArtifactID, p.Version)
		if errors.Is(err, store.ErrNotFound) {
			return "", rowDrop, nil
		}
		if err != nil {
			return "", rowHold, err
		}
		layerID = m.Layer
	}
	// A manifest stored with no layer names nothing to check; its vector is
	// written without one and matches no search query (§4.7).
	if layerID == "" {
		return "", rowWrite, nil
	}
	action, err := w.layerAction(ctx, p.TenantID, layerID)
	switch {
	case err != nil:
		return "", rowHold, err
	case action == rowDrop:
		return "", rowDrop, nil
	case action == rowHold:
		return layerID, rowHold, nil
	}
	return w.servedRow(ctx, p, layerID)
}

// layerAction reports what the layer's state does with a row of it: write
// when the layer is registered, hold when it is unregistered but not purged,
// and drop when the store holds no row of it.
func (w *vectorDrainWorker) layerAction(ctx context.Context, tenantID, layerID string) (rowAction, error) {
	_, err := w.layers.GetLayerConfig(ctx, tenantID, layerID)
	if err == nil {
		return rowWrite, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return rowHold, err
	}
	deleted, err := w.layers.ListDeletedLayerConfigs(ctx, tenantID)
	if err != nil {
		return rowHold, err
	}
	for _, cfg := range deleted {
		if cfg.ID == layerID {
			return rowHold, nil
		}
	}
	return rowDrop, nil
}

// hold reschedules a row whose layer is unregistered but not yet purged,
// with the retry backoff, so a restore within the recovery window writes its
// vector. The row is marked held, which leaves it out of the outbox depth and
// age, so a layer unregistered with rows pending does not raise
// vector.outbox_lagging for the length of its recovery window.
func (w *vectorDrainWorker) hold(ctx context.Context, p store.VectorPending, layerID string, now time.Time) {
	backoff := w.backoff(p.Attempts)
	msg := fmt.Sprintf("layer %q is unregistered; the row waits for a restore or the purge", layerID)
	_ = w.outbox.MarkVectorPendingHeld(ctx, p.TenantID, p.Layer, p.ArtifactID, p.Version, now.Add(backoff), msg)
	log.Printf("vector outbox: held %s@%s: %s; next check in %s", p.ArtifactID, p.Version, msg, backoff)
}

// servedRow writes a row of a registered layer only when the store serves its
// version: a registration over the layer's ID or a §7.3.1 removal may have
// soft-deleted the version after the row was queued, and writing it would put
// a vector of content no longer served under a key a later version can take.
//
// Spec: §4.7, §8.4
func (w *vectorDrainWorker) servedRow(ctx context.Context, p store.VectorPending, layerID string) (string, rowAction, error) {
	_, err := w.layers.GetManifest(ctx, p.TenantID, layerID, p.ArtifactID, p.Version)
	switch {
	case errors.Is(err, store.ErrNotFound):
		// An unregister that landed after the layer read soft-deletes the
		// version too: read the layer again, so such a row is held for a
		// restore rather than dropped. Only a version unserved while its
		// layer stays registered, or whose layer is gone, is dropped.
		action, err := w.layerAction(ctx, p.TenantID, layerID)
		if err != nil || action == rowHold {
			return layerID, rowHold, err
		}
		return "", rowDrop, nil
	case err != nil:
		return "", rowHold, err
	}
	return layerID, rowWrite, nil
}

// outboxWrite is one outbox row a pass wrote to the backend: the row, and
// the vector the pass wrote with the model that produced it. vec is nil when
// a self-embedding backend embedded the row's text itself.
type outboxWrite struct {
	row   store.VectorPending
	vec   []float32
	model string
}

// runOnce runs one pass of the re-key drain, then drains one batch of
// eligible outbox rows and republishes the depth gauge. The re-key pass runs
// first, so a row it queues for an embedding is drained in the same pass.
func (w *vectorDrainWorker) runOnce(ctx context.Context, now time.Time) {
	if w.drainRekey != nil {
		w.drainRekey(ctx)
	}
	rows, err := w.outbox.ListVectorPending(ctx, w.batch, now)
	if err != nil {
		log.Printf("vector outbox: list pending: %v", err)
		return
	}
	var written []outboxWrite
	for _, p := range rows {
		layerID, action, err := w.rowLayer(ctx, p)
		if err == nil && action == rowDrop {
			log.Printf("vector outbox: dropped %s@%s: its layer %q is not registered", p.ArtifactID, p.Version, p.Layer)
			_ = w.outbox.MarkVectorPendingDone(ctx, p.TenantID, p.Layer, p.ArtifactID, p.Version, p.EnqueueID)
			continue
		}
		if err == nil && action == rowHold {
			w.hold(ctx, p, layerID, now)
			continue
		}
		// The row stays addressed by the layer its key holds, which is empty
		// for a row of a manifest stored with no layer.
		keyLayer := p.Layer
		p.Layer = layerID
		out := outboxWrite{}
		if err == nil {
			out, err = w.drainRow(ctx, p)
		}
		if err != nil {
			backoff := w.backoff(p.Attempts)
			msg := w.redact.text(err)
			_ = w.outbox.MarkVectorPendingRetry(ctx, p.TenantID, keyLayer, p.ArtifactID, p.Version, now.Add(backoff), msg)
			log.Printf("vector outbox: drain %s@%s failed (attempt %d): %s; retry in %s",
				p.ArtifactID, p.Version, p.Attempts+1, msg, backoff)
			continue
		}
		// Spec: §4.7 — the completion removes the row only while it is still
		// the enqueue this attempt read, so a row the re-key drain queued again
		// during the attempt is written again.
		_ = w.outbox.MarkVectorPendingDone(ctx, p.TenantID, keyLayer, p.ArtifactID, p.Version, p.EnqueueID)
		written = append(written, out)
	}
	if w.onWritten != nil {
		w.onWritten(ctx, written)
	}
	w.publishStats(ctx, now)
}

// drainRow embeds and writes one pending row to the external backend, and
// returns what it wrote. A self-embedding backend takes the raw text;
// otherwise the configured embedder produces the vector first, and the write
// carries it so the §7.3.1 overlap computation queries with it rather than
// reading it back.
func (w *vectorDrainWorker) drainRow(ctx context.Context, p store.VectorPending) (outboxWrite, error) {
	// Spec: §13.4 (Key migrations) — the write marks the row's re-key entry
	// before its backend write, so a re-key drain whose last step follows
	// queues the row again.
	if w.rekey != nil {
		if err := core.MarkVectorRekey(ctx, w.rekey, p.TenantID, p.Layer, p.ArtifactID, p.Version); err != nil {
			return outboxWrite{}, err
		}
	}
	out, err := w.writeRow(ctx, p)
	if err != nil {
		return out, err
	}
	// Spec: §13.4 (Key migrations) — the write of the row's vector under its
	// new ID releases the row's re-key entry and its old ID, so the re-key
	// drain never moves the older vector over this one. A failed release
	// fails the row, which the retry writes again.
	if w.rekey != nil {
		if err := core.ReleaseOldVectorID(ctx, w.rekey, w.vec, p.TenantID, p.Layer, p.ArtifactID, p.Version); err != nil {
			return outboxWrite{}, err
		}
	}
	return out, nil
}

// writeRow embeds and writes one pending row under its per-layer key.
func (w *vectorDrainWorker) writeRow(ctx context.Context, p store.VectorPending) (outboxWrite, error) {
	if w.embedder == nil && vector.SelfEmbeds(w.vec) {
		return outboxWrite{row: p}, w.vec.(vector.TextVectorizer).PutText(ctx, p.TenantID, p.Layer, p.ArtifactID, p.Version, p.Text)
	}
	if w.embedder == nil {
		return outboxWrite{}, fmt.Errorf("no embedder configured for external vector backend")
	}
	vecs, err := w.embedder.Embed(ctx, []string{p.Text})
	if err != nil {
		return outboxWrite{}, fmt.Errorf("embed: %w", err)
	}
	if len(vecs) != 1 {
		return outboxWrite{}, fmt.Errorf("embed: expected 1 vector, got %d", len(vecs))
	}
	if err := w.vec.Put(ctx, p.TenantID, p.Layer, p.ArtifactID, p.Version, vecs[0]); err != nil {
		return outboxWrite{}, err
	}
	return outboxWrite{row: p, vec: vecs[0], model: w.embedder.Model()}, nil
}

// backoff returns the retry delay for a row that has already failed `attempts`
// times: the poll interval doubled per attempt, capped at one hour.
func (w *vectorDrainWorker) backoff(attempts int) time.Duration {
	d := w.interval
	for i := 0; i < attempts && d < time.Hour; i++ {
		d *= 2
	}
	if d > time.Hour {
		d = time.Hour
	}
	return d
}

// publishStats updates the depth gauge, reads the deployment's lagging state,
// and writes it only when the state it computed differs from the state it
// read. It fires the lagging callback only when its own conditional write
// changed the state to lagging: a write that another replica made first, a
// write to not lagging, and a read or write that failed fire nothing.
//
// Spec: §4.7, §13.1.3
func (w *vectorDrainWorker) publishStats(ctx context.Context, now time.Time) {
	depth, oldest, err := w.outbox.VectorOutboxStats(ctx)
	if err != nil {
		return
	}
	if w.metrics != nil {
		w.metrics.SetVectorOutboxDepth(int64(depth))
	}
	var age time.Duration
	if !oldest.IsZero() {
		age = now.Sub(oldest)
	}
	lagging := (w.lagDepth > 0 && depth >= w.lagDepth) || (w.lagAge > 0 && age >= w.lagAge)
	if w.lag == nil {
		return
	}
	changed, err := w.writeLagState(ctx, lagging, now)
	if err != nil {
		if !w.lagStateFailing {
			log.Printf("vector outbox: record the lagging state: %v; no lagging event until a pass records it", err)
		}
		w.lagStateFailing = true
		return
	}
	if w.lagStateFailing {
		log.Printf("vector outbox: the lagging state is recorded again")
		w.lagStateFailing = false
	}
	if changed && lagging && w.onLagging != nil {
		w.onLagging(depth, age)
	}
}

// writeLagState writes lagging to the deployment's lagging state when the
// stored state differs, and reports whether its write changed it.
//
// Spec: §13.1.3
func (w *vectorDrainWorker) writeLagState(ctx context.Context, lagging bool, now time.Time) (bool, error) {
	stored, err := w.lag.DeploymentFlag(ctx, store.FlagVectorOutboxLagging)
	if err != nil || stored == lagging {
		return false, err
	}
	return w.lag.SetDeploymentFlag(ctx, store.FlagVectorOutboxLagging, lagging, now)
}

// startVectorOutboxWorker launches the §4.7.2 drain worker when the store
// supports the outbox and a vector backend is configured. It mirrors the
// retention/anchor scheduler goroutine pattern: an immediate pass, then one per
// tick, until ctx is cancelled (the server's lifecycle context). The worker
// runs as one of writers, so a shutdown cancels it and waits for its pass in
// flight, and the semantic overlap computation that pass runs, before it
// closes the store (§13.12 PODIUM_SHUTDOWN_TIMEOUT).
func startVectorOutboxWorker(ctx context.Context, cfg *Config, st store.Store, vec vector.Provider, embedder embedding.Provider, mreg *metrics.Registry, auditSink audit.Sink, tenantID string, onWritten func(context.Context, []outboxWrite), drainRekey func(context.Context), writers *backgroundWriters) {
	ob, ok := st.(store.VectorOutbox)
	if !ok {
		return
	}
	if vec == nil {
		log.Printf("warning: vector outbox drain worker disabled (no vector backend opened); pending embeddings will queue")
		return
	}
	interval := time.Duration(cfg.vectorOutboxInterval) * time.Second
	if interval <= 0 {
		interval = 5 * time.Second
	}
	w := &vectorDrainWorker{
		outbox:    ob,
		vec:       vec,
		embedder:  embedder,
		interval:  interval,
		batch:     cfg.vectorOutboxBatch,
		lagDepth:  cfg.vectorOutboxLagDepth,
		lagAge:    time.Duration(cfg.vectorOutboxLagAge) * time.Second,
		metrics:   mreg,
		onLagging: vectorOutboxLaggingCallback(auditSink, tenantID),
		onWritten: onWritten,
		redact:    newOutboxRedactor(cfg.outboxSecrets()...),
		layers:    st,
		rekey:     st,
		lag:       st,
		// Spec: §13.4 (Key migrations) — the re-key drain runs with the
		// outbox drain, after the registry serves, at its interval.
		drainRekey: drainRekey,
	}
	writers.Go("vector outbox drain", func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		// An immediate pass, then one per tick, until ctx is cancelled.
		for {
			w.runOnce(ctx, time.Now().UTC())
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	})
	log.Printf("vector outbox: drain worker running (interval=%s, backend=%s, lag_depth=%d, lag_age=%ds)",
		interval, vec.ID(), cfg.vectorOutboxLagDepth, cfg.vectorOutboxLagAge)
}

// vectorOutboxLaggingCallback returns the §4.7.2 lagging notifier: it logs and,
// when an audit sink is configured, records a vector.outbox_lagging event with
// the observed depth and oldest-row age so operators can alert on a backed-up
// external backend.
func vectorOutboxLaggingCallback(sink audit.Sink, tenantID string) func(int, time.Duration) {
	return func(depth int, age time.Duration) {
		log.Printf("vector outbox lagging: depth=%d oldest_age=%s", depth, age)
		if sink == nil {
			return
		}
		// Spec: §8.1: vector.outbox_lagging describes the registry as a whole, so it records no tenant.
		_ = sink.Append(context.Background(), audit.Event{
			Type:   audit.EventType("vector.outbox_lagging"),
			Caller: "system",
			Target: tenantID,
			Context: map[string]string{
				"depth":              strconv.Itoa(depth),
				"oldest_age_seconds": strconv.Itoa(int(age.Seconds())),
			},
		})
	}
}
