package source

import (
	"context"
	"fmt"
	"os"
	"time"
)

// Local is the built-in filesystem source provider (§4.6 source types).
type Local struct{}

// ID returns "local".
func (Local) ID() string { return "local" }

// Trigger returns TriggerManual; local sources re-scan on demand via
// `podium layer reingest <id>` (§7.3.1).
func (Local) Trigger() TriggerModel { return TriggerManual }

// CheckConfig refuses a configuration that names no path with
// ErrInvalidConfig, the refusal Snapshot returns before it reads, so a caller
// can refuse it before it starts a cycle.
func (Local) CheckConfig(cfg LayerConfig) error {
	if cfg.Path == "" {
		return fmt.Errorf("%w: local source requires path", ErrInvalidConfig)
	}
	return nil
}

// Snapshot opens the layer's configured filesystem path and returns a
// Snapshot exposing it as an fs.FS.
func (l Local) Snapshot(_ context.Context, cfg LayerConfig) (*Snapshot, error) {
	if err := l.CheckConfig(cfg); err != nil {
		return nil, err
	}
	// spec: §6.10 — a path that cannot be stat'd is unreachable whatever the
	// reason. A permission failure is the same condition as a missing
	// directory, so it carries ingest.source_unreachable rather than falling
	// through unclassified to registry.unavailable.
	if _, err := os.Stat(cfg.Path); err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrSourceUnreachable, cfg.Path, err)
	}
	return &Snapshot{
		Reference: cfg.Path,
		Files:     ConfinedFS(cfg.Path),
		CreatedAt: time.Now().UTC(),
	}, nil
}
