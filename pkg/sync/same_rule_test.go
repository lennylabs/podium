package sync

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/lennylabs/podium/internal/testharness"
	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/adapter"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/materialize"
)

// sameLeafRegistry writes a single-layer registry in which each namespace
// of nss holds an agent plain, an mcp-server db with no name, so its entry
// key is its last segment, and a skill pay that bundles a script named for
// the namespace. Each body names its namespace.
func sameLeafRegistry(t *testing.T, nss ...string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "team")
	var opts []testharness.WriteTreeOption
	for _, ns := range nss {
		opts = append(opts,
			testharness.WriteTreeOption{Path: ns + "/plain/ARTIFACT.md",
				Content: "---\ntype: agent\nversion: 1.0.0\ndescription: plain\n---\n\nPlain agent from " + ns + ".\n"},
			testharness.WriteTreeOption{Path: ns + "/db/ARTIFACT.md",
				Content: "---\ntype: mcp-server\nversion: 1.0.0\ndescription: db\nserver_identifier: npx:@acme/" + ns + "-db\n---\n\nbody\n"},
			testharness.WriteTreeOption{Path: ns + "/pay/ARTIFACT.md", Content: "---\ntype: skill\nversion: 1.0.0\n---\n\n"},
			testharness.WriteTreeOption{Path: ns + "/pay/SKILL.md",
				Content: "---\nname: pay\ndescription: Pay from " + ns + ".\n---\n\nPay skill from " + ns + ".\n"},
			testharness.WriteTreeOption{Path: ns + "/pay/scripts/only-" + ns + ".sh", Content: "echo " + ns + "\n"},
		)
	}
	testharness.WriteTree(t, dir, opts...)
	return dir
}

// readJSONFile decodes the JSON object at target/rel.
func readJSONFile(t *testing.T, target, rel string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(target, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("%s does not parse: %v\n%s", rel, err, b)
	}
	return doc
}

// outputConflictWarnings returns the warnings of res that report a unit
// replaced under one rule.
func outputConflictWarnings(res *Result) []string {
	var out []string
	for _, w := range res.Warnings {
		if strings.HasPrefix(w, attest.CodeOutputConflict) {
			out = append(out, w)
		}
	}
	return out
}

// assertNoLockPath fails when the lock attributes path to id.
func assertNoLockPath(t *testing.T, target, id, path string) {
	t.Helper()
	lock, err := ReadLock(target)
	if err != nil || lock == nil {
		t.Fatalf("ReadLock: %v", err)
	}
	for _, la := range lock.Artifacts {
		if la.ID == id && la.MaterializedPath == path {
			t.Fatalf("the lock attributes %s to the replaced ID %s", path, id)
		}
	}
}

