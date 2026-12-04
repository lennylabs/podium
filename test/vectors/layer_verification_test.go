package vectors_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/lennylabs/podium/pkg/sync"
)

// layerVerificationYAMLVector is one case of the layer_verification_yaml
// section: the text of a workspace .podium/sync.yaml and how
// defaults.require_layer_verification resolves from it.
type layerVerificationYAMLVector struct {
	Name    string `json:"name"`
	Text    string `json:"text"`
	Outcome string `json:"outcome"`
}

// layerVerificationYAMLCases are the values of the key that every consumer
// must read alike. A tagged scalar is accepted only as !!bool with a YAML
// 1.2 core spelling.
var layerVerificationYAMLCases = map[string]string{
	"absent key":                "defaults:\n  registry: http://r\n",
	"plain true":                "true",
	"plain false":               "false",
	"title case true":           "True",
	"upper case false":          "FALSE",
	"mixed case true":           "tRUE",
	"quoted true":               `"true"`,
	"single quoted false":       `'false'`,
	"quoted title case true":    `"True"`,
	"plain null":                "null",
	"tilde":                     "~",
	"no value":                  "",
	"empty string":              `""`,
	"yes":                       "yes",
	"on":                        "on",
	"one":                       "1",
	"float":                     "1.0",
	"tagged bool true":          "!!bool true",
	"tagged bool False":         "!!bool False",
	"tagged bool yes":           "!!bool yes",
	"tagged bool one":           "!!bool 1",
	"tagged bool mixed case":    "!!bool tRUE",
	"tagged str true":           "!!str true",
	"tagged str empty":          `!!str ""`,
	"tagged null":               "!!null null",
	"tagged int":                "!!int 1",
	"local tag":                 "!custom true",
	"verbatim bool tag":         "!<tag:yaml.org,2002:bool> true",
	"sequence":                  "[true]",
	"mapping":                   "{a: true}",
	"block sequence":            "\n    - true",
	"comment after true":        "true # on",
	"true with trailing spaces": "true   ",
	"quoted true with a space":  `"true "`,
	"binary":                    "!!binary dHJ1ZQ==",
	"timestamp":                 "2001-12-14",
	"tagged bool with spaces":   "!!bool  true",
	"str tagged quoted false":   `!!str "false"`,
	"quoted yes":                `"yes"`,
	"quoted one":                `"1"`,
}

// layerVerificationYAMLVectors resolves each case with
// pkg/sync.LayerVerificationSetting from a workspace that holds the text.
//
// Spec: §4.7.10 (Layer verification setting), §7.5.2
func layerVerificationYAMLVectors(t *testing.T) []layerVerificationYAMLVector {
	t.Helper()
	var out []layerVerificationYAMLVector
	for name, value := range layerVerificationYAMLCases {
		text := value
		if name != "absent key" {
			text = "defaults:\n  require_layer_verification: " + value + "\n"
		}
		ws := t.TempDir()
		if err := os.MkdirAll(filepath.Join(ws, ".podium"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws, ".podium", "sync.yaml"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		required, set, _, err := sync.LayerVerificationSetting(ws, "")
		outcome := "unset"
		switch {
		case errors.Is(err, sync.ErrInvalidLayerVerification):
			outcome = "error"
		case err != nil:
			t.Fatalf("%s: %v", name, err)
		case set && required:
			outcome = "true"
		case set:
			outcome = "false"
		}
		out = append(out, layerVerificationYAMLVector{Name: name, Text: text, Outcome: outcome})
	}
	return out
}

// Spec: §4.7.10 (Layer verification setting) — the outcomes Go reaches are
// the ones the spec admits: only the true and false spellings set the
// setting, an untagged null or empty string leaves it unset, and every
// other value, a tagged scalar other than a core boolean included, fails.
func TestLayerVerificationYAML_Outcomes(t *testing.T) {
	t.Parallel()
	want := map[string]string{
		"absent key": "unset", "plain true": "true", "plain false": "false", "title case true": "true",
		"upper case false": "false", "quoted true": "true", "single quoted false": "false", "plain null": "unset",
		"tilde": "unset", "no value": "unset", "empty string": "unset", "tagged bool true": "true",
		"tagged bool False": "false", "verbatim bool tag": "true", "comment after true": "true",
		"true with trailing spaces": "true", "tagged bool with spaces": "true",
	}
	for _, v := range layerVerificationYAMLVectors(t) {
		w, ok := want[v.Name]
		if !ok {
			w = "error"
		}
		if v.Outcome != w {
			t.Errorf("%s (%q) = %s, want %s", v.Name, v.Text, v.Outcome, w)
		}
	}
}
