package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/audit"

	"github.com/lennylabs/podium/pkg/layer/source"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// markResetKey keys the §4.7.11 mark reset a manual reingest carries in the
// request context the reingest runner receives. The inbound webhook trigger
// carries none.
type markResetKey struct{}

// WithMarkReset returns ctx carrying the mark reset r.
func WithMarkReset(ctx context.Context, r *ingest.MarkReset) context.Context {
	return context.WithValue(ctx, markResetKey{}, r)
}

// MarkResetFromContext returns the mark reset of a manual reingest, nil when
// the request carries none.
func MarkResetFromContext(ctx context.Context) *ingest.MarkReset {
	r, _ := ctx.Value(markResetKey{}).(*ingest.MarkReset)
	return r
}

// markResetRequest is the §4.7.11 mark reset that a reingest body and an
// update body carry.
type markResetRequest struct {
	ResetAttestationMark bool   `json:"reset_attestation_mark,omitempty"`
	ToCommit             string `json:"to_commit,omitempty"`
}

// WithSourceProviders installs the resolver of the source provider of a
// layer's source type. The endpoint reads the provider's lineage declaration
// (source.AnswersLineage) to decide whether a mark reset takes to_commit, as
// the ingest cycle of the layer decides whether to query the lineage.
// Without it the endpoint resolves the built-in providers.
//
// Spec: §4.7.11 (Mark reset), §9.1 (Lineage query)
func (e *LayerEndpoint) WithSourceProviders(fn func(sourceType string) (source.Provider, error)) *LayerEndpoint {
	e.sourceProvider = fn
	return e
}

// answersLineage reports whether the provider of sourceType declares that it
// answers lineage queries. A type no provider resolves answers none.
func (e *LayerEndpoint) answersLineage(sourceType string) bool {
	resolve := e.sourceProvider
	if resolve == nil {
		resolve = func(t string) (source.Provider, error) { return source.BuiltinProvider(t, source.Git{}) }
	}
	p, err := resolve(sourceType)
	return err == nil && source.AnswersLineage(p)
}

// markReset reads the mark reset of a reingest or update body for the stored
// layer cfg, whose source provider declares lineage answers when
// answersLineage is set. to_commit names the commit the reset records, and
// it is refused for a layer whose source provider answers no lineage query,
// for a value longer than 128 bytes, and for a value that is not a full
// hexadecimal commit name. A to_commit without reset_attestation_mark is
// refused, so a reset is never applied by accident.
//
// Spec: §4.7.11 (Mark reset), §7.3.1
func markReset(body markResetRequest, cfg store.LayerConfig, answersLineage bool) (*ingest.MarkReset, error) {
	if !body.ResetAttestationMark {
		if body.ToCommit != "" {
			return nil, fmt.Errorf("to_commit applies only with reset_attestation_mark")
		}
		return nil, nil
	}
	commit := body.ToCommit
	switch {
	case commit == "":
	case !answersLineage:
		return nil, fmt.Errorf("to_commit applies to a layer whose source answers lineage queries; the %s source of layer %s answers none", cfg.SourceType, cfg.ID)
	case len(commit) > source.MaxLineageStringBytes:
		return nil, fmt.Errorf("to_commit holds %d bytes, more than %d", len(commit), source.MaxLineageStringBytes)
	case !fullCommitName(commit):
		return nil, fmt.Errorf("to_commit %q is not a full hexadecimal commit name", commit)
	}
	return &ingest.MarkReset{ToCommit: strings.ToLower(commit)}, nil
}

// fullCommitName reports whether s is a full hexadecimal Git object name: 40
// digits under SHA-1 or 64 under SHA-256.
func fullCommitName(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
			return false
		}
	}
	return true
}

// emitMarkReset records layer.attestation_mark_reset for the reset an update
// applied, with the record it replaced, the commit it named, and the caller,
// as the claim of a reset reingest records it.
//
// Spec: §4.7.11 (Mark reset), §8.1
func (e *LayerEndpoint) emitMarkReset(r *http.Request, id string, replaced store.AttestationRecord, reset *ingest.MarkReset) {
	mark := ""
	if replaced.Mark != nil {
		mark = replaced.Mark.UTC().Format(time.RFC3339Nano)
	}
	m, ok := AuditMetaFromContext(r.Context())
	if !ok {
		m = auditMetaFrom(r, e.caller(r))
	}
	e.emitAudit(r, audit.EventLayerAttestationMarkReset, id, map[string]string{
		"previous_mark":   mark,
		"previous_commit": attest.ReportString(replaced.Commit),
		"to_commit":       reset.ToCommit,
		"caller":          m.Email,
	})
}
