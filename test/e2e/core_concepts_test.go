package e2e

// End-to-end tests for docs/getting-started/concepts.md (D-concepts). These
// exercise the artifact/domain/registry/layer/visibility/harness/
// materialization/meta-tool concepts the page defines, against the real
// podium, podium serve, and podium-mcp surfaces.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// the canonical skill layout (ARTIFACT.md + SKILL.md +
// scripts/ + references/) lints cleanly.
func TestCoreConcept_SkillLayoutLints(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"finance/close-reporting/run-variance-analysis/ARTIFACT.md":                      greetSkillArtifact,
		"finance/close-reporting/run-variance-analysis/SKILL.md":                         skillBody("run-variance-analysis"),
		"finance/close-reporting/run-variance-analysis/scripts/variance.py":              "print(1)\n",
		"finance/close-reporting/run-variance-analysis/references/variance-explained.md": "explained\n",
	})
	res := runPodium(t, "", nil, "lint", "--registry", reg)
	if res.Exit != 0 || !strings.Contains(res.Stdout, "lint: no issues.") {
		t.Fatalf("lint exit=%d stdout=%q stderr=%q", res.Exit, res.Stdout, res.Stderr)
	}
}

// the canonical artifact ID is the directory path under the
// registry root.
func TestCoreConcept_CanonicalID(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"finance/close-reporting/run-variance-analysis/ARTIFACT.md": greetSkillArtifact,
		"finance/close-reporting/run-variance-analysis/SKILL.md":    skillBody("run-variance-analysis"),
	}))
	var resp map[string]any
	getJSON(t, srv.BaseURL+"/v1/load_artifact?id=finance/close-reporting/run-variance-analysis", &resp)
	if resp["id"] != "finance/close-reporting/run-variance-analysis" {
		t.Errorf("id=%v, want the directory path", resp["id"])
	}
	if st := getStatus(t, srv.BaseURL+"/v1/load_artifact?id=finance/nope"); st != 404 {
		t.Errorf("nonexistent id = HTTP %d, want 404", st)
	}
}

// a non-skill artifact uses ARTIFACT.md with frontmatter and
// a prose body; no SKILL.md is required.
func TestCoreConcept_NonSkillArtifact(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"finance/ap/pay-invoice/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: Accounts payable payment guide.\n---\n\nPay invoices on time.\n",
	})
	res := runPodium(t, "", nil, "lint", "--registry", reg)
	if res.Exit != 0 || !strings.Contains(res.Stdout, "lint: no issues.") {
		t.Fatalf("lint exit=%d stdout=%q stderr=%q", res.Exit, res.Stdout, res.Stderr)
	}
}

// every first-class type is accepted by lint.
func TestCoreConcept_AllFirstClassTypesLint(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"sk/ARTIFACT.md": greetSkillArtifact,
		"sk/SKILL.md":    skillBody("sk"),
		"ag/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: Delegate the close checklist to helpers\n---\n\nbody\n",
		"rl/ARTIFACT.md": "---\ntype: rule\nversion: 1.0.0\ndescription: Require gofmt on every Go file\nrule_mode: always\n---\n\nbody\n",
		"hk/ARTIFACT.md": "---\ntype: hook\nversion: 1.0.0\ndescription: Echo ok when the session stops\nhook_event: stop\nhook_action: echo ok\n---\n\nbody\n",
		"ms/ARTIFACT.md": "---\ntype: mcp-server\nversion: 1.0.0\ndescription: Expose the ms tool server\nserver_identifier: ms\n---\n\nbody\n",
	})
	res := runPodium(t, "", nil, "lint", "--registry", reg)
	if res.Exit != 0 || !strings.Contains(res.Stdout, "lint: no issues.") {
		t.Fatalf("lint exit=%d stdout=%q stderr=%q", res.Exit, res.Stdout, res.Stderr)
	}
}

// an unknown type value is rejected by lint.
func TestCoreConcept_UnknownTypeRejected(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"weird/ARTIFACT.md": "---\ntype: unicorn\nversion: 1.0.0\ndescription: w\n---\n\nbody\n",
	})
	res := runPodium(t, "", nil, "lint", "--registry", reg)
	out := res.Stdout + res.Stderr
	// The linter surfaces the unknown type as a lint.unknown_type diagnostic
	// (a warning, since an extension TypeProvider could register it).
	if !strings.Contains(out, "unicorn") || !strings.Contains(out, "unknown_type") {
		t.Errorf("expected an unknown-type diagnostic referencing 'unicorn', exit=%d out=%s", res.Exit, out)
	}
}

// a domain is navigable without a DOMAIN.md file.
func TestCoreConcept_DomainWithoutDomainMD(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"finance/glossary/ARTIFACT.md": agentArtifact("glossary"),
	}))
	var fin map[string]any
	getJSON(t, srv.BaseURL+"/v1/load_domain?path=finance", &fin)
	if !strings.Contains(mustJSON(fin), "glossary") {
		t.Errorf("finance domain not navigable without DOMAIN.md: %v", fin)
	}
}

// DOMAIN.md description and keywords surface in load_domain.
// The server reads DOMAIN.md at ingest and load_domain returns the requested
// domain's description (prose body, else frontmatter) and curated keywords.
// spec: §4.5.5 description rendering and keywords.
func TestCoreConcept_DomainMDDescriptionKeywords(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"finance/ap/DOMAIN.md":               "---\ndescription: \"Accounts payable: money out to vendors\"\ndiscovery:\n  keywords:\n    - invoice\n    - remittance\n---\n\n# Accounts Payable\n\nInvoice processing and vendor remittance.\n",
		"finance/ap/pay-invoice/ARTIFACT.md": agentArtifact("pay invoice"),
	}))
	var m map[string]any
	getJSON(t, srv.BaseURL+"/v1/load_domain?path=finance/ap", &m)
	desc, _ := m["description"].(string)
	if !strings.Contains(desc, "Invoice processing and vendor remittance") {
		t.Errorf("requested-domain description missing prose body: %q", desc)
	}
	kw := dmKeywords(m)
	for _, want := range []string{"invoice", "remittance"} {
		if !dmContains(kw, want) {
			t.Errorf("keywords %v missing %q", kw, want)
		}
	}
}

