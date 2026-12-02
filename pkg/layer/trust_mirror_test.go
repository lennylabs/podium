package layer_test

import (
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/store"
)

// mirrorCase is one case of testdata/trust_policy_mirror.json, which the web
// UI's Trust section reads as well (web/ui/src/trustpolicy.test.ts).
type mirrorCase struct {
	Name  string   `json:"name"`
	Text  string   `json:"text"`
	Mode  string   `json:"mode"`
	Types []string `json:"types"`
	Want  string   `json:"want"`
}

// Spec: §4.7.11 (Requirements file, Policy rules), §13.10 — the web UI's
// Trust section reads a requirements file and applies the policy rules the
// policy settles alone as the registry does, and leaves the rules that read
// the registry's state to it. Each case is read here as the registry reads
// it, for a local layer on a registry that configures public-good alone and
// sets no trust default: an admit case is admitted, and a refuse case and a
// registry case are refused with a trust policy error. The web UI's case
// reads the same file and admits each admit and registry case and refuses
// each refuse case, so the two cannot drift apart unnoticed.
func TestTrustPolicyMirror_RegistryAnswers(t *testing.T) {
	raw, err := os.ReadFile("testdata/trust_policy_mirror.json")
	if err != nil {
		t.Fatalf("read the cases: %v", err)
	}
	var doc struct {
		Cases []mirrorCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode the cases: %v", err)
	}
	if len(doc.Cases) == 0 {
		t.Fatal("the file holds no case")
	}
	for _, c := range doc.Cases {
		t.Run(c.Name, func(t *testing.T) {
			err := registryAnswer(c)
			switch c.Want {
			case "admit":
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
			case "refuse", "registry":
				if !errors.Is(err, layer.ErrTrustPolicy) {
					t.Fatalf("err = %v, want a trust policy refusal", err)
				}
			default:
				t.Fatalf("want = %q, want admit, refuse, or registry", c.Want)
			}
		})
	}
}

// registryAnswer reads the case's text as a requirements file and checks the
// policy it gives, with the case's mode and types, for a local layer.
func registryAnswer(c mirrorCase) error {
	file, err := layer.ParseRequirementsFile([]byte(c.Text))
	if err != nil {
		return err
	}
	cfg := store.LayerConfig{SourceType: "local"}.WithTrustPolicy(
		store.TrustPolicy{Mode: c.Mode, Requirements: file.TrustRequirements, RequireTypes: c.Types})
	return layer.CheckTrustPolicy(cfg, nil, "")
}
