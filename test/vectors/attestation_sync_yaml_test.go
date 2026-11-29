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
// for a file that does not load and empty otherwise. Block reports that a
// file that loads sets a block. The other members are the decoded block:
// PolicyFile and TrustedRootFile as the file names them, RootMaxAgeNS in
// nanoseconds when RootMaxAgeSet, written as a JSON string so that a reader
// whose JSON numbers are doubles compares it exactly, and LayerRoots empty
// when the block sets none.
type syncYAMLBlockVector struct {
	Name            string            `json:"name"`
	Text            string            `json:"text"`
	Code            string            `json:"code"`
	Block           bool              `json:"block"`
	Policy          string            `json:"policy"`
	PolicyFile      string            `json:"policy_file"`
	TrustedRootFile string            `json:"trusted_root_file"`
	RootMaxAgeSet   bool              `json:"root_max_age_set"`
	RootMaxAgeNS    int64             `json:"root_max_age_ns,string"`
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

// syncYAMLFileTexts are cases of the sync_yaml_block section given as the
// whole file, for the characters that yaml.v3 reads as a line break (line
// feed, carriage return, U+0085, U+2028, and U+2029) or as white space
// (space and tab alone), beside Unicode spaces that it reads as text, byte
// order marks, of which it skips the first two of the stream and reads every
// other as text, and lines that hold nothing but blanks and a tab, which it
// refuses.
//
// Spec: §7.5.2 (defaults.attestation), §7.6.3
var syncYAMLFileTexts = map[string]string{
	"break-nel-before-defaults":     "\u0085defaults:\n  attestation:\n    policy: require\n",
	"break-nel-lines":               "defaults:\u0085  attestation:\u0085    policy: require\u0085",
	"break-nel-before-attestation":  "defaults:\n\u0085  attestation:\n    policy: require\n",
	"break-ls-lines":                "defaults:\u2028  attestation:\u2028    policy: require\u2028",
	"break-ps-lines":                "defaults:\u2029  attestation:\u2029    policy: require\u2029",
	"break-cr-lines":                "defaults:\r  attestation:\r    policy: require\r",
	"break-crlf-lines":              "defaults:\r\n  attestation:\r\n    policy: require\r\n",
	"break-nel-in-value":            "defaults:\n  attestation:\n    policy: re\u0085quire\n",
	"space-trailing-tab":            "defaults:\n  attestation:\n    policy: require\t\n",
	"space-tab-after-colon":         "defaults:\n  attestation:\t\n    policy:\trequire\n",
	"space-nbsp-after-overlay":      "defaults:\n  attestation:\n    overlay: allow\u00a0\n",
	"space-nbsp-before-overlay":     "defaults:\n  attestation:\n    overlay: \u00a0allow\n",
	"space-nbsp-after-policy":       "defaults:\n  attestation:\n    policy: require\u00a0\n",
	"space-em-after-root-max-age":   "defaults:\n  attestation:\n    root_max_age: 24h\u2003\n",
	"space-ideographic-pin-signers": "defaults:\n  attestation:\n    pin_signers: true\u3000\n",
	"space-nbsp-before-key":         "defaults:\n  attestation:\n    \u00a0policy: require\n",
	"space-nbsp-before-defaults":    "\u00a0defaults:\n  attestation:\n    policy: require\n",
	"space-ideographic-indent":      "defaults:\n  attestation:\n\u3000   policy: require\n",
	"space-nbsp-after-colon":        "defaults:\n  attestation:\n    policy:\u00a0require\n",
	"bom-at-start":                  "\ufeffdefaults:\n  attestation:\n    policy: require\n",
	"bom-at-line-start":             "defaults:\n\ufeff  attestation:\n    policy: require\n",
	"bom-before-key":                "defaults:\n  attestation:\n    \ufeffpolicy: require\n",
	"bom-after-value":               "defaults:\n  attestation:\n    policy: require\ufeff\n",
	"bom-two-at-start":              "\ufeff\ufeffdefaults:\n  attestation:\n    policy: require\n",
	"bom-three-at-start":            "\ufeff\ufeff\ufeffdefaults:\n  attestation:\n    policy: require\n",
	"bom-after-space-at-start":      " \ufeffdefaults:\n  attestation:\n    policy: require\n",
	"bom-after-blank-line":          "\n\ufeffdefaults:\n  attestation:\n    policy: require\n",
	"bom-after-comment":             "# c\n\ufeffdefaults:\n  attestation:\n    policy: require\n",
	"bom-then-space-line":           "\ufeff \ndefaults:\n  attestation:\n    policy: require\n",
	"bom-then-comment-line":         "\ufeff# c\ndefaults:\n  attestation:\n    policy: require\n",
	"bom-then-tab-line":             "\ufeff\t\ndefaults:\n  attestation:\n    policy: require\n",
	"tabline-tab":                   "defaults:\n\t\n  attestation:\n    policy: require\n",
	"tabline-space-tab":             "defaults:\n \t\n  attestation:\n    policy: require\n",
	"tabline-tab-space":             "defaults:\n\t \n  attestation:\n    policy: require\n",
	"tabline-tab-comment":           "defaults:\n\t# c\n  attestation:\n    policy: require\n",
	"tabline-spaces-tab-comment":    "defaults:\n  \t# c\n  attestation:\n    policy: require\n",
	"tabline-first":                 "\t\ndefaults:\n  attestation:\n    policy: require\n",
	"tabline-last":                  "defaults:\n  attestation:\n    policy: require\n\t\n",
	"tabline-at-end-of-file":        "defaults:\n  attestation:\n    policy: require\n\t",
	"tabline-in-comment":            "defaults:\n  # a\tb\n  attestation:\n    policy: require\n",
	"comment-after-keys":            "defaults: # shared\n  attestation: # x\n    policy: require # y\n",
}

// syncYAMLBlockVectors reads each case with pkg/sync.ReadAttestationBlock.
func syncYAMLBlockVectors(t *testing.T) []syncYAMLBlockVector {
	t.Helper()
	texts := map[string]string{}
	for name, body := range syncYAMLBlockTexts {
		texts[name] = "defaults:\n  attestation:\n" + indent(body, "    ")
	}
	for name, text := range syncYAMLFileTexts {
		if _, dup := texts[name]; dup {
			t.Fatalf("case %q is named twice", name)
		}
		texts[name] = text
	}
	var out []syncYAMLBlockVector
	for name, text := range texts {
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
		default:
			v.Block = true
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