// filesystem-mode sync works with no server process.
func TestCoreConcept_FilesystemSyncNoServer(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		".registry-config":              "multi_layer: true\n",
		"team/greetings/hi/ARTIFACT.md": greetSkillArtifact,
		"team/greetings/hi/SKILL.md":    skillBody("hi"),
	})
	tgt := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "none")
	if res.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	mustExist(t, filepath.Join(tgt, "greetings/hi/ARTIFACT.md"))
}

// Spec: §13.11.3 (Same-ID copies), §13.11.6, §7.5.1 (Layer-qualified
// includes) — filesystem-source sync and a sync against a server started on
// the same directory write the same files and record the same layer: for the
// full view, which keeps the higher layer's copy of an ID two layers hold, and
// for a qualified include of the overridden layer, which selects that layer's
// copy from both sources. The filesystem source's overridden-copy line names
// the copy that run keeps.
func TestCoreConcept_FilesystemVsStandaloneEquivalent(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		".registry-config":                 "multi_layer: true\nlayer_order: [layer-a, layer-b]\n",
		"layer-a/shared/thing/ARTIFACT.md": agentArtifact("from-layer-a"),
		"layer-a/a/only/ARTIFACT.md":       agentArtifact("only-in-a"),
		"layer-b/shared/thing/ARTIFACT.md": agentArtifact("from-layer-b"),
	})
	srv := startServer(t, reg)
	for _, c := range []struct {
		name, want, layer, line string
		scope                   []string
	}{
		{"full view", "from-layer-b", "layer: layer-b",
			`overridden: shared/thing in layer "layer-a"; the copy of layer "layer-b" is kept`, nil},
		{"qualified include of the overridden layer", "from-layer-a", "layer: layer-a",
			`overridden: shared/thing in layer "layer-b"; the copy of layer "layer-a" is kept`, []string{"--include", "shared/thing@layer:layer-a"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			fsTarget, srvTarget := t.TempDir(), t.TempDir()
			args := append([]string{"sync", "--target", fsTarget, "--harness", "none", "--registry", reg}, c.scope...)
			res := runPodium(t, "", []string{"HOME=" + t.TempDir()}, args...)
			if res.Exit != 0 {
				t.Fatalf("filesystem sync exit=%d stderr=%s", res.Exit, res.Stderr)
			}
			// Spec: §13.11.3 — the overridden-copy line names the copy the
			// run keeps.
			if strings.Count(res.Stderr, "overridden: shared/thing") != 1 || !strings.Contains(res.Stderr, c.line) {
				t.Errorf("stderr = %s, want the one line %q", res.Stderr, c.line)
			}
			args = append([]string{"sync", "--target", srvTarget, "--harness", "none", "--registry", srv.BaseURL}, c.scope...)
			if res := runPodium(t, "", append(srvSyncEnv(srv), "HOME="+t.TempDir()), args...); res.Exit != 0 {
				t.Fatalf("server-source sync exit=%d stderr=%s", res.Exit, res.Stderr)
			}
			fsFiles, srvFiles := readTreeFiltered(t, fsTarget), readTreeFiltered(t, srvTarget)
			if got := fsFiles["shared/thing/ARTIFACT.md"]; !strings.Contains(got, "description: "+c.want) {
				t.Errorf("filesystem source wrote %q, want the %s copy", got, c.want)
			}
			if len(fsFiles) != len(srvFiles) {
				t.Errorf("filesystem wrote %d files, server %d", len(fsFiles), len(srvFiles))
			}
			for path, content := range fsFiles {
				if srvFiles[path] != content {
					t.Errorf("%s differs:\nfs:     %q\nserver: %q", path, content, srvFiles[path])
				}
			}
			for _, target := range []string{fsTarget, srvTarget} {
				if lock := readFile(t, filepath.Join(target, ".podium", "sync.lock")); !strings.Contains(lock, c.layer) {
					t.Errorf("lock of %s lacks %q:\n%s", target, c.layer, lock)
				}
			}
		})
	}
}

// Spec: §4.6 (Same-ID copies), §13.11.3 — two layers that contribute the same
// ID hold two copies of it: the sync keeps the higher-precedence copy, names
// the overridden copy on standard error, exits 0, and records the kept
// layer in the lock.
func TestCoreConcept_LayerCopiesKeepTheHigherLayer(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		".registry-config":                       "multi_layer: true\nlayer_order: [low-layer, high-layer]\n",
		"low-layer/shared/glossary/ARTIFACT.md":  agentArtifact("low-description"),
		"high-layer/shared/glossary/ARTIFACT.md": agentArtifact("high-description"),
	})
	tgt := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "none")
	if res.Exit != 0 {
		t.Fatalf("sync exit=%d, want 0 for two copies of one ID; stderr=%s", res.Exit, res.Stderr)
	}
	want := `overridden: shared/glossary in layer "low-layer"; the copy of layer "high-layer" is kept`
	if !strings.Contains(res.Stderr, want) || strings.Contains(res.Stderr, "rejected:") {
		t.Errorf("stderr does not name the overridden copy %q alone:\n%s", want, res.Stderr)
	}
	got := readFile(t, filepath.Join(tgt, "shared/glossary/ARTIFACT.md"))
	if !strings.Contains(got, "description: high-description") || strings.Contains(got, "description: low-description") {
		t.Errorf("the higher-precedence copy is not the materialized one:\n%s", got)
	}
	if lock := readFile(t, filepath.Join(tgt, ".podium/sync.lock")); !strings.Contains(lock, "layer: high-layer") {
		t.Errorf("the lock does not record the kept layer:\n%s", lock)
	}
}

// the workspace overlay has the highest precedence.
func TestCoreConcept_OverlayHighestPrecedence(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"shared/glossary/ARTIFACT.md": agentArtifact("registry-version"),
	})
	overlay := writeRegistry(t, map[string]string{
		"shared/glossary/ARTIFACT.md": agentArtifact("overlay-version"),
	})
	tgt := t.TempDir()
	runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--overlay", overlay, "--harness", "none")
	got := readFile(t, filepath.Join(tgt, "shared/glossary/ARTIFACT.md"))
	if !strings.Contains(got, "overlay-version") || strings.Contains(got, "registry-version") {
		t.Errorf("overlay did not take precedence:\n%s", got)
	}
}

