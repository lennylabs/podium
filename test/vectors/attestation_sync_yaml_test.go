package vectors_test

import (
	"os"
	"path/filepath"
	"reflect"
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
	"root-max-age-sum-wraps":             "root_max_age: 9223372036854775808ns9223372036854775808ns\n",
	"root-max-age-sum-wraps-then-hour":   "root_max_age: 9223372036854775808ns9223372036854775808ns1h\n",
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

// syncYAMLParityTexts are cases of the sync_yaml_block section given as the
// whole file, each pinning one way in which a fuzz of the three readers
// found podium-py or podium-ts reading a file otherwise than
// pkg/sync.ReadAttestationBlock. podium-py reads the file with PyYAML's
// scanner under yaml.v3's rules, so it agrees on every case: yaml.v3 scans
// two tokens past the end of the first document, refuses an unknown
// directive, ends a plain scalar at a ":" only before white space, takes a
// tab after a tag, a directive, or a block scalar header, refuses a tab in
// the indentation of a block scalar, and consumes the lines of blanks and
// tabs between comment lines; a quoted "<<" is no merge key. podium-ts
// refuses each case that Go refuses: a flow key that a line break, of any
// kind, parts from its ":", a block value or key that begins with a token,
// a comment inside a key, a merge key whose value is no mapping, a second
// document marker, a plain "<<" as a string value, a tab after "- ", and a
// file the schema decode refuses for the type of a nested field.
//
// Spec: §7.5.2 (defaults.attestation), §7.6.3
var syncYAMLParityTexts = map[string]string{
	"lookahead-error-after-document":         "defaults:\n  attestation:\n    policy: require\n---\nx\ny: 1\n",
	"lookahead-directive-after-document-end": "defaults:\n  attestation:\n    policy: require\n...\n%FOO\n",
	"directive-unknown":                      "%FOO bar\n---\ndefaults:\n  attestation:\n    policy: require\n",
	"directive-tab-before-comment":           "%YAML 1.1\t# c\n---\ndefaults:\n  attestation:\n    policy: require\n",
	"flow-colon-before-brace":                "defaults:\n  attestation: {policy: require, overlay:}\n",
	"flow-colon-before-flow-mapping":         "defaults: {attestation:{policy: require}}\n",
	"flow-colon-as-value":                    "defaults:\n  attestation: {policy: require, trusted_root_file: :}\n",
	"flow-question-in-scalar":                "defaults:\n  attestation: {policy: req?uire}\n",
	"flow-key-break-lf":                      "defaults:\n  attestation: {policy\n: require}\n",
	"flow-key-break-crlf":                    "defaults:\n  attestation: {policy\r\n: require}\n",
	"flow-key-break-cr":                      "defaults:\n  attestation: {policy\r: require}\n",
	"flow-key-break-nel":                     "defaults:\n  attestation: {policy\u0085: require}\n",
	"flow-key-break-ls":                      "defaults:\n  attestation: {policy\u2028: require}\n",
	"flow-key-break-ps":                      "defaults:\n  attestation: {policy\u2029: require}\n",
	"flow-quoted-key-break":                  "defaults:\n  attestation: {policy: require, \"overlay\"\n: allow}\n",
	"flow-key-spans-lines":                   "defaults:\n  attestation: {policy: require, polic\n y_file: p.json}\n",
	"flow-value-spans-lines-ls":              "defaults:\n  attestation: {policy: require, policy_file: p.\u2028 json}\n",
	"merge-key-quoted":                       "defaults:\n  \"<<\": x\n  attestation:\n    policy: require\n",
	"merge-key-scalar":                       "defaults:\n  <<: x\n  attestation:\n    policy: require\n",
	"merge-tag-value":                        "defaults:\n  attestation:\n    policy_file: <<\n",
	"tag-tab-after":                          "defaults:\n  attestation:\n    policy: !!str\trequire\n",
	"tag-handle-not-closed":                  "x: !~!binary y\ndefaults:\n  attestation:\n    policy: require\n",
	"block-scalar-tab-after-header":          "defaults:\n  attestation:\n    policy_file: |-\t# c\n      p.json\n",
	"block-scalar-tab-in-indentation":        "defaults:\n  attestation:\n    policy_file: |-\n      \tp.json\n",
	"comment-tab-line-between-comments":      "# a\n\t\n# b\ndefaults:\n  attestation:\n    policy: require\n",
	"comment-tab-line-after-line-comment":    "defaults: # a\n\t\n# b\n  attestation:\n    policy: require\n",
	"comment-tab-line-after-document-start":  "--- # a\n\t\n# b\ndefaults:\n  attestation:\n    policy: require\n",
	"block-value-sequence-entry":             "defaults:\n  attestation:\n    policy: require\n  registry: -\n",
	"block-value-flow-entry":                 "defaults:\n  registry: ,x\n  attestation:\n    policy: require\n",
	"block-key-comment":                      "defaults:\n  registry #x: 1\n  attestation:\n    policy: require\n",
	"sequence-entry-tab":                     "targets:\n  - \tid: t\ndefaults:\n  attestation:\n    policy: require\n",
	"document-second-marker":                 "---\n---\ndefaults:\n  attestation:\n    policy: require\n",
	"bom-two-then-later-key":                 "\ufeff\ufeffx: 1\ndefaults:\n  attestation:\n    policy: require\n",
	"schema-command-timeout-integer": "targets:\n  - id: t\n    workflow:\n      prepare:\n        - run: [git]\n          timeout: 30\n" +
		"defaults:\n  attestation:\n    policy: require\n",
	"schema-command-timeout-sum-wraps": "targets:\n  - id: t\n    workflow:\n      prepare:\n        - run: [git]\n" +
		"          timeout: 9223372036854775808ns9223372036854775808ns\ndefaults:\n  attestation:\n    policy: require\n",
	"schema-git-remote-sequence":  "targets:\n  - id: t\n    git: {remote: [a]}\ndefaults:\n  attestation:\n    policy: require\n",
	"schema-merged-plugin-scalar": "targets:\n  - id: t\n    <<: {plugins: [1]}\ndefaults:\n  attestation:\n    policy: require\n",
	"schema-command-bool-word": "targets:\n  - id: t\n    workflow: {prepare: [{skip_if_no_changes: maybe}]}\n" +
		"defaults:\n  attestation:\n    policy: require\n",
	"schema-command-bool-yes": "targets:\n  - id: t\n    workflow: {prepare: [{skip_if_no_changes: yes}]}\n" +
		"defaults:\n  attestation:\n    policy: require\n",
}

// syncYAMLParity2Texts are the cases of the second review of the reader
// parity. The Go readers refuse a key that the node walk and the schema
// decode read as two names (an alias key, a !!binary key) and content after
// the first document with no "---", which yaml.Unmarshal would drop.
// podium-py reads a !!binary value as its decoding, refuses an escape of a
// surrogate, and takes the year 0000 as a date. podium-ts refuses a tab
// after "-" at the end of a line, a "#" that begins a token in a flow
// collection, an integer that only a base prefix in capitals or an
// underscore after the sign makes, a key longer than 1024 characters, and
// an empty entry of a flow sequence. podium-py ends a flow sequence entry
// "?" as yaml.v3 does, reads a float that begins with "." and holds "_"
// between digits as a float, and checks a stale simple key where yaml.v3
// checks it.
// podium-py refuses a document nested deeper than 256 levels (§7.6.3).
//
// Spec: §7.5.2 (defaults.attestation), §7.6.3
var syncYAMLParity2Texts = map[string]string{
	"key-alias":                  "x: &k defaults\n*k :\n  attestation:\n    policy: require\n",
	"key-binary-defaults":        "!!binary ZGVmYXVsdHM=: 1\n" + syncYAMLRequire,
	"key-binary-attestation":     "defaults:\n  !!binary YXR0ZXN0YXRpb24=: {policy: require}\n",
	"key-binary-plain":           "!!binary defaults:\n  attestation:\n    policy: require\n",
	"value-binary-timeout":       "targets: [{workflow: {prepare: [{run: [git], timeout: !!binary MzBz}]}}]\n" + syncYAMLRequire,
	"document-root-then-key":     "{}defaults:\n  attestation:\n    policy: require\n",
	"document-root-then-text":    "{}\n" + syncYAMLRequire,
	"document-after-end-marker":  syncYAMLRequire + "...\nx: 1\n",
	"document-second-bad":        syncYAMLRequire + "---\nx: [\n",
	"escape-surrogate":           "defaults:\n  registry: \"\\uD800\"\n  attestation:\n    policy: require\n",
	"timestamp-year-zero":        syncYAMLRequire + "    policy_file: 0000-01-01\n",
	"timestamp-leap-year-zero":   syncYAMLRequire + "    layer_roots: {0000-02-29: a}\n",
	"sequence-entry-tab-end":     "targets:\n- \t\n" + syncYAMLRequire,
	"sequence-entry-tab-only":    "targets:\n-\t\n" + syncYAMLRequire,
	"flow-hash-after-brace":      "listing_budgets: {#x: 1}\n" + syncYAMLRequire,
	"flow-hash-after-comma":      "listing_budgets: [a,#b]\n" + syncYAMLRequire,
	"flow-hash-layer-roots":      syncYAMLRequire + "    layer_roots: {team: a/b,#: c, other: d\n      }\n",
	"int-hex-capital":            syncYAMLRequire + "    policy_file: 0X1\n",
	"int-octal-capital":          syncYAMLRequire + "    policy_file: 0O7\n",
	"int-binary-capital-key":     syncYAMLRequire + "    layer_roots: {0B1: a}\n",
	"int-plus-underscore":        syncYAMLRequire + "    policy_file: +_1\n",
	"int-minus-underscore":       syncYAMLRequire + "    policy_file: -_1\n",
	"key-1024-characters":        strings.Repeat("k", 1024) + ": 1\n" + syncYAMLRequire,
	"key-1025-characters":        strings.Repeat("k", 1025) + ": 1\n" + syncYAMLRequire,
	"key-long-before-block":      "defaults:\n  " + strings.Repeat("x", 1014) + "attestation: {policy: require}\n",
	"nesting-deeper-than-256":    "x: " + strings.Repeat("[", 256) + strings.Repeat("]", 256) + "\n" + syncYAMLRequire,
	"float-dot-underscore":       syncYAMLRequire + "    trusted_root_file: .1_0\n",
	"flow-sequence-empty-entry":  "x:\n  - [a,,\n]\n" + syncYAMLRequire,
	"flow-sequence-key-empty":    "x: [? ]\n" + syncYAMLRequire,
	"document-start-stale-key":   "---\n...\n-\n--\n" + syncYAMLRequire,
	"key-tagged-seq-profile":     "profiles: {!!seq p: {include: [a]}}\n" + syncYAMLRequire,
	"int-prefix-only-0b":         syncYAMLRequire + "    policy_file: 0b\n",
	"int-prefix-only-0o":         syncYAMLRequire + "    policy_file: 0o\n",
	"int-prefix-only-0b-under":   syncYAMLRequire + "    policy_file: 0b_\n",
	"int-prefix-only-elsewhere":  "x: [0b, 0o, 0b_, 0o__, -0b]\n" + syncYAMLRequire,
	"escape-above-unicode":       "defaults:\n  registry: \"\\U00110000\"\n  attestation:\n    policy: require\n",
	"escape-above-unicode-lines": syncYAMLRequire + "    policy_file: \"a\n      \\U00110000\"\n",
}

// syncYAMLAnchorTexts are cases of the sync_yaml_block section for the
// refusal of YAML anchors and aliases: an anchor on a scalar, a mapping, a
// sequence, and a key, an alias, a merge key whose value is an alias, an
// alias of no anchor, and an anchor in a profile, a target, and a key the
// schema does not name refuse the file. An anchor or alias character inside
// a comment or a quoted scalar, or within a plain scalar, is text, and the
// file loads. An anchor in a later document refuses the file, and a later
// document that does not parse, an alias of no anchor included, ends the
// check, so an anchor after it does not. Every line break yaml.v3 reads
// (CR, CRLF, NEL, LS, and PS as well as LF) separates the documents.
//
// Spec: §7.5.2 (YAML anchors and aliases), §7.6.3
var syncYAMLAnchorTexts = map[string]string{
	"anchor-on-scalar":          "defaults:\n  attestation:\n    policy: &p require\n",
	"anchor-on-mapping":         "defaults:\n  attestation: &a\n    policy: require\n",
	"anchor-on-sequence":        "profiles:\n  dev: {include: &i [a]}\n" + syncYAMLRequire,
	"anchor-on-key":             "&k defaults:\n  attestation:\n    policy: require\n",
	"anchor-on-null":            "x: &n\n" + syncYAMLRequire,
	"alias-of-scalar":           "x: &p require\ndefaults:\n  attestation:\n    policy: *p\n",
	"alias-of-block":            "x: &b {policy: require}\ndefaults:\n  attestation: *b\n",
	"alias-of-no-anchor":        "x: [*missing]\n" + syncYAMLRequire,
	"merge-key-alias":           "base: &b {attestation: {policy: require}}\ndefaults:\n  <<: *b\n",
	"merge-key-alias-sequence":  "a: &a {registry: r}\ndefaults:\n  <<: [*a, {attestation: {policy: require}}]\n",
	"anchor-in-profile":         "profiles:\n  dev:\n    include: [&p \"a/**\"]\n" + syncYAMLRequire,
	"anchor-in-target":          "targets:\n  - id: t\n    profile: &t dev\n" + syncYAMLRequire,
	"anchor-in-listing-budgets": "listing_budgets:\n  claude-code: &c {max_chars: 100}\n  codex: *c\n" + syncYAMLRequire,
	"anchor-in-unknown-key":     "x-unknown: &u [a]\n" + syncYAMLRequire,
	"anchor-in-comment":         "# defaults: &d {attestation: *d}\n" + syncYAMLRequire + "    # &a *b\n",
	"anchor-in-double-quoted":   "defaults:\n  registry: \"&r *s\"\n  attestation:\n    policy: require\n",
	"anchor-in-single-quoted":   "defaults:\n  registry: '*s &r'\n  attestation:\n    policy: require\n",
	"anchor-within-plain":       "defaults:\n  registry: a&b*c\n  attestation:\n    policy: require\n",
	"inline-merge-key":          "defaults:\n  <<: {attestation: {policy: require}}\n",
	"anchor-in-second-document": syncYAMLRequire + "---\nx: &a [1]\ny: *a\n",
	"anchor-in-third-document":  syncYAMLRequire + "---\nx: 1\n---\ny: &a 1\n",
	"anchor-after-bad-document": syncYAMLRequire + "---\nx: [\n---\ny: &a 1\n",
	"alias-of-no-anchor-later":  syncYAMLRequire + "---\nx: *nope\n---\ny: &a 1\n",
	"anchor-later-after-cr":     "defaults:\r  attestation:\r    policy: require\r---\rx: &a 1\r",
	"anchor-later-after-lf-cr":  syncYAMLRequire + "x2: 1\r---\rx: &a 1\r",
	"anchor-later-after-crlf":   "defaults:\r\n  attestation:\r\n    policy: require\r\n---\r\nx: &a 1\r\n",
	"anchor-later-after-nel":    "defaults:\u0085  attestation:\u0085    policy: require\u0085---\u0085x: &a 1\u0085",
	"anchor-later-after-ls":     "defaults:\u2028  attestation:\u2028    policy: require\u2028---\u2028x: &a 1\u2028",
	"anchor-later-after-ps":     "defaults:\u2029  attestation:\u2029    policy: require\u2029---\u2029x: &a 1\u2029",
}

// syncYAMLRequire is a file whose block sets policy: require.
const syncYAMLRequire = "defaults:\n  attestation:\n    policy: require\n"

// syncYAMLTexts returns the text of each case of the sync_yaml_block section
// by its name.
func syncYAMLTexts(t *testing.T) map[string]string {
	t.Helper()
	texts := map[string]string{}
	for name, body := range syncYAMLBlockTexts {
		texts[name] = "defaults:\n  attestation:\n" + indent(body, "    ")
	}
	for _, cases := range []map[string]string{syncYAMLFileTexts, syncYAMLParityTexts, syncYAMLParity2Texts, syncYAMLAnchorTexts} {
		for name, text := range cases {
			if _, dup := texts[name]; dup {
				t.Fatalf("case %q is named twice", name)
			}
			texts[name] = text
		}
	}
	return texts
}

// Spec: §7.5.2 (defaults.attestation), §4.7.11 (Keys) — the Go entry points
// read every case alike: ReadAttestationBlock, which podium sync runs, and
// the schema decode of ReadConfigFile with CheckRepeatedKeys and
// Defaults.AttestationBlock, which podium-mcp runs on a workspace file.
func TestSyncYAMLBlock_EntryPointsAgree(t *testing.T) {
	t.Parallel()
	for name, text := range syncYAMLTexts(t) {
		path := filepath.Join(t.TempDir(), "sync.yaml")
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		walk, werr := sync.ReadAttestationBlock(path)
		decoded, derr := decodedBlock(path, []byte(text))
		if (werr == nil) != (derr == nil) {
			t.Errorf("%s: ReadAttestationBlock: %v; the schema decode: %v", name, werr, derr)
			continue
		}
		if werr == nil && !reflect.DeepEqual(walk, decoded) {
			t.Errorf("%s: ReadAttestationBlock reads %+v, the schema decode %+v", name, walk, decoded)
		}
	}
}

// decodedBlock reads the block of the file at path as podium-mcp reads a
// workspace sync.yaml.
func decodedBlock(path string, raw []byte) (*sync.AttestationBlock, error) {
	cfg, err := sync.ReadConfigFile(path)
	if err != nil {
		return nil, err
	}
	if err := sync.CheckRepeatedKeys(raw); err != nil {
		return nil, err
	}
	if cfg == nil {
		return nil, nil
	}
	return cfg.Defaults.AttestationBlock(path)
}

// syncYAMLBlockVectors reads each case with pkg/sync.ReadAttestationBlock.
func syncYAMLBlockVectors(t *testing.T) []syncYAMLBlockVector {
	t.Helper()
	var out []syncYAMLBlockVector
	for name, text := range syncYAMLTexts(t) {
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
