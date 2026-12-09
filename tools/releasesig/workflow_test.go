package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// releaseJob is the part of a release workflow job these tests read.
type releaseJob struct {
	Needs       any               `yaml:"needs"`
	Permissions map[string]string `yaml:"permissions"`
	Env         map[string]string `yaml:"env"`
	Outputs     map[string]string `yaml:"outputs"`
	Steps       []map[string]any  `yaml:"steps"`
}

func (j releaseJob) needs() []string {
	switch n := j.Needs.(type) {
	case string:
		return []string{n}
	case []any:
		out := make([]string, 0, len(n))
		for _, v := range n {
			out = append(out, v.(string))
		}
		return out
	}
	return nil
}

func (j releaseJob) runs() string {
	var b strings.Builder
	for _, s := range j.Steps {
		if r, ok := s["run"].(string); ok {
			b.WriteString(r + "\n")
		}
	}
	return b.String()
}

func readReleaseWorkflow(t *testing.T) map[string]releaseJob {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]releaseJob `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatal(err)
	}
	return wf.Jobs
}

// Spec: §7.3.5 (Writing the signing workflow) — the release workflow signs
// SHA384SUMS with the KMS keys and publishes the signatures with the
// release, and fails closed: every job that publishes waits on the
// preflight that compares the KMS keys with the committed keys, so a
// release with missing or mismatched keys publishes nothing, and every
// publish job but the container image waits on the signing itself.
func TestReleaseWorkflow_SignsAndFailsClosed(t *testing.T) {
	jobs := readReleaseWorkflow(t)
	vars := []string{"RELEASE_SIGNING_AWS_ROLE_ARN", "RELEASE_SIGNING_AWS_REGION", "RELEASE_SIGNING_ML_DSA_KEY_ID", "RELEASE_SIGNING_P384_KEY_ID"}
	for _, name := range []string{"release-keys", "sign"} {
		job, ok := jobs[name]
		if !ok {
			t.Fatalf("the release workflow has no %s job", name)
		}
		if job.Permissions["id-token"] != "write" || job.Permissions["contents"] != "read" || len(job.Permissions) != 2 {
			t.Errorf("%s permissions = %v", name, job.Permissions)
		}
		for _, v := range vars {
			if job.Env[v] != "${{ vars."+v+" }}" {
				t.Errorf("%s env %s = %q", name, v, job.Env[v])
			}
		}
	}
	if !strings.Contains(jobs["release-keys"].runs(), "scripts/release-sign.sh check-keys") {
		t.Error("the release-keys job does not check the keys")
	}
	if !strings.Contains(jobs["sign"].runs(), "scripts/release-sign.sh sign dist") {
		t.Error("the sign job does not sign dist")
	}
	for _, need := range []string{"build", "container", "release-keys"} {
		if !slices.Contains(jobs["sign"].needs(), need) {
			t.Errorf("the sign job does not wait on %s", need)
		}
	}
	if !strings.Contains(jobs["container"].Outputs["digest"], "steps.push.outputs.digest") {
		t.Errorf("the container job does not report its digest: %v", jobs["container"].Outputs)
	}
	for _, name := range []string{"container", "publish-py", "publish-ts"} {
		if !slices.Contains(jobs[name].needs(), "release-keys") {
			t.Errorf("the %s job publishes without waiting on release-keys", name)
		}
	}
	// The image precedes sign, which signs its digest; every other publish
	// job waits on sign, so a signing failure publishes the image alone.
	for _, name := range []string{"publish-py", "publish-ts"} {
		if !slices.Contains(jobs[name].needs(), "sign") {
			t.Errorf("the %s job publishes without waiting on sign", name)
		}
	}
	if slices.Contains(jobs["container"].needs(), "sign") {
		t.Error("the container job waits on sign, which signs the image's digest")
	}
	release := jobs["release"]
	if !slices.Contains(release.needs(), "sign") {
		t.Error("the release job does not wait on sign")
	}
	downloadsSignatures := false
	for _, s := range release.Steps {
		if with, ok := s["with"].(map[string]any); ok && with["name"] == "release-signatures" && with["path"] == "dist" {
			downloadsSignatures = true
		}
	}
	if !downloadsSignatures {
		t.Error("the release job does not publish the signature files")
	}
	for name, job := range jobs {
		if job.Permissions["id-token"] == "write" && name != "release-keys" && name != "sign" &&
			name != "build" && name != "publish-py" && name != "publish-ts" {
			t.Errorf("the %s job holds id-token: write", name)
		}
	}
}