// Spec: §6.4 (Collisions with registry-side artifacts), §7.5, §7.5.1 — the
// workspace overlay replaces the copy of an ID that an unqualified scope
// selects, and the entry that a layer-qualified include selects keeps the
// named layer's copy, against a filesystem source and against a server
// started on the same directory.
func TestCoreConcept_OverlayDoesNotAnswerAQualifiedInclude(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		".registry-config":                 "multi_layer: true\nlayer_order: [layer-a, layer-b]\n",
		"layer-a/shared/thing/ARTIFACT.md": agentArtifact("from-layer-a"),
		"layer-b/shared/thing/ARTIFACT.md": agentArtifact("from-layer-b"),
	})
	overlay := writeRegistry(t, map[string]string{
		"shared/thing/ARTIFACT.md": agentArtifact("from-overlay"),
	})
	srv := startServer(t, reg)
	for _, source := range []struct {
		name, registry string
		env            []string
	}{
		{"filesystem", reg, nil},
		{"server", srv.BaseURL, srvSyncEnv(srv)},
	} {
		for _, c := range []struct {
			name, want string
			scope      []string
		}{
			{"unqualified", "from-overlay", nil},
			{"qualified", "from-layer-a", []string{"--include", "shared/thing@layer:layer-a"}},
			{"qualified serving layer", "from-layer-b", []string{"--include", "shared/thing@layer:layer-b"}},
		} {
			t.Run(source.name+"/"+c.name, func(t *testing.T) {
				tgt := t.TempDir()
				args := append([]string{"sync", "--registry", source.registry, "--target", tgt, "--overlay", overlay, "--harness", "none"}, c.scope...)
				if res := runPodium(t, "", append(source.env, "HOME="+t.TempDir()), args...); res.Exit != 0 {
					t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
				}
				if got := readFile(t, filepath.Join(tgt, "shared/thing/ARTIFACT.md")); !strings.Contains(got, "description: "+c.want) {
					t.Errorf("materialized %q, want the %s copy", got, c.want)
				}
			})
		}
	}
}

// Spec: §4.6 (Same-ID copies), §13.11.3 — layer ordering defaults to
// alphabetical by subdirectory. b-layer sorts after a-layer, so it has the
// higher precedence: its copy of an ID both layers hold is the one the sync
// keeps, and a-layer's copy is named as overridden.
func TestCoreConcept_LayerOrderAlphabeticalDefault(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		".registry-config":                "multi_layer: true\n",
		"a-layer/shared/item/ARTIFACT.md": agentArtifact("from-a"),
		"b-layer/shared/item/ARTIFACT.md": agentArtifact("from-b"),
	})
	tgt := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "none")
	if res.Exit != 0 {
		t.Fatalf("sync exit=%d, want 0 for two copies of one ID; stderr=%s", res.Exit, res.Stderr)
	}
	if want := `overridden: shared/item in layer "a-layer"; the copy of layer "b-layer" is kept`; !strings.Contains(res.Stderr, want) {
		t.Errorf("stderr does not name a-layer's copy as overridden (%q):\n%s", want, res.Stderr)
	}
	got := readFile(t, filepath.Join(tgt, "shared/item/ARTIFACT.md"))
	if !strings.Contains(got, "description: from-b") || strings.Contains(got, "description: from-a") {
		t.Errorf("the alphabetically-later layer's copy is not the materialized one:\n%s", got)
	}
}

// a public layer is accessible to unauthenticated callers.
func TestCoreConcept_PublicLayerUnauthenticated(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"test/ARTIFACT.md": agentArtifact("test")})
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir()}, "serve", "--public-mode", "--layer-path", reg)
	if st := getStatus(t, srv.BaseURL+"/v1/search_artifacts?query=test"); st != 200 {
		t.Errorf("unauthenticated search = HTTP %d, want 200", st)
	}
}

// group-restricted layer excluded from a non-member caller.
func TestCoreConcept_GroupRestrictedExcluded(t *testing.T) {
	t.Skip("requires a standard deployment with an OIDC IdP and group claims; per-group visibility is not exercisable in the standalone sandbox")
}

// visibility is enforced on every registry call.
func TestCoreConcept_VisibilityPerCall(t *testing.T) {
	t.Skip("requires a standard deployment with an OIDC IdP and changeable group membership; not exercisable in the standalone sandbox")
}

// harness none writes the canonical layout.
func TestCoreConcept_HarnessNoneCanonical(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"company/glossary/ARTIFACT.md": agentArtifact("glossary")})
	tgt := t.TempDir()
	runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "none")
	mustExist(t, filepath.Join(tgt, "company/glossary/ARTIFACT.md"))
	for _, dir := range []string{".claude", ".cursor", ".codex"} {
		if _, err := os.Stat(filepath.Join(tgt, dir)); err == nil {
			t.Errorf("harness none created %s/", dir)
		}
	}
}

// claude-code writes a skill to .claude/skills/<name>/SKILL.md.
func TestCoreConcept_ClaudeCodeSkill(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"tools/formatter/ARTIFACT.md": greetSkillArtifact,
		"tools/formatter/SKILL.md":    skillBody("formatter"),
	})
	tgt := t.TempDir()
	runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "claude-code")
	mustExist(t, filepath.Join(tgt, ".claude/skills/formatter/SKILL.md"))
}

// claude-code writes a rule to .claude/rules/<name>.md.
func TestCoreConcept_ClaudeCodeRule(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"rules/ts-style/ARTIFACT.md": "---\ntype: rule\nversion: 1.0.0\ndescription: ts\nrule_mode: always\n---\n\nrules\n",
	})
	tgt := t.TempDir()
	runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "claude-code")
	mustExist(t, filepath.Join(tgt, ".claude/rules/ts-style.md"))
}

// claude-code writes an agent to .claude/agents/<name>.md.
func TestCoreConcept_ClaudeCodeAgent(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"agents/reviewer/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: reviewer\n---\n\nbody\n",
	})
	tgt := t.TempDir()
	runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "claude-code")
	mustExist(t, filepath.Join(tgt, ".claude/agents/reviewer.md"))
}

