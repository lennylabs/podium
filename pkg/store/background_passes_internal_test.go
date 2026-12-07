package store

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"
)

// failingExec fails the statement whose position is failAt, counting from 1,
// or returns a result whose affected-row count fails when failAt is 0.
type failingExec struct {
	failAt int
	calls  int
}

// errStatement is the failure failingExec reports.
var errStatement = errors.New("statement failed")

type failingResult struct{}

func (failingResult) LastInsertId() (int64, error) { return 0, nil }
func (failingResult) RowsAffected() (int64, error) { return 0, errStatement }

func (f *failingExec) ExecContext(context.Context, string, ...any) (sql.Result, error) {
	f.calls++
	if f.calls == f.failAt {
		return nil, errStatement
	}
	return failingResult{}, nil
}

// Spec: §13.1.3 — a run claim or a flag write whose statement or whose
// affected-row count fails reports the error, so the replica runs no sweep
// and records no event; nothing is won or changed.
func TestBackgroundPasses_StatementFailuresAreReported(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	type outcome struct {
		won bool
		err error
	}
	var got []outcome
	for _, failAt := range []int{1, 0} {
		ok, err := claimPassRun(ctx, &failingExec{failAt: failAt}, `?`, `background_passes`, PassStoreRetention, "a", now, time.Minute)
		got = append(got, outcome{ok, err})
	}
	for _, failAt := range []int{1, 2, 0} {
		ok, err := setDeploymentFlag(ctx, &failingExec{failAt: failAt}, `$`, `public.deployment_flags`, FlagVectorOutboxLagging, true, now)
		got = append(got, outcome{ok, err})
	}
	for i, o := range got {
		if o.won || !errors.Is(o.err, errStatement) {
			t.Errorf("case %d: won %v, err %v; want nothing won and the statement's error", i, o.won, o.err)
		}
	}
}