// Spec: §6.6.1 (Contested units) — dev/* and ops/* resolve to one rule (no
// policy) and write one agent file, one mcpServers.db entry of .mcp.json,
// and one skill directory under claude-code. The records are written in
// ascending byte order, so ops/* replaces dev/*: the agent file and the
// skill directory hold only the ops output, the entry is the ops server
// alone with one index member, never a merge with concatenated args. The run
// writes one materialize.output_conflict warning per unit, naming the unit
// and the replaced ID, drops nothing, and the lock does not attribute the
// replaced output to dev/*.
func TestRun_SameRuleReplacement_ClaudeCode(t *testing.T) {
	t.Parallel()
	registry := sameLeafRegistry(t, "dev", "ops")
	target := t.TempDir()
	res, err := Run(Options{RegistryPath: registry, Target: target, AdapterID: "claude-code"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Dropped) != 0 {
		t.Fatalf("dropped = %+v", res.Dropped)
	}
	if b, _ := os.ReadFile(filepath.Join(target, ".claude/agents/plain.md")); !strings.Contains(string(b), "from ops.") {
		t.Fatalf("plain.md = %s", b)
	}
	if _, err := os.Stat(filepath.Join(target, ".claude/skills/pay/scripts/only-dev.sh")); !os.IsNotExist(err) {
		t.Fatalf("the skill directory holds dev/pay output: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(target, ".claude/skills/pay/SKILL.md")); !strings.Contains(string(b), "from ops.") {
		t.Fatalf("SKILL.md = %s", b)
	}
	doc := readJSONFile(t, target, ".mcp.json")
	servers := doc["mcpServers"].(map[string]any)
	db := servers["db"].(map[string]any)
	if args, _ := json.Marshal(db["args"]); len(servers) != 1 || string(args) != `["@acme/ops-db"]` {
		t.Fatalf("mcpServers = %v", servers)
	}
	if idx := doc["x-podium"].(map[string]any); len(idx) != 1 || idx["ops/db"] == nil {
		t.Fatalf("x-podium = %v", idx)
	}
	want := []string{
		"materialize.output_conflict (directory): ops/pay replaces the output of dev/pay at .claude/skills/pay/",
		"materialize.output_conflict (entry): ops/db replaces the output of dev/db at mcpServers.db in .mcp.json",
		"materialize.output_conflict (file): ops/plain replaces the output of dev/plain at .claude/agents/plain.md",
	}
	if got := outputConflictWarnings(res); !slices.Equal(got, want) {
		t.Fatalf("warnings = %q\nwant %q", got, want)
	}
	assertNoLockPath(t, target, "dev/plain", ".claude/agents/plain.md")
	assertNoLockPath(t, target, "dev/db", ".mcp.json")
	assertNoLockPath(t, target, "dev/pay", ".claude/skills/pay/SKILL.md")

	// A re-sync without ops/* writes the dev output and warns about nothing.
	res, err = Run(Options{RegistryPath: registry, Target: target, AdapterID: "claude-code", Scope: ScopeFilter{Include: []string{"dev/**"}}})
	if err != nil {
		t.Fatal(err)
	}
	if w := outputConflictWarnings(res); len(w) != 0 {
		t.Fatalf("warnings = %q", w)
	}
	if b, _ := os.ReadFile(filepath.Join(target, ".claude/agents/plain.md")); !strings.Contains(string(b), "from dev.") {
		t.Fatalf("plain.md after the re-sync = %s", b)
	}
	if args, _ := json.Marshal(readJSONFile(t, target, ".mcp.json")["mcpServers"]); string(args) != `{"db":{"args":["@acme/dev-db"],"command":"npx"}}` {
		t.Fatalf("mcpServers after the re-sync = %s", args)
	}
}

// Spec: §6.6.1 (Contested units) — under opencode the mcp.db entry of
// opencode.json holds the ops command alone, never the two command arrays
// concatenated.
func TestRun_SameRuleReplacement_OpenCode(t *testing.T) {
	t.Parallel()
	target := t.TempDir()
	res, err := Run(Options{RegistryPath: sameLeafRegistry(t, "dev", "ops"), Target: target, AdapterID: "opencode"})
	if err != nil {
		t.Fatal(err)
	}
	doc := readJSONFile(t, target, "opencode.json")
	cmd, _ := json.Marshal(doc["mcp"].(map[string]any)["db"].(map[string]any)["command"])
	if string(cmd) != `["npx","@acme/ops-db"]` {
		t.Fatalf("mcp.db.command = %s", cmd)
	}
	if !slices.Contains(outputConflictWarnings(res), "materialize.output_conflict (entry): ops/db replaces the output of dev/db at mcp.db in opencode.json") {
		t.Fatalf("warnings = %q", res.Warnings)
	}
}

// Spec: §6.6.1 (Contested units), §6.7 (Conformance test suite) — under
// codex .codex/config.toml defines [mcp_servers.db] once, from ops/db, and
// parses; dev/db's inject block is not written.
func TestRun_SameRuleReplacement_Codex(t *testing.T) {
	t.Parallel()
	target := t.TempDir()
	res, err := Run(Options{RegistryPath: sameLeafRegistry(t, "dev", "ops"), Target: target, AdapterID: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(target, ".codex/config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		MCPServers map[string]struct {
			Args []string `toml:"args"`
		} `toml:"mcp_servers"`
	}
	if _, err := toml.Decode(string(b), &doc); err != nil {
		t.Fatalf("config.toml does not parse: %v\n%s", err, b)
	}
	if len(doc.MCPServers) != 1 || !slices.Equal(doc.MCPServers["db"].Args, []string{"@acme/ops-db"}) || strings.Contains(string(b), "dev/db") {
		t.Fatalf("config.toml = %s", b)
	}
	if !slices.Contains(outputConflictWarnings(res), "materialize.output_conflict (entry): ops/db replaces the output of dev/db at mcp_servers.db in .codex/config.toml") {
		t.Fatalf("warnings = %q", res.Warnings)
	}
}

// Spec: §6.6.1 (Contested units), §6.6.2 (Content, Release) — under a warn
// policy the output record lists each replaced unit under the greatest ID
// alone, so a release of a replaced ID finds nothing to remove and the
// output of ops/* stays. A record that a release before the fix wrote, with
// both IDs as present holders, is corrected by the next run.
func TestRun_SameRuleReplacement_OutputRecord(t *testing.T) {
	t.Parallel()
	h := sh.New(t)
	_, f := testAttestation(t, h, attest.ModeWarn)
	target := t.TempDir()
	stale := `{"version":1,"units":[` +
		`{"kind":"file","path":".claude/agents/plain.md","id":"dev/plain","reserved":false},` +
		`{"kind":"file","path":".claude/agents/plain.md","id":"ops/plain","reserved":false}]}`
	if err := os.MkdirAll(filepath.Join(target, ".podium"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, ".podium/outputs.json"), []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := Run(Options{RegistryPath: sameLeafRegistry(t, "dev", "ops"), Target: target, AdapterID: "claude-code", Attestation: f})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Dropped) != 0 || len(outputConflictWarnings(res)) != 3 {
		t.Fatalf("dropped %+v warnings %q", res.Dropped, res.Warnings)
	}
	rec, _, err := materialize.ReadOutputRecord(target)
	if err != nil || rec == nil {
		t.Fatalf("record: %v", err)
	}
	for _, id := range []string{"dev/plain", "dev/db", "dev/pay"} {
		if u := rec.UnitsOf(id); len(u) != 0 {
			t.Fatalf("the record lists %s: %+v", id, u)
		}
	}
	for _, id := range []string{"ops/plain", "ops/db", "ops/pay"} {
		if len(rec.UnitsOf(id)) == 0 {
			t.Fatalf("the record lists no unit of %s: %+v", id, rec.Units)
		}
	}
	for _, id := range []string{"dev/plain", "dev/db", "dev/pay"} {
		_, _, found, err := materialize.ReleaseOutput(context.Background(), target, id, 0)
		if err != nil || found {
			t.Fatalf("release %s = found %v, %v", id, found, err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(target, ".claude/agents/plain.md")); !strings.Contains(string(b), "from ops.") {
		t.Fatalf("plain.md after the releases = %s", b)
	}
	if _, ok := readJSONFile(t, target, ".mcp.json")["mcpServers"].(map[string]any)["db"]; !ok {
		t.Fatal("the release of dev/db removed the ops/db entry")
	}
}

// Spec: §6.6.1 (Contested units) — the order is the byte order of the ID:
// a/plain sorts after a-x/plain because "/" (0x2F) follows "-" (0x2D), so
// a/plain replaces a-x/plain, although a segment-wise order would put a
// first. Repeated runs give the same output and the same warning.
func TestRun_SameRuleReplacement_ByteOrder(t *testing.T) {
	t.Parallel()
	registry := sameLeafRegistry(t, "a-x", "a")
	target := t.TempDir()
	for range 2 {
		res, err := Run(Options{RegistryPath: registry, Target: target, AdapterID: "claude-code", Scope: ScopeFilter{Types: []string{"agent"}}})
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"materialize.output_conflict (file): a/plain replaces the output of a-x/plain at .claude/agents/plain.md"}
		if got := outputConflictWarnings(res); !slices.Equal(got, want) {
			t.Fatalf("warnings = %q", got)
		}
		if b, _ := os.ReadFile(filepath.Join(target, ".claude/agents/plain.md")); !strings.Contains(string(b), "from a.") {
			t.Fatalf("plain.md = %s", b)
		}
	}
}

// Spec: §6.6.1 (Contested units), §6.6.2 (Content, Release) — dev/* and
// ops/* resolve to different rules whose stricter mode is warn (warn and
// none), or whose modes are both none. Either contest is written as without
// the rule, where the two IDs resolve to one rule: ops/* replaces dev/* at
// every unit, the skill directory holds only the ops files, the server
// entry is the ops server alone, the output record lists each unit under
// ops/* alone, and a release of a dev ID removes nothing. The warn contest
// also reports the contest warning of each contested unit beside the
// replacement warning; the none contest reports the replacement alone.
func TestRun_CrossRuleWarnAndNoneReplacement(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		def          attest.Mode
		dev, ops     string
		devMode      attest.Mode
		contestWarns bool
	}{
		"warn-none": {def: attest.ModeNone, dev: "warn", ops: "none", devMode: attest.ModeWarn, contestWarns: true},
		// The warn default keeps the output record; both rules are none.
		"none-none": {def: attest.ModeWarn, dev: "none", ops: "none", devMode: attest.ModeNone},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := sh.New(t)
			att, f := testAttestation(t, h, tc.def, signerRule(tc.dev, sh.DefaultSAN, "dev/**"), signerRule(tc.ops, sh.DefaultSAN, "ops/**"))
			dm, dr := att.resolveRule("dev/plain")
			om, or := att.resolveRule("ops/plain")
			if dr == or || dm != tc.devMode || om != attest.ModeNone {
				t.Fatalf("rules: dev %s %q, ops %s %q", dm, dr, om, or)
			}
			target := t.TempDir()
			res, err := Run(Options{RegistryPath: sameLeafRegistry(t, "dev", "ops"), Target: target, AdapterID: "claude-code", Attestation: f})
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Dropped) != 0 {
				t.Fatalf("dropped = %+v", res.Dropped)
			}
			want := []string{
				"materialize.output_conflict (directory): ops/pay replaces the output of dev/pay at .claude/skills/pay/",
				"materialize.output_conflict (entry): ops/db replaces the output of dev/db at mcpServers.db in .mcp.json",
				"materialize.output_conflict (file): ops/plain replaces the output of dev/plain at .claude/agents/plain.md",
			}
			if got := outputConflictWarnings(res); !slices.Equal(got, want) {
				t.Fatalf("warnings = %q", res.Warnings)
			}
			contest := slices.Contains(res.Warnings, "dev/plain: materialize.output_conflict (constraint file)")
			if contest != tc.contestWarns {
				t.Fatalf("contest warning reported = %v, warnings %q", contest, res.Warnings)
			}
			if _, err := os.Stat(filepath.Join(target, ".claude/skills/pay/scripts/only-dev.sh")); !os.IsNotExist(err) {
				t.Fatalf("the skill directory holds dev/pay output: %v", err)
			}
			servers := readJSONFile(t, target, ".mcp.json")["mcpServers"].(map[string]any)
			if args, _ := json.Marshal(servers); string(args) != `{"db":{"args":["@acme/ops-db"],"command":"npx"}}` {
				t.Fatalf("mcpServers = %s", args)
			}
			rec, _, err := materialize.ReadOutputRecord(target)
			if err != nil || rec == nil {
				t.Fatalf("record: %v", err)
			}
			for _, ns := range []string{"plain", "db", "pay"} {
				if len(rec.UnitsOf("dev/"+ns)) != 0 || len(rec.UnitsOf("ops/"+ns)) == 0 {
					t.Fatalf("record = %+v", rec.Units)
				}
				if _, _, found, err := materialize.ReleaseOutput(context.Background(), target, "dev/"+ns, 0); err != nil || found {
					t.Fatalf("release dev/%s = found %v, %v", ns, found, err)
				}
			}
			if b, _ := os.ReadFile(filepath.Join(target, ".claude/agents/plain.md")); !strings.Contains(string(b), "from ops.") {
				t.Fatalf("plain.md after the releases = %s", b)
			}
			if b, _ := os.ReadFile(filepath.Join(target, ".claude/skills/pay/SKILL.md")); !strings.Contains(string(b), "from ops.") {
				t.Fatalf("SKILL.md after the releases = %s", b)
			}
			if _, ok := readJSONFile(t, target, ".mcp.json")["mcpServers"].(map[string]any)["db"]; !ok {
				t.Fatal("the release of dev/db removed the ops/db entry")
			}
		})
	}
}