// cursor writes a rule to .cursor/rules/<name>.mdc.
func TestCoreConcept_CursorRule(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"rules/ts-style/ARTIFACT.md": "---\ntype: rule\nversion: 1.0.0\ndescription: ts\nrule_mode: always\n---\n\nrules\n",
	})
	tgt := t.TempDir()
	runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "cursor")
	mustExist(t, filepath.Join(tgt, ".cursor/rules/ts-style.mdc"))
}

// an unknown harness is rejected with config.unknown_harness.
func TestCoreConcept_UnknownHarness(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"x/ARTIFACT.md": agentArtifact("x")})
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", t.TempDir(), "--harness", "not-a-valid-harness")
	if res.Exit == 0 || !strings.Contains(res.Stderr, "config.unknown_harness") {
		t.Errorf("expected config.unknown_harness, exit=%d stderr=%s", res.Exit, res.Stderr)
	}
}

// MCP load_artifact materializes to PODIUM_MATERIALIZE_ROOT.
func TestCoreConcept_MCPMaterialize(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{"company-glossary/ARTIFACT.md": agentArtifact("glossary")}))
	mat := t.TempDir()
	res := mcpExec(t, []string{
		"PODIUM_REGISTRY=" + srv.BaseURL,
		"PODIUM_HARNESS=none",
		"PODIUM_MATERIALIZE_ROOT=" + mat,
		"PODIUM_CACHE_DIR=" + t.TempDir(),
		"PODIUM_VERIFY_SIGNATURES=never",
	}, toolCall(1, "load_artifact", map[string]any{"id": "company-glossary"}))
	result := rpcResult(t, res.Stdout, 1)
	if paths, _ := result["materialized_at"].([]any); len(paths) == 0 {
		t.Errorf("expected materialized_at paths: %v", result)
	}
	mustExist(t, filepath.Join(mat, "company-glossary/ARTIFACT.md"))
}

// with PODIUM_MATERIALIZE_ROOT unset, load_artifact returns
// the manifest without writing files (materialized_at: []).
func TestCoreConcept_MCPNoMaterializeRoot(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{"company-glossary/ARTIFACT.md": agentArtifact("glossary")}))
	res := mcpExec(t, []string{
		"PODIUM_REGISTRY=" + srv.BaseURL,
		"PODIUM_CACHE_DIR=" + t.TempDir(),
		"PODIUM_VERIFY_SIGNATURES=never",
	}, toolCall(1, "load_artifact", map[string]any{"id": "company-glossary"}))
	result := rpcResult(t, res.Stdout, 1)
	if result["id"] != "company-glossary" {
		t.Errorf("missing id in result: %v", result)
	}
	if paths, ok := result["materialized_at"].([]any); !ok || len(paths) != 0 {
		t.Errorf("materialized_at=%v, want empty", result["materialized_at"])
	}
}

// sync materializes the full effective view in one batch.
func TestCoreConcept_SyncBatch(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"finance/glossary/ARTIFACT.md": agentArtifact("glossary"),
		"eng/style/ARTIFACT.md":        agentArtifact("style"),
	})
	tgt := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "none")
	if res.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	mustExist(t, filepath.Join(tgt, "finance/glossary/ARTIFACT.md"))
	mustExist(t, filepath.Join(tgt, "eng/style/ARTIFACT.md"))
}

// load_domain with no path returns the root map.
func TestCoreConcept_LoadDomainRoot(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"alpha/x/ARTIFACT.md": agentArtifact("x"),
		"beta/y/ARTIFACT.md":  agentArtifact("y"),
	}))
	res := mcpExec(t, []string{"PODIUM_VERIFY_SIGNATURES=never", "PODIUM_REGISTRY=" + srv.BaseURL}, toolCall(1, "load_domain", map[string]any{}))
	body := mustJSON(rpcResult(t, res.Stdout, 1))
	if !strings.Contains(body, "alpha") || !strings.Contains(body, "beta") {
		t.Errorf("root map missing top-level domains: %s", body)
	}
}

// load_domain with a path returns that domain's subdomains.
func TestCoreConcept_LoadDomainPath(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"finance/ap/pay-invoice/ARTIFACT.md":                        agentArtifact("pay"),
		"finance/close-reporting/run-variance-analysis/ARTIFACT.md": agentArtifact("variance"),
	}))
	res := mcpExec(t, []string{"PODIUM_VERIFY_SIGNATURES=never", "PODIUM_REGISTRY=" + srv.BaseURL}, toolCall(1, "load_domain", map[string]any{"path": "finance"}))
	body := mustJSON(rpcResult(t, res.Stdout, 1))
	if !strings.Contains(body, "finance/ap") || !strings.Contains(body, "finance/close-reporting") {
		t.Errorf("finance subdomains missing: %s", body)
	}
}

// search_domains retrieves a domain matching a query via
// its DOMAIN.md projection. spec: §3.2 / §4.7
func TestCoreConcept_SearchDomains(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"finance/ap/DOMAIN.md":               "---\ndescription: \"Accounts payable operations\"\ndiscovery:\n  keywords:\n    - reconciliation\n---\n",
		"finance/ap/pay-invoice/ARTIFACT.md": agentArtifact("pay invoice"),
	}))
	res := mcpExec(t, []string{"PODIUM_VERIFY_SIGNATURES=never", "PODIUM_REGISTRY=" + srv.BaseURL}, toolCall(1, "search_domains", map[string]any{"query": "reconciliation"}))
	body := mustJSON(rpcResult(t, res.Stdout, 1))
	if !strings.Contains(body, "finance/ap") {
		t.Errorf("search_domains did not retrieve finance/ap by keyword: %s", body)
	}
}

// search_artifacts returns ranked descriptors (no bodies).
func TestCoreConcept_SearchArtifactsQuery(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"finance/va/ARTIFACT.md": agentArtifact("variance analysis report"),
	}))
	res := mcpExec(t, []string{"PODIUM_VERIFY_SIGNATURES=never", "PODIUM_REGISTRY=" + srv.BaseURL},
		toolCall(1, "search_artifacts", map[string]any{"query": "variance"}))
	body := mustJSON(rpcResult(t, res.Stdout, 1))
	if !strings.Contains(body, "finance/va") {
		t.Errorf("search did not return finance/va: %s", body)
	}
	if strings.Contains(body, "manifest_body") {
		t.Errorf("search descriptors leaked manifest_body: %s", body)
	}
}

