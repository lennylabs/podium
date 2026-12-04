package storetest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// layerUpdateWithReset covers the write of a layer update that carries the
// §4.7.11 mark reset: it stores the policy, the cleared mark, and the
// recorded commit in one write, returns the record it replaced, keeps the
// rest of the record, and takes no ingest claim. A cycle that claimed the
// layer before the write keeps its claim, and its record write that advances
// the mark fails the comparison, so the restored commit stays. A failed
// trust or visibility condition and a row the store does not hold as live
// write nothing.
//
// Spec: §4.7.11 (Mark reset), §7.3.1 (Patch semantics on the update body)
func layerUpdateWithReset(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	alice := []store.TrustRequirement{{Signers: []store.TrustSigner{{Issuer: "i", Identity: "alice@acme.com", AnySource: true, AnyRef: true}}}}
	must(t, s.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "L", SourceType: "local", LocalPath: "/x", Groups: []string{"g"},
		TrustMode: "require", TrustRequirements: alice, CreatedAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}))
	t1 := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	at := t1.Add(time.Hour)
	first, _, err := s.ClaimLayerIngest(ctx, "t", "L", "c1")
	must(t, err)
	must(t, s.WriteLayerAttestation(ctx, "t", "L", "c1", store.AttestationWrite{Status: "ok", CheckedAt: at, Advance: true, Mark: t1, Commit: "aaa",
		ReadPolicy: store.PolicyOf(first)}))
	// The cycle c2 claims the layer and reads the mark and the commit before
	// the update.
	claimed, _, err := s.ClaimLayerIngest(ctx, "t", "L", "c2")
	must(t, err)
	var got []string
	view := func(label string, err error) {
		cfg, gerr := s.GetLayerConfig(ctx, "t", "L")
		must(t, gerr)
		got = append(got, fmt.Sprintf("%s: %v %s mode=%s types=%v root=%s path=%s groups=%v", label, err, recordView(cfg),
			cfg.TrustMode, cfg.TrustRequireTypes, cfg.TrustLayerRoot, cfg.LocalPath, cfg.Groups))
	}
	next := claimed
	next.TrustMode, next.TrustRequirements, next.TrustRequireTypes, next.TrustLayerRoot = "warn", nil, []string{"skill"}, "skills"
	next.LocalPath, next.Groups = "/y", nil
	// Failed conditions write nothing.
	other := []store.TrustRequirement{}
	_, err = s.PutLayerConfigWithReset(ctx, next, "bbb", store.LayerWriteConditions{Trust: &other})
	view("trust changed", err)
	state := claimed.VisibilityState()
	state.Visibility.Organization = true
	_, err = s.PutLayerConfigWithReset(ctx, next, "bbb", store.LayerWriteConditions{Visibility: &state})
	view("visibility changed", err)
	// The write keeps the held visibility without a visibility condition.
	prior, err := s.PutLayerConfigWithReset(ctx, next, "bbb", store.LayerWriteConditions{Trust: &alice})
	view("reset", err)
	got = append(got, "prior "+recordView(store.LayerConfig{AttestationRecord: prior}))
	// c2 still holds the claim: its advancing record write fails the
	// comparison, and a write that does not advance the mark applies.
	view("advance", s.WriteLayerAttestation(ctx, "t", "L", "c2", store.AttestationWrite{Status: "ok", CheckedAt: at, Advance: true,
		Mark: t1.Add(time.Minute), Commit: "ccc", ReadMark: claimed.Mark, ReadCommit: claimed.Commit, ReadPolicy: store.PolicyOf(claimed)}))
	view("status", s.WriteLayerAttestation(ctx, "t", "L", "c2", store.AttestationWrite{Status: "ingest.attestation_stale", CheckedAt: at}))
	// The reset is a guarded write: a write built from the row read before
	// it carries the earlier revision and writes nothing (§7.3.1 Concurrent
	// writes of a layer).
	held, err := s.GetLayerConfig(ctx, "t", "L")
	must(t, err)
	state = held.VisibilityState()
	_, err = s.PutLayerConfigWithReset(ctx, next, "", store.LayerWriteConditions{Visibility: &state})
	view("stale revision", err)
	// With a visibility condition the write applies the visibility it
	// carries.
	next.Revision = held.Revision
	_, err = s.PutLayerConfigWithReset(ctx, next, "", store.LayerWriteConditions{Visibility: &state})
	view("with visibility", err)
	absent := next
	absent.ID = "absent"
	_, absentErr := s.PutLayerConfigWithReset(ctx, absent, "", store.LayerWriteConditions{})
	again := next
	again.CreatedAt = next.CreatedAt.Add(time.Hour)
	_, againErr := s.PutLayerConfigWithReset(ctx, again, "", store.LayerWriteConditions{})
	must(t, s.DeleteLayerConfig(ctx, "t", "L"))
	_, deletedErr := s.PutLayerConfigWithReset(ctx, next, "", store.LayerWriteConditions{})
	got = append(got, fmt.Sprint(errors.Is(absentErr, store.ErrNotFound), errors.Is(againErr, store.ErrNotFound), errors.Is(deletedErr, store.ErrNotFound)))
	mark := t1.Format(time.RFC3339Nano)
	checked := at.Format(time.RFC3339Nano)
	want := []string{
		"trust changed: " + store.ErrTrustRequirementsChanged.Error() + " " + mark + "|aaa|ok|map[]|0|" + checked + " mode=require types=[] root= path=/x groups=[g]",
		"visibility changed: " + store.ErrVisibilityChanged.Error() + " " + mark + "|aaa|ok|map[]|0|" + checked + " mode=require types=[] root= path=/x groups=[g]",
		"reset: <nil> -|bbb|ok|map[]|0|" + checked + " mode=warn types=[skill] root=skills path=/y groups=[g]",
		"prior " + mark + "|aaa|ok|map[]|0|" + checked,
		"advance: " + store.ErrIngestSuperseded.Error() + " -|bbb|ok|map[]|0|" + checked + " mode=warn types=[skill] root=skills path=/y groups=[g]",
		"status: <nil> -|bbb|ingest.attestation_stale|map[]|0|" + checked + " mode=warn types=[skill] root=skills path=/y groups=[g]",
		"stale revision: " + store.ErrLayerChanged.Error() + " -|bbb|ingest.attestation_stale|map[]|0|" + checked + " mode=warn types=[skill] root=skills path=/y groups=[g]",
		"with visibility: <nil> -||ingest.attestation_stale|map[]|0|" + checked + " mode=warn types=[skill] root=skills path=/y groups=[]",
		"true true true",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// layerRecordWriteComparesPolicy covers the policy comparison of a record
// write that advances the mark: with the stored mark and commit equal to
// the values the cycle read, the write applies while the layer stores the
// policy the cycle read at its claim, in its stored form, and is refused
// as superseded, writing nothing, once another policy is stored, as after a
// mark reset that leaves the record as stored and changes the policy. A
// write that does not advance the mark compares no policy.
//
// Spec: §4.7.11 (Attestation mark, Mark reset)
func layerRecordWriteComparesPolicy(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	alice := []store.TrustRequirement{{Signers: []store.TrustSigner{{Issuer: "i", Identity: "alice@acme.com", AnySource: true, AnyRef: true}}}}
	must(t, s.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "L", SourceType: "local", LocalPath: "/x",
		TrustMode: "require", TrustRequirements: alice, TrustRequireTypes: []string{"skill"}, TrustLayerRoot: "skills"}))
	t1 := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	claimed, _, err := s.ClaimLayerIngest(ctx, "t", "L", "c1")
	must(t, err)
	advance := store.AttestationWrite{Status: "ok", CheckedAt: t1, Advance: true, Mark: t1, ReadMark: claimed.Mark, ReadCommit: claimed.Commit,
		ReadPolicy: store.PolicyOf(claimed)}
	var got []string
	note := func(label string, err error) {
		cfg, gerr := s.GetLayerConfig(ctx, "t", "L")
		must(t, gerr)
		got = append(got, fmt.Sprintf("%s: %v %s", label, errors.Is(err, store.ErrIngestSuperseded), recordView(cfg)))
	}
	// A reset that leaves the mark empty and the commit as stored, with
	// each policy member changed in turn.
	// Each reset is a guarded write, so it carries the revision of the row
	// as the store holds it before the write (§7.3.1 Concurrent writes of a
	// layer).
	revised := func(c store.LayerConfig) store.LayerConfig {
		held, err := s.GetLayerConfig(ctx, "t", "L")
		must(t, err)
		c.Revision = held.Revision
		return c
	}
	for _, change := range []func(*store.LayerConfig){
		func(c *store.LayerConfig) { c.TrustMode = "warn" },
		func(c *store.LayerConfig) { c.TrustRequirements = nil },
		func(c *store.LayerConfig) { c.TrustRequireTypes = []string{"hook"} },
		func(c *store.LayerConfig) { c.TrustLayerRoot = "other" },
	} {
		next := claimed
		change(&next)
		_, err := s.PutLayerConfigWithReset(ctx, revised(next), "", store.LayerWriteConditions{})
		must(t, err)
		note("changed", s.WriteLayerAttestation(ctx, "t", "L", "c1", advance))
		_, err = s.PutLayerConfigWithReset(ctx, revised(claimed), "", store.LayerWriteConditions{})
		must(t, err)
	}
	note("failure", s.WriteLayerAttestation(ctx, "t", "L", "c1", store.AttestationWrite{Status: "ingest.attestation_missing", CheckedAt: t1}))
	note("kept", s.WriteLayerAttestation(ctx, "t", "L", "c1", advance))
	mark := t1.Format(time.RFC3339Nano)
	checked := t1.Format(time.RFC3339Nano)
	want := []string{
		"changed: true -|||map[]|0|-", "changed: true -|||map[]|0|-", "changed: true -|||map[]|0|-", "changed: true -|||map[]|0|-",
		"failure: false -||ingest.attestation_missing|map[]|0|" + checked,
		"kept: false " + mark + "||ok|map[]|0|" + checked,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
