package e2e

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// Spec: §13.12 — PODIUM_EMBEDDING_PROVIDER set to the empty string disables
// embedding generation, and an env var beats the config file. A registry
// started with the empty variable and a registry.yaml `embedding_provider`
// of `openai` used OpenAI, so manifest text still reached the provider. It
// now starts BM25-only and sends nothing to the provider the file names.
func TestServe_EmptyEmbeddingProviderBeatsTheFile(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "unexpected embedding request", http.StatusTeapot)
	}))
	t.Cleanup(provider.Close)

	cfgFile := filepath.Join(t.TempDir(), "registry.yaml")
	body := "registry:\n" +
		"  embedding_provider:\n" +
		"    type: openai\n" +
		"    api_key: sk-acme\n" +
		"    base_url: " + provider.URL + "\n"
	if err := os.WriteFile(cfgFile, []byte(body), 0o600); err != nil {
		t.Fatalf("write registry.yaml: %v", err)
	}
	env := vbServerEnv(t,
		"PODIUM_CONFIG_FILE="+cfgFile,
		"PODIUM_EMBEDDING_PROVIDER=",
		"OPENAI_API_KEY=",
		"PODIUM_VECTOR_OUTBOX_INTERVAL_SECONDS=1",
	)

	table := configShowSettings(t, env)
	if v, src := settingRow(t, table, "embedding_provider"); v != "" || src != "PODIUM_EMBEDDING_PROVIDER" {
		t.Errorf("config show embedding_provider = (%q, %q), want the empty value from PODIUM_EMBEDDING_PROVIDER\n%s", v, src, table)
	}

	srv := startServerArgs(t, env, "serve", "--standalone", "--layer-path", vbReg(t))
	if st := getStatus(t, srv.BaseURL+"/healthz"); st != http.StatusOK {
		t.Fatalf("healthz = %d, want 200", st)
	}
	log := srv.log()
	if !strings.Contains(log, "embeddings disabled (BM25-only; no embedding provider)") {
		t.Errorf("startup log does not report embeddings disabled:\n%s", log)
	}
	if st := getStatus(t, srv.BaseURL+"/v1/search_artifacts?query=glossary"); st != http.StatusOK {
		t.Errorf("search = %d, want 200", st)
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("the registry sent %d request(s) to the embedding provider the file names", n)
	}
}

// Spec: §13.12 — a file-backed integer variable that is not an integer of 0
// or more refuses the start with config.invalid naming the variable. It
// replaced the registry.yaml value with the default and the registry
// started.
func TestServe_UnparsableIntegerVariableRefusesStart(t *testing.T) {
	t.Parallel()
	cfgFile := filepath.Join(t.TempDir(), "registry.yaml")
	if err := os.WriteFile(cfgFile, []byte("registry:\n  read_only:\n    probe_interval_seconds: 10\n"), 0o600); err != nil {
		t.Fatalf("write registry.yaml: %v", err)
	}
	vbExpectRefuseToStart(t, vbReg(t), "PODIUM_READONLY_PROBE_INTERVAL",
		"PODIUM_CONFIG_FILE="+cfgFile, "PODIUM_READONLY_PROBE_INTERVAL=abc")
}

// Spec: §13.12 — a variable of white space alone is no value. A
// PODIUM_DEFAULT_LAYER_VISIBILITY of white space refused the start without a
// registry.yaml key; the registry now starts on the default.
func TestServe_WhiteSpaceVariableIsUnset(t *testing.T) {
	t.Parallel()
	srv := startServerArgs(t, vbServerEnv(t, "PODIUM_DEFAULT_LAYER_VISIBILITY=  "), "serve", "--standalone", "--layer-path", vbReg(t))
	if st := getStatus(t, srv.BaseURL+"/healthz"); st != http.StatusOK {
		t.Fatalf("healthz = %d, want 200", st)
	}
}
