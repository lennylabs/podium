package sync

import (
	"context"
	"errors"
	"testing"

	"github.com/lennylabs/podium/pkg/adapter"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/materialize"
)

// Spec: §6.6.2 — a built-in emitter can place a well-formed resource at a
// reserved path (a skill resource .git/config lands at
// skills/<n>/.git/config), and the render refuses that record before any
// write.
func TestContestRendered_ReservedPathFromBuiltInEmitter(t *testing.T) {
	if err := attest.CheckResourcePath(".git/config"); err != nil {
		t.Fatalf("the well-formed rule refuses .git/config: %v", err)
	}
	src := adapter.Source{ArtifactID: "team/pay", Plugin: adapter.PluginDescriptor{Name: "pack"},
		ArtifactBytes: []byte("---\ntype: skill\nversion: 1.0.0\n---\n"),
		SkillBytes:    []byte("---\nname: pay\ndescription: d\n---\nbody\n"),
		Resources:     map[string][]byte{".git/config": []byte("x")}}
	e := adapter.ClaudeMarketplace{}
	out, err := e.Component(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	units := map[string][]materialize.Unit{
		src.ArtifactID: materialize.OutputUnits(src.ArtifactID, out, e.Units(context.Background(), src, out)),
	}
	err = contestRendered(nil, units)
	var refused *RecordRefusedError
	if !errors.As(err, &refused) || refused.ID != src.ArtifactID {
		t.Fatalf("contestRendered = %v, want a refusal of %s for its reserved path", err, src.ArtifactID)
	}
}
