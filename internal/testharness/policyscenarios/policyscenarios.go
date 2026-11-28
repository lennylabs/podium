// Package policyscenarios holds the scenarios of the consumer trust policy
// sources that podium sync and podium-mcp both load, and the outcome each
// consumer gives, so a test in each consumer's package checks it against
// one table and the two consumers agree (§4.7.11 Policy sources, User
// sources of the MCP server; §7.5 Author attestation). It was written for
// review round 1 of #271, which found the consumers reading one set of
// files differently.
package policyscenarios

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/attest"
)

// Scenario is one set of inputs that both consumers load. Paths under
// files are relative to a fresh root: home/ is the user's home, machine/ the
// machine directory, ws/ a workspace. cwd is relative to the root.
type Scenario struct {
	Name  string
	files map[string]string
	cwd   string
	// machineMode is the mode of machine/sync.yaml when the scenario writes it.
	machineMode os.FileMode
}

const policyText = `{"version":1,"instances":[{"name":"github","trusted_root_file":"{ROOT}","transparency_log":"none"}],` +
	`"rules":[{"ids":["finance/**"],"mode":"require","requirements":[{"signers":[{"issuer":"https://accounts.acme.com","identity":"alice@acme.com","instance":"github"}]}]}]}`

// Scenarios returns the shared scenarios.
func Scenarios() []Scenario {
	return []Scenario{
		{Name: "user-require-ws-none", cwd: "ws", files: map[string]string{
			"home/.podium/sync.yaml": "defaults:\n  attestation:\n    policy: require\n    policy_file: user.json\n",
			"home/.podium/user.json": policyText,
			"ws/.podium/sync.yaml":   "defaults:\n  attestation:\n    policy: none\n    overlay: allow\n    pin_signers: false\n    layer_roots: {team: a}\n",
		}},
		{Name: "machine-only", cwd: "ws", files: map[string]string{
			"machine/sync.yaml":    "defaults:\n  attestation:\n    policy: warn\n    policy_file: m.json\n    overlay: deny\n",
			"machine/m.json":       policyText,
			"ws/.podium/sync.yaml": "defaults:\n  attestation:\n    policy: none\n",
		}},
		{Name: "machine-writable", cwd: "ws", machineMode: 0o666, files: map[string]string{
			"machine/sync.yaml": "defaults:\n  attestation:\n    policy: require\n",
		}},
		{Name: "user-typo-defaults-attestations", cwd: "ws", files: map[string]string{
			"home/.podium/sync.yaml": "defaults:\n  attestations:\n    policy: require\n",
		}},
		{Name: "user-top-level-attestation", cwd: "ws", files: map[string]string{
			"home/.podium/sync.yaml": "attestation:\n  policy: require\n",
		}},
		{Name: "user-merge-key-defaults", cwd: "ws", files: map[string]string{
			"home/.podium/sync.yaml": "defaults:\n  <<: {attestation: {policy: require}}\n",
		}},
		{Name: "ws-merge-key-defaults", cwd: "ws", files: map[string]string{
			"ws/.podium/sync.yaml": "defaults:\n  <<: {attestation: {policy: require}}\n",
		}},
		{Name: "home-is-workspace-local", cwd: "home", files: map[string]string{
			"home/.podium/sync.yaml":       "defaults:\n  attestation:\n    policy: warn\n",
			"home/.podium/sync.local.yaml": "defaults:\n  attestation:\n    policy: require\n",
		}},
		{Name: "user-pin-signers-only", cwd: "ws", files: map[string]string{
			"home/.podium/sync.yaml": "defaults:\n  attestation:\n    pin_signers: true\n",
		}},
		{Name: "user-bad-layer-root", cwd: "ws", files: map[string]string{
			"home/.podium/sync.yaml": "defaults:\n  attestation:\n    layer_roots: {team: '../x'}\n",
		}},
		{Name: "user-dup-defaults", cwd: "ws", files: map[string]string{
			"home/.podium/sync.yaml": "defaults:\n  attestation:\n    policy: none\ndefaults:\n  attestation:\n    policy: require\n",
		}},
		{Name: "user-dup-attestation", cwd: "ws", files: map[string]string{
			"home/.podium/sync.yaml": "defaults:\n  attestation:\n    policy: none\n  attestation:\n    policy: require\n",
		}},
		{Name: "ancestor-ws-missing-policy-file", cwd: "ws/sub", files: map[string]string{
			"ws/.podium/sync.yaml": "defaults:\n  attestation:\n    policy_file: missing.json\n",
			"ws/sub/keep":          "",
		}},
		{Name: "ws-dup-attestation", cwd: "ws", files: map[string]string{
			"ws/.podium/sync.yaml": "defaults:\n  attestation:\n    policy: none\n  attestation:\n    policy: require\n",
		}},
		{Name: "ancestor-ws-valid", cwd: "ws/sub", files: map[string]string{
			"ws/.podium/sync.yaml": "defaults:\n  attestation:\n    policy: warn\n",
			"ws/sub/keep":          "",
		}},
		{Name: "top-level-merge-ws", cwd: "ws", files: map[string]string{
			"ws/.podium/sync.yaml": "<<: {defaults: {attestation: {policy: require}}}\n",
		}},
		{Name: "merge-seq-ws", cwd: "ws", files: map[string]string{
			"ws/.podium/sync.yaml": "defaults:\n  <<: [{attestation: {policy: warn}}, {attestation: {policy: require}}]\n",
		}},
		{Name: "merge-explicit-wins-ws", cwd: "ws", files: map[string]string{
			"ws/.podium/sync.yaml": "defaults:\n  <<: {attestation: {policy: require}}\n  attestation: {policy: warn}\n",
		}},
		{Name: "user-two-merges", cwd: "ws", files: map[string]string{
			"home/.podium/sync.yaml": "defaults:\n  <<: {attestation: {policy: none}}\n  <<: {attestation: {policy: require}}\n",
		}},
		{Name: "ws-two-merges", cwd: "ws", files: map[string]string{
			"ws/.podium/sync.yaml": "defaults:\n  <<: {attestation: {policy: none}}\n  <<: {attestation: {policy: require}}\n",
		}},
		{Name: "ws-anchor-dup-inside", cwd: "ws", files: map[string]string{
			"ws/.podium/sync.yaml": "profiles:\n  p: &a {attestation: {policy: none, policy: require}}\ndefaults:\n  attestation: {policy: warn}\n",
		}},
		{Name: "ws-dup-in-unrelated", cwd: "ws", files: map[string]string{
			"ws/.podium/sync.yaml": "profiles:\n  p:\n    include: [a]\n    x: {k: 1, k: 2}\ndefaults:\n  attestation: {policy: warn}\n",
		}},
		{Name: "ws-alias-block-dup", cwd: "ws", files: map[string]string{
			"ws/.podium/sync.yaml": "profiles:\n  p: {x: &b {policy: none, policy: require}}\ndefaults:\n  attestation: *b\n",
		}},
		{Name: "ws-quoted-dup", cwd: "ws", files: map[string]string{
			"ws/.podium/sync.yaml": "defaults:\n  attestation: {policy: warn}\n  \"attestation\": {policy: none}\n",
		}},
		{Name: "user-merge-dup-via-anchor", cwd: "ws", files: map[string]string{
			"home/.podium/sync.yaml": "defaults:\n  <<: [{attestation: {policy: none}}, {attestation: {policy: require}}]\n",
		}},
		{Name: "ws-self-merge", cwd: "ws", files: map[string]string{
			"ws/.podium/sync.yaml": "defaults: &d\n  <<: *d\n",
		}},
		{Name: "ws-nested-merge-cycle", cwd: "ws", files: map[string]string{
			"ws/.podium/sync.yaml": "a: &a {x: &b {<<: *a}}\ndefaults: *b\n",
		}},
		{Name: "user-alias-cycle", cwd: "ws", files: map[string]string{
			"home/.podium/sync.yaml": "defaults: &d {attestation: *d}\n",
		}},
		{Name: "machine-alias-cycle", cwd: "ws", files: map[string]string{
			"machine/sync.yaml": "a: &a [*a]\ndefaults: {attestation: {policy: warn}}\n",
		}},
		{Name: "ws-billion-laughs", cwd: "ws", files: map[string]string{"ws/.podium/sync.yaml": billionLaughs()}},
		{Name: "ws-merge-chain-2000", cwd: "ws", files: map[string]string{"ws/.podium/sync.yaml": mergeChain(2000)}},
		{Name: "user-defaults-scalar", cwd: "ws", files: map[string]string{"home/.podium/sync.yaml": "defaults: 3\n"}},
		{Name: "ancestor-ws-broken", cwd: "ws/sub", files: map[string]string{
			"ws/.podium/sync.yaml": "defaults:\n  attestation:\n    policy: strict\n",
			"ws/sub/keep":          "",
		}},
	}
}

