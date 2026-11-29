package vectors_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/sync"
)

// syncYAMLBlockVector is one case of the sync_yaml_block section: the text
// of a workspace sync.yaml and how pkg/sync.ReadAttestationBlock reads its
// defaults.attestation block. Code is config.attestation_policy_unavailable
// for a file that does not load and empty otherwise. The other members are
// the decoded block of a file that loads: PolicyFile and TrustedRootFile as
// the file names them, RootMaxAgeNS in nanoseconds when RootMaxAgeSet, and
// LayerRoots empty when the block sets none.
type syncYAMLBlockVector struct {
	Name            string            `json:"name"`
	Text            string            `json:"text"`
	Code            string            `json:"code"`
	Policy          string            `json:"policy"`
	PolicyFile      string            `json:"policy_file"`
	TrustedRootFile string            `json:"trusted_root_file"`
	RootMaxAgeSet   bool              `json:"root_max_age_set"`
	RootMaxAgeNS    int64             `json:"root_max_age_ns"`
	Overlay         string            `json:"overlay"`
	LayerRoots      map[string]string `json:"layer_roots"`
	PinSigners      bool              `json:"pin_signers"`
}

// syncYAMLBlockTexts are the cases of the sync_yaml_block section, each the
// body of a defaults.attestation block. An empty value is never unset in the
// block, no surrounding whitespace is removed from a value, a layer ID is a
// string, and a key or a layer given twice refuses the file.
//
// Spec: §4.7.11 (Keys), §7.5 (Author attestation), §7.5.2 (defaults.attestation)
var syncYAMLBlockTexts = map[string]string{
	"accepted-every-key": "policy: warn\npolicy_file: p.json\ntrusted_root_file: r.json\n" +
		"root_max_age: 1h30m\noverlay: deny\nlayer_roots: {team: skills, \"123\": a/b}\npin_signers: true\n",
	"accepted-null-values":               "policy:\npolicy_file: ~\ntrusted_root_file: null\nroot_max_age:\noverlay:\nlayer_roots:\npin_signers:\n",
	"accepted-root-max-age-zero":         "root_max_age: \"0\"\n",
	"accepted-root-max-age-largest":      "root_max_age: 9223372036854775807ns\n",
	"accepted-root-max-age-plus":         "root_max_age: +24h\n",
	"accepted-root-max-age-minus-zero":   "root_max_age: -0s\n",
	"accepted-root-max-age-fraction":     "root_max_age: .5h1.5m\n",
	"accepted-layer-root-tagged-str-key": "layer_roots: {!!str 123: skills}\n",
	"policy-empty":                       "policy: \"\"\n",
	"policy-leading-space":               "policy: \" warn\"\n",
	"policy-trailing-space":              "policy: \"require \"\n",
	"policy-no-mode":                     "policy: strict\n",
	"policy-integer":                     "policy: 1\n",
	"root-max-age-empty":                 "root_max_age: \"\"\n",
	"root-max-age-negative":              "root_max_age: -1h\n",
	"root-max-age-leading-space":         "root_max_age: \" 24h\"\n",
	"root-max-age-trailing-space":        "root_max_age: \"24h \"\n",
	"root-max-age-no-unit":               "root_max_age: \"24\"\n",
	"root-max-age-integer":               "root_max_age: 0\n",
	"root-max-age-overflow":              "root_max_age: 3000000h\n",
	"root-max-age-overflow-by-one":       "root_max_age: 9223372036854775808ns\n",
	"policy-file-empty":                  "policy_file: \"\"\n",
	"trusted-root-file-empty":            "trusted_root_file: \"\"\n",
	"overlay-empty":                      "overlay: \"\"\n",
	"overlay-boolean":                    "overlay: true\n",
	"pin-signers-string":                 "pin_signers: \"true\"\n",
	"pin-signers-yes":                    "pin_signers: yes\n",
	"layer-roots-integer-key":            "layer_roots: {123: skills}\n",
	"layer-roots-boolean-key":            "layer_roots: {true: skills}\n",
	"layer-roots-null-key":               "layer_roots: {~: skills}\n",
	"layer-roots-sequence-key":           "layer_roots:\n  ? [a]\n  : skills\n",
	"layer-roots-integer-root":           "layer_roots: {team: 1}\n",
	"layer-roots-sequence":               "layer_roots: [team]\n",
	"layer-roots-layer-twice":            "layer_roots: {team: a, team: b}\n",
	"key-twice":                          "policy: warn\npolicy: none\n",
	"key-unknown":                        "polcy: warn\n",
	"key-sequence":                       "? [policy]\n: warn\n",
}

// syncYAMLBlockVectors reads each case with pkg/sync.ReadAttestationBlock.
func syncYAMLBlockVectors(t *testing.T) []syncYAMLBlockVector {
	t.Helper()
	var out []syncYAMLBlockVector
	for name, body := range syncYAMLBlockTexts {
		text := "defaults:\n  attestation:\n" + indent(body, "    ")
		dir := t.TempDir()
		path := filepath.Join(dir, "sync.yaml")
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		v := syncYAMLBlockVector{Name: name, Text: text, LayerRoots: map[string]string{}}
		b, err := sync.ReadAttestationBlock(path)
		switch {
		case err != nil:
			if !strings.HasPrefix(err.Error(), attest.CodePolicyUnavailable) {
				t.Fatalf("%s: error without the policy code: %v", name, err)
			}
			v.Code = attest.CodePolicyUnavailable
		case b == nil:
			t.Fatalf("%s: no block", name)
		default:
			v.Policy, v.Overlay, v.PinSigners = string(b.Policy), b.Overlay, b.PinSigners
			v.PolicyFile, v.TrustedRootFile = relTo(t, dir, b.PolicyFile), relTo(t, dir, b.TrustedRootFile)
			v.RootMaxAgeSet, v.RootMaxAgeNS = b.RootMaxAgeSet, int64(b.RootMaxAge)
			for k, r := range b.LayerRoots {
				v.LayerRoots[k] = r
			}
		}
		out = append(out, v)
	}
	return out
}

// indent prefixes every line of s with prefix.
func indent(s, prefix string) string {
	lines := strings.SplitAfter(s, "\n")
	var b strings.Builder
	for _, l := range lines {
		if l != "" {
			b.WriteString(prefix + l)
		}
	}
	return b.String()
}

// relTo returns p relative to dir, empty when p is empty.
func relTo(t *testing.T, dir, p string) string {
	t.Helper()
	if p == "" {
		return ""
	}
	rel, err := filepath.Rel(dir, p)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.ToSlash(rel)
}