// Spec: §6.6.1 (Contested units), §7.5.3 (Signer changes) — finance/a/pay
// and finance/b/pay write one agent file under one require rule that
// accepts keys A and B. After a run in which finance/b/pay replaces every
// output of finance/a/pay, the lock keeps a finance/a/pay entry with no
// materialized_path and with its attestation members, so a later run that
// writes finance/a/pay with an added signer B is refused under pin_signers
// with pinned_signer rather than accepted silently.
func TestRun_ReplacedIDKeepsItsSignerPin(t *testing.T) {
	t.Parallel()
	h := sh.New(t)
	reg := filepath.Join(t.TempDir(), "team")
	testharness.WriteTree(t, reg,
		testharness.WriteTreeOption{Path: "finance/a/pay/ARTIFACT.md", Content: agentArtifactSrc},
		testharness.WriteTreeOption{Path: "finance/b/pay/ARTIFACT.md", Content: agentArtifactSrc},
	)
	keyA, keyB := sh.NewSigningKey(t), sh.NewSigningKey(t)
	pemA, _ := json.Marshal(sh.PublicKeyPEM(t, &keyA.PublicKey))
	pemB, _ := json.Marshal(sh.PublicKeyPEM(t, &keyB.PublicKey))
	rule := `{"ids":["finance/**"],"mode":"require","requirements":[{"signers":[{"public_key":` + string(pemA) +
		`},{"public_key":` + string(pemB) + `}]}]}`
	att, f := testAttestation(t, h, "", rule)
	bundleA, bundleB := keySignLayer(t, h, reg, keyA), keySignLayer(t, h, reg, keyB)
	writeBundle(t, reg, bundleA)
	target := t.TempDir()
	run := func(include ...string) *Result {
		t.Helper()
		res, err := Run(Options{RegistryPath: reg, Target: target, AdapterID: "claude-code", Attestation: f, Scope: ScopeFilter{Include: include}})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	run("finance/a/**")
	att.PinSigners = true
	res := run()
	if len(res.Dropped) != 0 || !slices.Contains(outputConflictWarnings(res),
		"materialize.output_conflict (file): finance/b/pay replaces the output of finance/a/pay at .claude/agents/pay.md") {
		t.Fatalf("replacement run: dropped %+v warnings %q", res.Dropped, res.Warnings)
	}
	entries := lockEntriesOf(t, target, "finance/a/pay")
	if len(entries) != 1 || entries[0].MaterializedPath != "" || entries[0].FileHash != "" || len(entries[0].Attestations) == 0 || entries[0].PackageDigest == "" {
		t.Errorf("finance/a/pay lock entries = %+v", entries)
	}
	writeBundle(t, reg, bundleB)
	res = run("finance/a/**")
	if len(res.SignerChanges) != 1 || len(res.SignerChanges[0].Added) != 1 {
		t.Fatalf("signer changes = %+v", res.SignerChanges)
	}
	if d := dropOf(t, res, "finance/a/pay"); d.Code != attest.CodeAttestationUntrusted || d.Details["constraint"] != attest.ConstraintPinnedSigner {
		t.Fatalf("pinned = %+v", d)
	}
	// The refused record keeps its lock entries, so the pin still names A
	// alone on the next run.
	if got := lockEntriesOf(t, target, "finance/a/pay"); len(got) != 1 || len(signerSet(got[0].Attestations)) != 1 {
		t.Fatalf("finance/a/pay lock entries after the refusal = %+v", got)
	}
}

// Spec: §6.6.1 (Contested units), §7.5.3, §13.11.3 — a replaced ID whose
// manifest later stops parsing, under keep, keeps its lock entry with no
// materialized_path, and with it its signers, but its drop does not say that
// previous output was kept, because it has none.
func TestRun_ReplacedIDDroppedUnderKeepHasNoKeptOutput(t *testing.T) {
	t.Parallel()
	registry := sameLeafRegistry(t, "dev", "ops")
	target := t.TempDir()
	opts := Options{RegistryPath: registry, Target: target, AdapterID: "claude-code", Scope: ScopeFilter{Types: []string{"agent"}}}
	mustRun(t, opts)
	if got := lockEntriesOf(t, target, "dev/plain"); len(got) != 1 || got[0].MaterializedPath != "" {
		t.Fatalf("dev/plain lock entries = %+v", got)
	}
	writeRegFile(t, registry, "dev/plain/ARTIFACT.md", "---\ntype: agent\nname: [unclosed\n---\n\nbody\n")
	res := mustRun(t, opts)
	if d := onlyDrop(t, res.Dropped, "dev/plain"); d.PreviousOutputKept {
		t.Fatalf("drop = %+v says its output was kept", d)
	}
	if got := lockEntriesOf(t, target, "dev/plain"); len(got) != 1 || got[0].MaterializedPath != "" {
		t.Fatalf("dev/plain lock entries after the drop = %+v", got)
	}
}

// Spec: §6.6.1 (Contested units), §6.6.2 (Content) — a replaced ID whose
// TOML block defines the lost table and a kept one through dotted keys,
// which the text cut cannot separate, has the whole block left out. The
// tables it kept leave its units as well, so the output record matches the
// file, and the run warns once that the block was left out whole, beside
// the replacement warning.
func TestReplaceSameRule_WholeBlockLeftOut(t *testing.T) {
	t.Parallel()
	const path = ".codex/config.toml"
	record := func(id string, content string) adaptedRecord {
		files := []adapter.File{{Path: path, Op: adapter.OpInject, Key: id, Content: []byte(content)}}
		return adaptedRecord{rec: materialRecord{ID: id}, files: files,
			units: materialize.OutputUnits(id, files, adapter.Units{Entries: adapter.NamedEntries(files)})}
	}
	adapted := []adaptedRecord{
		record("dev/x", "[mcp_servers]\ndb.command = \"npx\"\nkeep.command = \"uvx\"\n"),
		record("ops/x", "[mcp_servers.db]\ncommand = \"npx\"\n"),
	}
	res := &Result{}
	replaceSameRule(adapted, nil, map[string]bool{}, res)
	want := []string{
		"materialize.output_conflict (entry): ops/x replaces the output of dev/x at mcp_servers.db in .codex/config.toml",
		"materialize.output_conflict (entry): dev/x loses its whole block in .codex/config.toml, because the tables another ID replaces could not be cut from it",
	}
	if !slices.Equal(res.Warnings, want) {
		t.Fatalf("warnings = %q", res.Warnings)
	}
	if len(adapted[0].files) != 0 || len(adapted[0].units) != 0 {
		t.Fatalf("dev/x keeps files %+v units %+v", adapted[0].files, adapted[0].units)
	}
	if len(adapted[1].units) != 1 {
		t.Fatalf("ops/x units = %+v", adapted[1].units)
	}
}

// Spec: §6.6.1 (Contested units) — two replaced IDs whose TOML blocks are
// left out whole warn in ascending order of the ID on every run.
func TestReplaceSameRule_WholeBlockWarningsInIDOrder(t *testing.T) {
	t.Parallel()
	const path = ".codex/config.toml"
	record := func(id, content string) adaptedRecord {
		files := []adapter.File{{Path: path, Op: adapter.OpInject, Key: id, Content: []byte(content)}}
		return adaptedRecord{rec: materialRecord{ID: id}, files: files,
			units: materialize.OutputUnits(id, files, adapter.Units{Entries: adapter.NamedEntries(files)})}
	}
	var want []string
	for _, id := range []string{"a/x", "b/x", "c/x", "d/x"} {
		want = append(want, "materialize.output_conflict (entry): "+id+" loses its whole block in .codex/config.toml, because the tables another ID replaces could not be cut from it")
	}
	for range 20 {
		var adapted []adaptedRecord
		for _, id := range []string{"a/x", "b/x", "c/x", "d/x"} {
			adapted = append(adapted, record(id, "[mcp_servers]\ndb.command = \"npx\"\n"+strings.ReplaceAll(id, "/", "")+".command = \"uvx\"\n"))
		}
		adapted = append(adapted, record("z/x", "[mcp_servers.db]\ncommand = \"npx\"\n"))
		res := &Result{}
		replaceSameRule(adapted, nil, map[string]bool{}, res)
		var got []string
		for _, w := range res.Warnings {
			if strings.Contains(w, "loses its whole block") {
				got = append(got, w)
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("whole-block warnings = %q", got)
		}
	}
}

// Spec: §6.6.1 (Contested units), §4.2 (Artifact IDs in command output) —
// the replacement warning writes each ID under the §4.2 rule: an ID that
// holds a Cf character, here U+200B, is written as a double-quoted string,
// so the warning line shows it, and an ordinary ID is written as itself.
func TestRun_SameRuleWarningQuotesIDs(t *testing.T) {
	t.Parallel()
	registry := sameLeafRegistry(t, "a\u200bx", "ops")
	target := t.TempDir()
	res, err := Run(Options{RegistryPath: registry, Target: target, AdapterID: "claude-code", Scope: ScopeFilter{Types: []string{"agent"}}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{`materialize.output_conflict (file): ops/plain replaces the output of "a\u200bx/plain" at .claude/agents/plain.md`}
	if got := outputConflictWarnings(res); !slices.Equal(got, want) {
		t.Fatalf("warnings = %q, dropped %+v", got, res.Dropped)
	}
}