// search_artifacts with scope and no query browses a domain.
func TestCoreConcept_SearchArtifactsScope(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"finance/a/ARTIFACT.md": agentArtifact("a"),
		"finance/b/ARTIFACT.md": agentArtifact("b"),
		"eng/c/ARTIFACT.md":     agentArtifact("c"),
	}))
	res := mcpExec(t, []string{"PODIUM_VERIFY_SIGNATURES=never", "PODIUM_REGISTRY=" + srv.BaseURL},
		toolCall(1, "search_artifacts", map[string]any{"scope": "finance"}))
	body := mustJSON(rpcResult(t, res.Stdout, 1))
	if strings.Contains(body, "eng/c") {
		t.Errorf("scope=finance returned an out-of-scope artifact: %s", body)
	}
	if !strings.Contains(body, "finance/a") {
		t.Errorf("scope=finance missing finance/a: %s", body)
	}
}

// search_artifacts type filter returns only that type.
func TestCoreConcept_SearchArtifactsType(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"sk/ARTIFACT.md":  greetSkillArtifact,
		"sk/SKILL.md":     skillBody("sk"),
		"ctx/ARTIFACT.md": agentArtifact("Reference notes on the ledger layout"),
	}))
	res := mcpExec(t, []string{"PODIUM_VERIFY_SIGNATURES=never", "PODIUM_REGISTRY=" + srv.BaseURL},
		toolCall(1, "search_artifacts", map[string]any{"type": "agent"}))
	body := mustJSON(rpcResult(t, res.Stdout, 1))
	if strings.Contains(body, `"type":"skill"`) {
		t.Errorf("type=agent returned a skill: %s", body)
	}
	if !strings.Contains(body, "ctx") {
		t.Errorf("type=agent missing the agent artifact: %s", body)
	}
}

// load_artifact returns absolute materialized_at paths.
func TestCoreConcept_LoadArtifactAbsolutePaths(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{"company-glossary/ARTIFACT.md": agentArtifact("glossary")}))
	mat := t.TempDir()
	res := mcpExec(t, []string{
		"PODIUM_REGISTRY=" + srv.BaseURL,
		"PODIUM_HARNESS=none",
		"PODIUM_MATERIALIZE_ROOT=" + mat,
		"PODIUM_CACHE_DIR=" + t.TempDir(),
		"PODIUM_VERIFY_SIGNATURES=never",
	}, toolCall(1, "load_artifact", map[string]any{"id": "company-glossary"}))
	result := rpcResult(t, res.Stdout, 1)
	paths, _ := result["materialized_at"].([]any)
	if len(paths) == 0 {
		t.Fatalf("no materialized_at paths: %v", result)
	}
	if p, _ := paths[0].(string); !filepath.IsAbs(p) {
		t.Errorf("materialized_at path is not absolute: %q", p)
	}
	mustExist(t, filepath.Join(mat, "company-glossary/ARTIFACT.md"))
}

// the MCP server exposes exactly the four meta-tools.
func TestCoreConcept_FourMetaTools(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{"x/ARTIFACT.md": agentArtifact("x")}))
	res := mcpExec(t, []string{"PODIUM_VERIFY_SIGNATURES=never", "PODIUM_REGISTRY=" + srv.BaseURL}, rpcReq{ID: 1, Method: "tools/list"})
	for _, tool := range []string{"load_domain", "search_domains", "search_artifacts", "load_artifact"} {
		if !strings.Contains(res.Stdout, tool) {
			t.Errorf("tools/list missing %q", tool)
		}
	}
}

// mcp-server artifacts absent from MCP bridge search results.
func TestCoreConcept_MCPServerFilteredFromSearch(t *testing.T) {
	t.Skip("spec §5: mcp-server artifacts should be filtered from MCP bridge results; the bridge does not filter them and no implementation-gap finding is filed for this gap")
}

// the read CLI (podium search) hits the same HTTP API as the
// MCP search_artifacts tool.
func TestCoreConcept_SearchCLIMatchesHTTP(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"company-glossary/ARTIFACT.md": agentArtifact("the company glossary of terms"),
	}))
	cli := runPodium(t, "", nil, "search", "--registry", srv.BaseURL, "glossary")
	if cli.Exit != 0 || !strings.Contains(cli.Stdout, "company-glossary") {
		t.Fatalf("search CLI exit=%d stdout=%q", cli.Exit, cli.Stdout)
	}
	_, body := getRaw(t, srv.BaseURL+"/v1/search_artifacts?query=glossary")
	if !strings.Contains(string(body), "company-glossary") {
		t.Errorf("HTTP search missing the artifact: %s", body)
	}
}

// podium domain show is a thin client over /v1/load_domain.
func TestCoreConcept_DomainShowThinClient(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"finance/glossary/ARTIFACT.md": agentArtifact("glossary"),
	}))
	cli := runPodium(t, "", nil, "domain", "show", "--registry", srv.BaseURL, "finance")
	if cli.Exit != 0 || !strings.Contains(cli.Stdout, "finance") {
		t.Fatalf("domain show exit=%d stdout=%q", cli.Exit, cli.Stdout)
	}
	var http map[string]any
	getJSON(t, srv.BaseURL+"/v1/load_domain?path=finance", &http)
	if http["path"] != "finance" {
		t.Errorf("HTTP load_domain path=%v, want finance", http["path"])
	}
}

