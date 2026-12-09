package serverboot

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/sign"
)

// sigstoreBlock decodes the body of a registry.yaml sigstore block.
func sigstoreBlock(t *testing.T, body string) yamlSigstore {
	t.Helper()
	var y yamlSigstore
	if err := yaml.Unmarshal([]byte(body), &y); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
	return y
}

// Spec: §4.7.11 (Timestamp option), §13.12 — sigstore.public_good is a
// mapping whose one member, timestamp, is optional or required; a
// sigstore.instances entry takes timestamp with the same values and the
// default optional; every other value, member, and form refuses the start
// with config.invalid naming the key.
// Matrix: §6.10 (config.invalid)
func TestResolveAttestation_TimestampOption(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeRoot(t, dir, "github.json", readTestdataRoot(t, "github.trusted_root.json"))
	h := sh.New(t)
	writeRoot(t, dir, "acme.json", h.TrustedRootJSON())
	for name, tc := range map[string]struct {
		body     string
		pg       bool
		acme, gh bool
	}{
		"absent":        {body: "instances:\n  - name: acme\n    trusted_root: acme.json\n    transparency_log: true\n"},
		"empty":         {body: "public_good: {}\n"},
		"optional":      {body: "public_good:\n  timestamp: optional\ninstances:\n  - name: acme\n    trusted_root: acme.json\n    transparency_log: true\n    timestamp: optional\n"},
		"required":      {body: "public_good:\n  timestamp: required\ninstances:\n  - name: acme\n    trusted_root: acme.json\n    transparency_log: true\n    timestamp: required\n  - name: github\n    trusted_root: github.json\n    timestamp: required\n", pg: true, acme: true, gh: true},
		"instance only": {body: "instances:\n  - name: acme\n    trusted_root: acme.json\n    transparency_log: true\n    timestamp: required\n", acme: true},
	} {
		a := resolveAttestation(envMap(nil), sigstoreBlock(t, tc.body), dir, time.Now())
		if err := a.err(); err != nil {
			t.Errorf("%s: err = %v", name, err)
			continue
		}
		if a.publicGoodRequired != tc.pg {
			t.Errorf("%s: public-good required = %v, want %v", name, a.publicGoodRequired, tc.pg)
		}
		for _, fi := range a.files {
			want := map[string]bool{"acme": tc.acme, "github": tc.gh}[fi.name]
			if fi.tsRequired != want {
				t.Errorf("%s: instance %s required = %v, want %v", name, fi.name, fi.tsRequired, want)
			}
		}
	}
	for name, tc := range map[string]struct{ body, want string }{
		"scalar":         {"public_good: required\n", "sigstore.public_good must be a mapping"},
		"null":           {"public_good:\n", "sigstore.public_good must be a mapping"},
		"unknown member": {"public_good:\n  timestamps: required\n", `unknown member "timestamps"`},
		"twice":          {"public_good:\n  timestamp: required\n  timestamp: optional\n", "given twice"},
		"bad value":      {"public_good:\n  timestamp: always\n", `sigstore.public_good.timestamp "always" is neither optional nor required`},
		"empty value":    {"public_good:\n  timestamp: \"\"\n", `sigstore.public_good.timestamp "" is neither`},
		"sequence value": {"public_good:\n  timestamp: [required]\n", "sigstore.public_good.timestamp must be optional or required"},
		"instance value": {"instances:\n  - name: acme\n    trusted_root: acme.json\n    transparency_log: true\n    timestamp: Required\n", `instance "acme": timestamp "Required" is neither optional nor required`},
	} {
		var y yamlSigstore
		err := yaml.Unmarshal([]byte(tc.body), &y)
		if err == nil {
			err = resolveAttestation(envMap(nil), y, dir, time.Now()).err()
		}
		if err == nil || !strings.HasPrefix(err.Error(), "config.invalid: ") || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want config.invalid with %q", name, err, tc.want)
		}
	}
}

// Spec: §4.7.11 (Timestamp option), §13.12 — LoadConfig reads
// sigstore.public_good.timestamp and an instance's timestamp from
// registry.yaml, the started instances carry the option, a static
// public-good root file carries it too, and `podium config show` reports
// each value with its source.
func TestLoadConfig_SigstoreTimestampOption(t *testing.T) {
	dir := t.TempDir()
	writeRoot(t, dir, "github.json", readTestdataRoot(t, "github.trusted_root.json"))
	cfgPath := writeRoot(t, dir, "registry.yaml", []byte("registry:\n  sigstore:\n    public_good:\n      timestamp: required\n    instances:\n      - name: github\n        trusted_root: github.json\n        timestamp: required\n"))
	t.Setenv("HOME", dir)
	t.Setenv("PODIUM_CONFIG_FILE", cfgPath)
	t.Setenv("PODIUM_SQLITE_PATH", filepath.Join(dir, "podium.db"))
	t.Setenv(attestationRootFileEnv, writeRoot(t, dir, "pg.json", readTestdataRoot(t, "public-good.trusted_root.json")))
	c := LoadConfig()
	if err := c.validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if err := c.loadAttestationRoots(); err != nil {
		t.Fatalf("loadAttestationRoots: %v", err)
	}
	for _, name := range []string{sign.PublicGoodInstance, sign.GitHubInstance} {
		if !c.AttestationInstances()[name].TimestampRequired {
			t.Errorf("instance %s does not carry timestamp required", name)
		}
	}
	settings := map[string]Setting{}
	for _, s := range c.Settings() {
		settings[s.Name] = s
	}
	if s := settings["sigstore.public_good.timestamp"]; s.Value != "required" || s.Source != "registry.yaml:sigstore.public_good" {
		t.Errorf("public_good row = %+v", s)
	}
	if s := settings["sigstore.instances.github"]; !strings.Contains(s.Value, "timestamp=required") {
		t.Errorf("github row = %+v", s)
	}

	if err := os.WriteFile(cfgPath, []byte("registry: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(attestationRootFileEnv, "")
	c = LoadConfig()
	for _, s := range c.Settings() {
		if s.Name == "sigstore.public_good.timestamp" && (s.Value != "optional" || s.Source != "default") {
			t.Errorf("default public_good row = %+v", s)
		}
	}
}