// Materialize writes the scenario under a new root and returns the
// home, machine, and cwd directories.
func Materialize(t *testing.T, s Scenario, rootFile string) (home, machine, cwd string) {
	t.Helper()
	root := t.TempDir()
	home, machine = filepath.Join(root, "home"), filepath.Join(root, "machine")
	for _, d := range []string{home, machine} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for p, body := range s.files {
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(strings.ReplaceAll(body, "{ROOT}", rootFile)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if s.machineMode != 0 {
		if err := os.Chmod(filepath.Join(machine, "sync.yaml"), s.machineMode); err != nil {
			t.Fatal(err)
		}
	}
	return home, machine, filepath.Join(root, filepath.FromSlash(s.cwd))
}

// Line renders the outcome of one scenario.
func Line(name string, err error, pol *attest.Policy, overlay string, machineNotice bool) string {
	if err != nil {
		return fmt.Sprintf("%s: refused", name)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s: overlay=%q machine_notice=%v", name, overlay, machineNotice)
	for _, id := range []string{"finance/x", "ops/x"} {
		r := pol.Resolve(id)
		fmt.Fprintf(&b, " %s=%s/%s/%d", id, r.Mode, r.UserMode, len(r.Matches))
	}
	return b.String()
}

// Root writes a GitHub-style trusted root and returns its path.
func Root(t *testing.T) string {
	p := filepath.Join(t.TempDir(), "github-root.json")
	if err := os.WriteFile(p, sh.New(t).TrustedRootJSON(sh.GitHubStyleRoot()...), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// Want returns the outcome line that consumer ("sync" or "mcp") gives a
// scenario. The consumers agree on every scenario but those of the
// workspace_file rule of the MCP server (§4.7.11 Keys): the MCP server
// ignores, with the workspace_file notice, a workspace sync.yaml that is not
// this user's own file in its working directory and that does not load,
// whether it does not parse or names a policy file that does not load, and
// podium sync, whose environment is a user source and which discovers the
// workspace from where it runs, refuses it.
func Want(consumer, name string) string {
	if workspaceFileRule[name] && consumer == "mcp" {
		return name + `: overlay="" machine_notice=false finance/x=none/none/0 ops/x=none/none/0`
	}
	return want[name]
}

// workspaceFileRule names the scenarios that the workspace_file rule of the
// MCP server decides differently from podium sync.
var workspaceFileRule = map[string]bool{"ancestor-ws-broken": true, "ancestor-ws-missing-policy-file": true}

var want = map[string]string{
	"user-require-ws-none":            `user-require-ws-none: overlay="" machine_notice=false finance/x=require/require/1 ops/x=require/require/0`,
	"machine-only":                    `machine-only: overlay="deny" machine_notice=false finance/x=require/require/1 ops/x=warn/warn/0`,
	"machine-writable":                `machine-writable: overlay="" machine_notice=true finance/x=none/none/0 ops/x=none/none/0`,
	"user-typo-defaults-attestations": `user-typo-defaults-attestations: refused`,
	"user-top-level-attestation":      `user-top-level-attestation: refused`,
	"user-merge-key-defaults":         `user-merge-key-defaults: refused`,
	"ws-merge-key-defaults":           `ws-merge-key-defaults: overlay="" machine_notice=false finance/x=require/none/0 ops/x=require/none/0`,
	"home-is-workspace-local":         `home-is-workspace-local: overlay="" machine_notice=false finance/x=warn/warn/0 ops/x=warn/warn/0`,
	"user-pin-signers-only":           `user-pin-signers-only: overlay="" machine_notice=false finance/x=none/none/0 ops/x=none/none/0`,
	"user-bad-layer-root":             `user-bad-layer-root: refused`,
	"ws-dup-attestation":              `ws-dup-attestation: refused`,
	"ancestor-ws-valid":               `ancestor-ws-valid: overlay="" machine_notice=false finance/x=warn/none/0 ops/x=warn/none/0`,
	"top-level-merge-ws":              `top-level-merge-ws: overlay="" machine_notice=false finance/x=require/none/0 ops/x=require/none/0`,
	"merge-seq-ws":                    `merge-seq-ws: overlay="" machine_notice=false finance/x=warn/none/0 ops/x=warn/none/0`,
	"merge-explicit-wins-ws":          `merge-explicit-wins-ws: overlay="" machine_notice=false finance/x=warn/none/0 ops/x=warn/none/0`,
	"user-two-merges":                 `user-two-merges: refused`,
	"ws-two-merges":                   `ws-two-merges: refused`,
	"ws-anchor-dup-inside":            `ws-anchor-dup-inside: refused`,
	"ws-dup-in-unrelated":             `ws-dup-in-unrelated: refused`,
	"ws-alias-block-dup":              `ws-alias-block-dup: refused`,
	"ws-quoted-dup":                   `ws-quoted-dup: refused`,
	"user-merge-dup-via-anchor":       `user-merge-dup-via-anchor: refused`,
	"ws-self-merge":                   `ws-self-merge: refused`,
	"ws-nested-merge-cycle":           `ws-nested-merge-cycle: refused`,
	"user-alias-cycle":                `user-alias-cycle: refused`,
	"machine-alias-cycle":             `machine-alias-cycle: refused`,
	"ws-billion-laughs":               `ws-billion-laughs: refused`,
	"ws-merge-chain-2000":             `ws-merge-chain-2000: refused`,
	"user-defaults-scalar":            `user-defaults-scalar: refused`,
	"ancestor-ws-broken":              `ancestor-ws-broken: refused`,
	"ancestor-ws-missing-policy-file": `ancestor-ws-missing-policy-file: refused`,
	"user-dup-defaults":               `user-dup-defaults: refused`,
	"user-dup-attestation":            `user-dup-attestation: refused`,
}

// billionLaughs is a document of nine levels of ten aliases each, which
// yaml.v3's schema decoder refuses as excessive aliasing.
func billionLaughs() string {
	var b strings.Builder
	b.WriteString("profiles:\n  l0: &l0 [lol]\n")
	for i := 1; i <= 9; i++ {
		fmt.Fprintf(&b, "  l%d: &l%d [", i, i)
		for j := 0; j < 10; j++ {
			if j > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, "*l%d", i-1)
		}
		b.WriteString("]\n")
	}
	b.WriteString("defaults:\n  attestation: {policy: warn}\n")
	return b.String()
}

// mergeChain is a chain of n merge keys that ends in an attestation block,
// which yaml.v3's schema decoder refuses as excessive aliasing for n of
// 2,000.
func mergeChain(n int) string {
	var b strings.Builder
	b.WriteString("profiles:\n  m0: &m0 {attestation: {policy: require}}\n")
	for i := 1; i < n; i++ {
		fmt.Fprintf(&b, "  m%d: &m%d {<<: *m%d}\n", i, i, i-1)
	}
	fmt.Fprintf(&b, "defaults:\n  <<: *m%d\n", n-1)
	return b.String()
}