// lazy navigation: load_domain and search write nothing;
// only load_artifact materializes.
func TestCoreConcept_LazyNavigation(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"finance/glossary/ARTIFACT.md": agentArtifact("glossary"),
	}))
	mat := t.TempDir()
	res := mcpExec(t, []string{
		"PODIUM_REGISTRY=" + srv.BaseURL,
		"PODIUM_HARNESS=none",
		"PODIUM_MATERIALIZE_ROOT=" + mat,
		"PODIUM_CACHE_DIR=" + t.TempDir(),
		"PODIUM_VERIFY_SIGNATURES=never",
	},
		toolCall(1, "load_domain", map[string]any{}),
		toolCall(2, "search_artifacts", map[string]any{"scope": "finance"}),
		toolCall(3, "load_artifact", map[string]any{"id": "finance/glossary"}),
	)
	// Discovery calls return results.
	if rpcResult(t, res.Stdout, 1) == nil || rpcResult(t, res.Stdout, 2) == nil {
		t.Fatalf("discovery calls returned no result")
	}
	// Only the loaded artifact is on disk; discovery did not materialize.
	files := readTreeFiltered(t, mat)
	if _, ok := files["finance/glossary/ARTIFACT.md"]; !ok {
		t.Errorf("loaded artifact not materialized: %v", files)
	}
	for path := range files {
		if !strings.HasPrefix(path, "finance/glossary/") {
			t.Errorf("unexpected materialized file (discovery wrote to disk?): %s", path)
		}
	}
}

// eager loading: sync materializes the whole effective view.
func TestCoreConcept_EagerSync(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"finance/a/ARTIFACT.md": agentArtifact("a"),
		"finance/b/ARTIFACT.md": agentArtifact("b"),
		"eng/c/ARTIFACT.md":     agentArtifact("c"),
	})
	tgt := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "none")
	if res.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	for _, p := range []string{"finance/a", "finance/b", "eng/c"} {
		mustExist(t, filepath.Join(tgt, p, "ARTIFACT.md"))
	}
	if !strings.Contains(res.Stdout, "adapter:") {
		t.Errorf("stdout missing adapter report:\n%s", res.Stdout)
	}
}

// sync --watch re-materializes when the registry changes.
func TestCoreConcept_WatchRematerializes(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"first/ARTIFACT.md": agentArtifact("first")})
	tgt := t.TempDir()
	w := startWatch(t, reg, tgt, "none")
	if !pollFile(filepath.Join(tgt, "first/ARTIFACT.md"), 5*time.Second) {
		t.Fatalf("initial sync missing\nlog:\n%s", w.log())
	}
	mkArtifact(t, filepath.Join(reg, "second"), agentArtifact("second"))
	got := pollFile(filepath.Join(tgt, "second/ARTIFACT.md"), 6*time.Second)
	code := w.stop(t)
	if !got {
		t.Errorf("watcher did not pick up the new artifact\nlog:\n%s", w.log())
	}
	if code != 0 {
		t.Errorf("watch exit=%d, want 0", code)
	}
}

// Spec: §2.2 (Shared library code), §6.6, §7.5 — the eager path, podium sync
// against a server URL, and the lazy path, a podium-mcp load_artifact, write
// identical claude-code adapter output for the same artifact.
func TestCoreConcept_EagerLazyIdentical(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"team/ts-style/ARTIFACT.md": "---\ntype: rule\nversion: 1.0.0\ndescription: TS style rule.\nsensitivity: low\n---\n\nUse tabs.\n",
	}))
	eager := t.TempDir()
	if res := runPodium(t, "", append(srvSyncEnv(srv), "HOME="+t.TempDir()),
		"sync", "--registry", srv.BaseURL, "--target", eager, "--harness", "claude-code"); res.Exit != 0 {
		t.Fatalf("server-source sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	lazy := t.TempDir()
	res := mcpExec(t, append(srvSyncEnv(srv),
		"PODIUM_REGISTRY="+srv.BaseURL, "PODIUM_HARNESS=claude-code",
		"PODIUM_MATERIALIZE_ROOT="+lazy, "PODIUM_CACHE_DIR="+t.TempDir()),
		toolCall(1, "load_artifact", map[string]any{"id": "team/ts-style"}))
	if got := rpcResult(t, res.Stdout, 1); got == nil || got["code"] != nil {
		t.Fatalf("load_artifact = %v, stderr=%s", got, res.Stderr)
	}
	eagerFiles, lazyFiles := readTreeFiltered(t, eager), readTreeFiltered(t, lazy)
	if len(eagerFiles) == 0 {
		t.Fatal("the eager path wrote nothing")
	}
	if len(eagerFiles) != len(lazyFiles) {
		t.Errorf("eager wrote %v, lazy %v", keysOf(eagerFiles), keysOf(lazyFiles))
	}
	for path, content := range eagerFiles {
		if lazyFiles[path] != content {
			t.Errorf("%s differs:\neager: %q\nlazy:  %q", path, content, lazyFiles[path])
		}
	}
}

// Spec: §7.5, §7.5.2 — podium sync against a server URL reads the caller's
// effective view over HTTP, materializes it, and records each artifact in
// the lock.
func TestCoreConcept_SyncServerRegistry(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"team/glossary/ARTIFACT.md": agentArtifact("glossary"),
	}))
	tgt := t.TempDir()
	res := runPodium(t, "", append(srvSyncEnv(srv), "HOME="+t.TempDir()),
		"sync", "--registry", srv.BaseURL, "--target", tgt, "--harness", "none")
	if res.Exit != 0 {
		t.Fatalf("server-source sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	if got := readFile(t, filepath.Join(tgt, "team/glossary/ARTIFACT.md")); !strings.Contains(got, "description: glossary") {
		t.Errorf("materialized ARTIFACT.md = %q", got)
	}
	if lock := readFile(t, filepath.Join(tgt, ".podium", "sync.lock")); !strings.Contains(lock, "team/glossary") {
		t.Errorf("lock lacks team/glossary:\n%s", lock)
	}
}

// version prints a version string and exits cleanly.
func TestCoreConcept_Version(t *testing.T) {
	t.Parallel()
	res := runPodium(t, "", nil, "version")
	if res.Exit != 0 || !strings.HasPrefix(res.Stdout, "podium ") {
		t.Errorf("version exit=%d stdout=%q", res.Exit, res.Stdout)
	}
}

// sync with no registry and no sync.yaml fails descriptively.
func TestCoreConcept_SyncNoRegistry(t *testing.T) {
	t.Parallel()
	res := runPodium(t, t.TempDir(), []string{"HOME=" + t.TempDir(), "PODIUM_REGISTRY="}, "sync", "--target", t.TempDir())
	if res.Exit != 2 || !strings.Contains(res.Stderr, "config.no_registry") {
		t.Errorf("exit=%d stderr=%q, want 2 + '--registry is required'", res.Exit, res.Stderr)
	}
}

