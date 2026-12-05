package ingest_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/pkg/layer"
)

// Spec: §4.2 (Length of canonical IDs), §7.3.1 — ingest refuses an artifact
// whose canonical ID is longer than 1024 characters with
// ingest.invalid_artifact and exactly the id_length constraint, and its
// reason gives the limit and holds no part of the ID. An ID of 1024
// characters is stored, the length counts code points rather than bytes, and
// an ID that also holds a control character reports the control-character
// rule, which runs first.
func TestIngest_IDLengthRule(t *testing.T) {
	t.Parallel()
	agent := "---\ntype: agent\nversion: 1.0.0\ndescription: Close the books at month end\n---\n\nbody\n"
	atLimit := testharness.LongID("a", 1024)
	multiAtLimit := testharness.LongID("é", 1024)
	over := testharness.LongID("b", 1025)
	multiOver := testharness.LongID("ü", 1025)
	both := "c\t" + testharness.LongID("c", 1030)
	for name, id := range map[string]string{"atLimit": atLimit, "multiAtLimit": multiAtLimit, "over": over, "multiOver": multiOver} {
		want := 1024
		if strings.HasSuffix(name, "ver") {
			want = 1025
		}
		if n := len([]rune(id)); n != want {
			t.Fatalf("%s has %d code points, want %d", name, n, want)
		}
	}
	if len(multiAtLimit) <= 1024 {
		t.Fatalf("the multi-byte ID has %d bytes, want more than 1024", len(multiAtLimit))
	}
	st := newStore(t)
	files := map[string]string{}
	for _, id := range []string{atLimit, multiAtLimit, over, multiOver, both} {
		files[id+"/ARTIFACT.md"] = agent
	}
	res := erIngest(t, st, "team", files)
	if res.Accepted != 2 || len(res.Rejected) != 3 {
		t.Fatalf("result = %+v, want two accepted and three refusals", res)
	}
	want := map[string]any{"constraint": layer.IDLengthConstraint}
	for _, id := range []string{over, multiOver} {
		rj := erRejection(t, res, id)
		if rj.Code != layer.InvalidArtifactCode || rj.Reason != layer.IDLengthReason || !reflect.DeepEqual(rj.Details, want) {
			t.Errorf("rejection of a %d-character ID = %+v", len([]rune(id)), rj)
		}
		if strings.Contains(rj.Reason, id[:8]) || !strings.Contains(rj.Reason, "1024") || strings.Contains(rj.Reason, "team") {
			t.Errorf("reason %q holds part of the ID, omits the limit, or names the layer", rj.Reason)
		}
		erAssertNotStored(t, st, id, "1.0.0")
	}
	if rj := erRejection(t, res, both); rj.Details["constraint"] != layer.IDControlCharacterConstraint {
		t.Errorf("an over-long ID with a tab reports %v, want the control-character rule", rj.Details)
	}
}
