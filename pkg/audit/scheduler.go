package audit

import (
	"context"
	"time"

	"github.com/lennylabs/podium/pkg/sign"
)

// Scheduler runs Anchor periodically against the supplied stream. It
// implements the periodic §8.6 local chain-head anchor that
// PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS enables.
//
// The scheduler is best-effort: a failed attempt (a chain-head read,
// signing, or sink write error) is not fatal, and the next tick
// retries. Operators monitor the audit log for `audit.anchored` events
// and the `audit.anchor_failed` events the scheduler emits on failure.
type Scheduler struct {
	// Sink is the stream whose file destination is anchored. A nil stream
	// or one with no file destination makes Run a no-op.
	Sink     *Stream
	Signer   sign.Provider
	Interval time.Duration
	// Now overrides the clock for tests; production leaves nil.
	Now func() time.Time
	// OnFailure is called when Anchor returns an error. The
	// scheduler logs internally; OnFailure is the integration seam
	// for tests + operational notifications.
	OnFailure func(error)
}

// Run blocks until ctx is canceled, calling Anchor every Interval.
// One immediate Anchor fires before the first sleep so an anchor of
// the current head exists promptly after startup.
func (s *Scheduler) Run(ctx context.Context) error {
	if s.Sink.File() == nil || s.Signer == nil {
		return nil
	}
	interval := s.Interval
	if interval <= 0 {
		interval = time.Hour
	}
	if _, err := Anchor(ctx, s.Sink, s.Signer); err != nil {
		s.notifyFailure(ctx, err)
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			if _, err := Anchor(ctx, s.Sink, s.Signer); err != nil {
				s.notifyFailure(ctx, err)
			}
		}
	}
}

// notifyFailure records an audit.anchor_failed event (best-effort) so the
// failure the operator is told to monitor lands in the file and every other
// destination of the stream, then invokes the OnFailure seam. An append error here
// must not mask the original anchor error, so the append result is
// ignored deliberately. spec: §8.6.
func (s *Scheduler) notifyFailure(ctx context.Context, err error) {
	// Spec: §8.1: audit.anchor_failed describes the registry as a whole, so it records no tenant.
	_ = s.Sink.Append(ctx, Event{
		Type:    EventAuditAnchorFailed,
		Caller:  "system:anchor",
		Context: map[string]string{"error": err.Error()},
	})
	if s.OnFailure != nil {
		s.OnFailure(err)
	}
}

// VerifyScheduler periodically re-verifies the audit hash chain, honoring
// §8.6 "Detection of gaps is automated and alerted." It mirrors the anchor
// and retention schedulers: one immediate pass on start, then every
// Interval until ctx is canceled.
//
// On a detected gap (Verify returns ErrChainBroken) the scheduler records
// an audit.gap_detected event best-effort through the stream, so every
// destination of the stream (the §8.6 operational backstop) surfaces the
// break even when OnGap is unconfigured, then invokes OnGap for in-process
// alerting. spec: §8.6.
type VerifyScheduler struct {
	// Sink is the stream whose file destination is verified. A nil stream
	// or one with no file destination makes Run a no-op.
	Sink     *Stream
	Interval time.Duration
	// OnGap is called when Verify detects a chain gap. The scheduler
	// records the gap in the audit log regardless; OnGap is the
	// integration seam for tests and operational notifications.
	OnGap func(error)
	// OnRegression is called with the hashes of the version regressions a
	// pass finds, recorded or not, so the registry logs its warning on every
	// pass while the file holds one.
	OnRegression func(hashes []string)
}

// Run blocks until ctx is canceled, verifying the chain every Interval.
func (s *VerifyScheduler) Run(ctx context.Context) error {
	if s.Sink.File() == nil {
		return nil
	}
	interval := s.Interval
	if interval <= 0 {
		interval = time.Hour
	}
	s.verifyOnce(ctx)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			s.verifyOnce(ctx)
		}
	}
}

func (s *VerifyScheduler) verifyOnce(ctx context.Context) {
	report, err := s.Sink.Check(ctx)
	s.recordRegressions(ctx, report)
	if err == nil {
		return
	}
	// Record the gap so it is tamper-evident in the log and mirrored to
	// SIEM. The gap_detected event chains off the (broken) head; the
	// underlying break persists across passes until an operator repairs
	// the log, so each pass re-alerts while the gap remains.
	// Spec: §8.1: audit.gap_detected describes the registry as a whole, so it records no tenant.
	_ = s.Sink.Append(ctx, Event{
		Type:    EventAuditGapDetected,
		Caller:  "system:verify",
		Context: map[string]string{"error": err.Error()},
	})
	if s.OnGap != nil {
		s.OnGap(err)
	}
}

// recordRegressions appends one audit.version_regressed event for each
// version regression that no event of the file records yet, with the
// regressing record's hash as Target, and reports every regression to
// OnRegression. A regression alone appends no audit.gap_detected event,
// because the file still verifies. Like the gap event, the regression
// event describes the registry as a whole and records no tenant.
//
// Spec: §8.6 (Link lengths and version regressions)
func (s *VerifyScheduler) recordRegressions(ctx context.Context, report Report) {
	if len(report.Regressions) == 0 {
		return
	}
	// OnRegression runs first, so a reader that sees the event in the file
	// also sees the warning the registry logs for it.
	if s.OnRegression != nil {
		s.OnRegression(report.Regressions)
	}
	for _, hash := range report.Unrecorded() {
		_ = s.Sink.Append(ctx, Event{
			Type:   EventAuditVersionRegressed,
			Caller: "system:verify",
			Target: hash,
		})
	}
}