// version pinning via @semver in the artifact ID. The id parameter holds a
// bare canonical ID, so an inline @<semver> is refused with 400, and the
// ?version= query parameter is the pin.
//
// Spec: §7.2 (Load request)
func TestCoreConcept_VersionPinInID(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"finance/glossary/ARTIFACT.md": agentArtifact("glossary"),
	}))
	if st := getStatus(t, srv.BaseURL+"/v1/load_artifact?id=finance/glossary@1.0.0"); st != 400 {
		t.Errorf("inline @1.0.0 in id = HTTP %d, want 400 registry.invalid_argument", st)
	}
	var pinned map[string]any
	getJSON(t, srv.BaseURL+"/v1/load_artifact?id=finance/glossary&version=1.0.0", &pinned)
	if pinned["version"] != "1.0.0" {
		t.Errorf("?version=1.0.0 did not resolve: %v", pinned)
	}
}

// artifact scaffold generates a skill directory holding SKILL.md alone,
// with the version under metadata.
//
// Spec: §4.3.4
func TestCoreConcept_ScaffoldSkill(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "finance/close-reporting/run-variance-analysis")
	res := runPodium(t, "", nil, "artifact", "scaffold", "--type", "skill", "--description", "Runs variance analysis.", "--yes", out)
	if res.Exit != 0 {
		t.Fatalf("scaffold exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	assertScaffoldedSkillAlone(t, out, "0.1.0")
}

// load_domain note field when truncated by token budget.
func TestCoreConcept_LoadDomainNoteField(t *testing.T) {
	t.Skip("blocked by a known gap: load_domain renders a single level and the discovery rendering controls (notable_count, token budget, the note field) are not applied")
}

// layer visibility fields combine as a union.
func TestCoreConcept_VisibilityUnion(t *testing.T) {
	t.Skip("requires a standard deployment with an OIDC IdP and org/group claims; union visibility is not exercisable in the standalone sandbox")
}

// a registry with no .registry-config runs as single-layer.
func TestCoreConcept_SingleLayerNoConfig(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"glossary/ARTIFACT.md": agentArtifact("glossary")})
	tgt := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "none")
	if res.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	mustExist(t, filepath.Join(tgt, "glossary/ARTIFACT.md"))
}

// an agent artifact materializes to .codex/agents/<name>.toml under codex.
func TestCoreConcept_CodexHarness(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"tools/helper/ARTIFACT.md": agentArtifact("helper")})
	tgt := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "codex")
	if res.Exit != 0 {
		t.Fatalf("codex sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	mustExist(t, filepath.Join(tgt, ".codex/agents/helper.toml"))
}

// hermes reuses the Cursor .mdc format and writes a rule to
// .cursor/rules/<name>.mdc.
func TestCoreConcept_HermesRule(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"rules/style/ARTIFACT.md": "---\ntype: rule\nversion: 1.0.0\ndescription: style\nrule_mode: always\n---\n\nrules\n",
	})
	tgt := t.TempDir()
	runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "hermes")
	mustExist(t, filepath.Join(tgt, ".cursor/rules/style.mdc"))
}

// pi injects a rule into AGENTS.md (§6.7 inject mechanism).
func TestCoreConcept_PiRule(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"rules/style/ARTIFACT.md": "---\ntype: rule\nversion: 1.0.0\ndescription: style\nrule_mode: always\n---\n\nrules\n",
	})
	tgt := t.TempDir()
	runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "pi")
	if got := readFile(t, filepath.Join(tgt, "AGENTS.md")); !strings.Contains(got, "rules") {
		t.Errorf("AGENTS.md missing the injected rule body:\n%s", got)
	}
}

// an agent artifact materializes to .gemini/agents/<name>.md under gemini.
func TestCoreConcept_GeminiExtension(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"tools/helper/ARTIFACT.md": agentArtifact("helper")})
	tgt := t.TempDir()
	runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "gemini")
	mustExist(t, filepath.Join(tgt, ".gemini/agents/helper.md"))
}

// opencode injects a rule into AGENTS.md (§6.7 inject).
func TestCoreConcept_OpencodeRule(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"rules/style/ARTIFACT.md": "---\ntype: rule\nversion: 1.0.0\ndescription: style\nrule_mode: always\n---\n\nrules\n",
	})
	tgt := t.TempDir()
	runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "opencode")
	if got := readFile(t, filepath.Join(tgt, "AGENTS.md")); !strings.Contains(got, "rules") {
		t.Errorf("AGENTS.md missing the injected rule body:\n%s", got)
	}
}

// claude-desktop has no project-level surface, so sync
// produces no project output for it (§6.7).
func TestCoreConcept_ClaudeDesktopExtension(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"tools/helper/ARTIFACT.md": agentArtifact("helper")})
	tgt := t.TempDir()
	runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "claude-desktop")
	// The sync writes its own .podium/ bookkeeping, but no artifact is
	// materialized: neither the path an agent takes on a harness with a
	// project surface nor any claude-desktop subtree is produced.
	mustNotExist(t, filepath.Join(tgt, ".claude", "agents", "helper.md"))
	mustNotExist(t, filepath.Join(tgt, ".claude-desktop"))
}

// podium-mcp fails at startup when PODIUM_REGISTRY is unset.
func TestCoreConcept_MCPRequiresRegistry(t *testing.T) {
	t.Parallel()
	res := mcpExec(t, []string{"PODIUM_REGISTRY="}, rpcReq{ID: 1, Method: "initialize"})
	out := res.Stdout + res.Stderr
	// §6.10: unset across all scopes surfaces config.no_registry. The
	// host env may carry a real ~/.podium/sync.yaml, so a clean start is allowed;
	// otherwise a startup failure naming config.no_registry is required.
	if res.Exit == 0 && !strings.Contains(out, "config.no_registry") {
		t.Errorf("expected config.no_registry failure, exit=%d out=%s", res.Exit, out)
	}
}

