package layer_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/store"
)

// mirrorCase is one case of testdata/trust_policy_mirror.json, which the web
// UI's Trust section reads as well (web/ui/src/trustpolicy.test.ts).
type mirrorCase struct {
	Name   string   `json:"name"`
	Text   string   `json:"text"`
	Mode   string   `json:"mode"`
	Types  []string `json:"types"`
	Want   string   `json:"want"`
	Reason string   `json:"reason"`
}

// registryReasons are the rules the web UI's Trust section leaves to the
// registry, because their outcome reads the registry's state, each with the
// text the registry's refusal carries for it. A registry case names one, and
// the refusal must carry its text, so a case the registry refuses on a rule
// the section claims to apply cannot pass as a registry case.
var registryReasons = map[string]string{
	// The configured Sigstore instances (layer.checkSigner).
	"instance": "which this registry does not configure",
	// The parse of a key-based signer's PEM block.
	"public_key": sign.ErrAttestationKeyInvalid.Error(),
	// The URI-identity rule, read after the registry derives the binding.
	"uri_binding": "a signer with a URI identity names no source binding and no any_source",
}

// Spec: §4.7.11 (Requirements file, Policy rules), §13.10 — the web UI's
// Trust section reads a requirements file and applies the policy rules the
// policy settles alone as the registry does, and leaves the rules that read
// the registry's state to it. Each case is read here as the registry reads
// it, for a local layer on a registry that configures public-good alone and
// sets no trust default:
//   - an admit case is admitted;
//   - a refuse case is refused with a trust policy error;
//   - a registry case is refused with the text of the registry-state rule
//     its reason names;
//   - a client_refuses case names one member twice in an object of the
//     file, which the section refuses and ParseRequirementsFile reads.
//
// The web UI's case reads the same file and admits each admit and registry
// case and refuses each refuse and client_refuses case, so the two cannot
// drift apart unnoticed.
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
			checkMirrorCase(t, c)
		})
	}
}

// checkMirrorCase asserts the registry's answer to one case.
func checkMirrorCase(t *testing.T, c mirrorCase) {
	t.Helper()
	err := registryAnswer(c)
	switch c.Want {
	case "admit":
		if err != nil {
			t.Fatalf("refused: %v", err)
		}
	case "refuse":
		if !errors.Is(err, layer.ErrTrustPolicy) {
			t.Fatalf("err = %v, want a trust policy refusal", err)
		}
	case "registry":
		marker, ok := registryReasons[c.Reason]
		if !ok {
			t.Fatalf("reason = %q, want one of the registry-state rules", c.Reason)
		}
		if !errors.Is(err, layer.ErrTrustPolicy) || !strings.Contains(err.Error(), marker) {
			t.Fatalf("err = %v, want a trust policy refusal carrying %q", err, marker)
		}
	case "client_refuses":
		if !namesAMemberTwice(c.Text) {
			t.Fatalf("the text names no member twice, so the Trust section has no ground to refuse what the registry answers with %v", err)
		}
	default:
		t.Fatalf("want = %q, want admit, refuse, registry, or client_refuses", c.Want)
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

// namesAMemberTwice reports whether an object of the text names one member
// twice, comparing names as encoding/json matches a name to a field
// (bytes.EqualFold). The value of layer_roots is not read, so its names are
// not compared.
func namesAMemberTwice(text string) bool {
	dec := json.NewDecoder(bytes.NewReader([]byte(text)))
	var walk func(skip bool) bool
	walk = func(skip bool) bool {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		switch tok {
		case json.Delim('['):
			for dec.More() {
				if walk(skip) {
					return true
				}
			}
			_, _ = dec.Token()
		case json.Delim('{'):
			var seen []string
			for dec.More() {
				key, err := dec.Token()
				if err != nil {
					return false
				}
				name, _ := key.(string)
				for _, prev := range seen {
					if !skip && bytes.EqualFold([]byte(prev), []byte(name)) {
						return true
					}
				}
				seen = append(seen, name)
				if walk(skip || strings.EqualFold(name, "layer_roots")) {
					return true
				}
			}
			_, _ = dec.Token()
		}
		return false
	}
	return walk(false)
}