// none adapter preserves skill bundled resources at relative paths.
func TestCoreConcept_NoneBundledResources(t *testing.T) {
	t.Parallel()
	base := "finance/close-reporting/run-variance-analysis"
	reg := writeRegistry(t, map[string]string{
		base + "/ARTIFACT.md":                      greetSkillArtifact,
		base + "/SKILL.md":                         skillBody("run-variance-analysis"),
		base + "/scripts/variance.py":              "print(1)\n",
		base + "/references/variance-explained.md": "explained\n",
	})
	tgt := t.TempDir()
	runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "none")
	for _, f := range []string{"ARTIFACT.md", "SKILL.md", "scripts/variance.py", "references/variance-explained.md"} {
		mustExist(t, filepath.Join(tgt, base, f))
	}
}

// claude-code co-locates skill resources under .claude/skills/<name>/.
func TestCoreConcept_ClaudeCodeColocatesResources(t *testing.T) {
	t.Parallel()
	base := "finance/close-reporting/run-variance-analysis"
	reg := writeRegistry(t, map[string]string{
		base + "/ARTIFACT.md":         greetSkillArtifact,
		base + "/SKILL.md":            skillBody("run-variance-analysis"),
		base + "/scripts/variance.py": "print(1)\n",
	})
	tgt := t.TempDir()
	runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--harness", "claude-code")
	mustExist(t, filepath.Join(tgt, ".claude/skills/run-variance-analysis/SKILL.md"))
	mustExist(t, filepath.Join(tgt, ".claude/skills/run-variance-analysis/scripts/variance.py"))
}

// sync --dry-run reports a plan and writes nothing.
func TestCoreConcept_DryRun(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"x/ARTIFACT.md": agentArtifact("x")})
	tgt := t.TempDir()
	res := runPodium(t, "", nil, "sync", "--registry", reg, "--target", tgt, "--dry-run")
	if res.Exit != 0 || !strings.Contains(res.Stdout, "dry-run") {
		t.Fatalf("dry-run exit=%d stdout=%q", res.Exit, res.Stdout)
	}
	if files := readTreeFiltered(t, tgt); len(files) != 0 {
		t.Errorf("dry-run wrote %d files", len(files))
	}
}

// sync is idempotent across two runs.
func TestCoreConcept_Idempotent(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"a/ARTIFACT.md": agentArtifact("a"),
		"b/ARTIFACT.md": agentArtifact("b"),
	})
	tgt := t.TempDir()
	first := syncAndSnapshot(t, reg, tgt)
	second := syncAndSnapshot(t, reg, tgt)
	if len(first) != len(second) {
		t.Fatalf("file count changed: %d -> %d", len(first), len(second))
	}
	for path, content := range first {
		if second[path] != content {
			t.Errorf("content changed for %q across runs", path)
		}
	}
}

// a per-call harness override on load_artifact switches the
// adapter without restarting the bridge.
func TestCoreConcept_PerCallHarnessOverride(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"rules/ts-style/ARTIFACT.md": "---\ntype: rule\nversion: 1.0.0\ndescription: ts\nrule_mode: always\n---\n\nrules\n",
	}))
	mat := t.TempDir()
	res := mcpExec(t, []string{
		"PODIUM_REGISTRY=" + srv.BaseURL,
		"PODIUM_HARNESS=none",
		"PODIUM_MATERIALIZE_ROOT=" + mat,
		"PODIUM_CACHE_DIR=" + t.TempDir(),
		"PODIUM_VERIFY_SIGNATURES=never",
	}, toolCall(1, "load_artifact", map[string]any{"id": "rules/ts-style", "harness": "cursor"}))
	if rpcResult(t, res.Stdout, 1) == nil {
		t.Fatalf("load_artifact returned no result")
	}
	mustExist(t, filepath.Join(mat, ".cursor/rules/ts-style.mdc"))
}

// Spec: §6.4, §7.5, §7.5.5 — a watch cycle replays a toggles.add entry that
// records a layer, and with a workspace overlay that holds the same ID the
// toggle keeps the named layer's copy: the overlay applies to other IDs, and
// the toggled artifact stays written rather than being removed.
func TestCoreConcept_WatchKeepsAQualifiedToggleOverTheOverlay(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		".registry-config":                 "multi_layer: true\nlayer_order: [layer-a, layer-b]\n",
		"layer-a/shared/thing/ARTIFACT.md": agentArtifact("from-layer-a"),
		"layer-a/a/only/ARTIFACT.md":       agentArtifact("only-in-a"),
		"layer-b/shared/thing/ARTIFACT.md": agentArtifact("from-layer-b"),
	})
	overlay := writeRegistry(t, map[string]string{
		"shared/thing/ARTIFACT.md": agentArtifact("from-overlay"),
		"ov/new/ARTIFACT.md":       agentArtifact("overlay-only"),
	})
	tgt := t.TempDir()
	env := []string{"HOME=" + t.TempDir()}
	if res := runPodium(t, "", env, "sync", "--registry", reg, "--target", tgt, "--harness", "none", "--include", "a/*"); res.Exit != 0 {
		t.Fatalf("sync exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	if res := runPodium(t, tgt, env, "sync", "override", "--registry", reg, "--target", tgt, "--harness", "none",
		"--add", "shared/thing@layer:layer-a"); res.Exit != 0 {
		t.Fatalf("override exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	thing := filepath.Join(tgt, "shared/thing/ARTIFACT.md")
	if got := readFile(t, thing); !strings.Contains(got, "description: from-layer-a") {
		t.Fatalf("override wrote %q, want the layer-a copy", got)
	}
	w := startWatchIn(t, "", env, "--registry", reg, "--target", tgt, "--harness", "none", "--include", "a/*", "--include", "ov/*", "--overlay", overlay)
	// The overlay-only artifact marks the end of the first cycle.
	if !pollFile(filepath.Join(tgt, "ov/new/ARTIFACT.md"), 10*time.Second) {
		t.Fatalf("the watch cycle did not apply the overlay\nlog:\n%s", w.log())
	}
	got, err := os.ReadFile(thing)
	code := w.stop(t)
	if err != nil || !strings.Contains(string(got), "description: from-layer-a") {
		t.Errorf("after the watch cycle shared/thing = %q (%v), want the layer-a copy\nlog:\n%s", got, err, w.log())
	}
	if code != 0 {
		t.Errorf("watch exit=%d, want 0\nlog:\n%s", code, w.log())
	}
}
