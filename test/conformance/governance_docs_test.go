// Package conformance holds the cross-cutting suites that any built-in
// or community implementation runs against. This suite verifies that the
// governance documentation matches the project-model claim in spec §1.6:
// the change process for spec changes and the changes/ directory that
// GOVERNANCE.md points readers to.
package conformance

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// repoRoot returns the absolute path to the repository root, derived from
// this test file's location so the test runs from any working directory.
func repoRoot(t testing.TB) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatalf("runtime.Caller failed")
	}
	return filepath.Join(filepath.Dir(file), "..", "..")
}

func readRepoFile(t testing.TB, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot(t), rel))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(b)
}

// governancePages are the pages §1.6 points readers to: GOVERNANCE.md and
// its published counterpart on the documentation site.
var governancePages = []string{
	"GOVERNANCE.md",
	filepath.Join("docs", "about", "governance.md"),
}

// changeFolderName matches a numbered change folder, NNNN-<slug>.
var changeFolderName = regexp.MustCompile(`^\d{4}-[a-z0-9-]+$`)

// Spec: §1.6 Project Model — "Governance. Maintainer model and a change
// process for spec changes, recorded as change folders under `changes/`; see
// `GOVERNANCE.md`." The pages the spec points to must describe the change
// process: its folder, its decisions record, and its build order. The retired
// RFC and proposal processes must not reappear on them as the live process.
func TestGovernanceDocs_DescribeChangeProcess(t *testing.T) {
	t.Parallel()

	spec := readRepoFile(t, filepath.Join("spec", "01-overview.md"))
	if !strings.Contains(spec, "change process for spec changes, recorded as change folders under `changes/`; see `GOVERNANCE.md`") {
		t.Fatalf("spec §1.6 governance claim changed; update this conformance test to match")
	}

	for _, rel := range governancePages {
		body := readRepoFile(t, rel)
		for _, want := range []string{"change process", "changes/", "decisions.md", "the spec edits first"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s does not contain %q; spec §1.6 requires it to describe the change process", rel, want)
			}
		}
		for _, retired := range []string{"RFC process", "docs/rfc", "proposal process", "`Approved`"} {
			if strings.Contains(body, retired) {
				t.Errorf("%s contains the retired phrase %q; spec §1.6 names the change process", rel, retired)
			}
		}
	}
}

// Spec: §1.6 Project Model — GOVERNANCE.md directs contributors to the
// changes/ directory and its README. The README must exist, and every
// folder directly under changes/ other than archive/ and programs/ must be a
// NNNN-<slug> change folder.
func TestGovernanceDocs_ChangesDirectoryExists(t *testing.T) {
	t.Parallel()

	governance := readRepoFile(t, "GOVERNANCE.md")
	if !strings.Contains(governance, "](changes/)") {
		t.Fatalf("GOVERNANCE.md does not link changes/; spec §1.6 points readers there for the change process")
	}
	readRepoFile(t, filepath.Join("changes", "README.md"))

	entries, err := os.ReadDir(filepath.Join(repoRoot(t), "changes"))
	if err != nil {
		t.Fatalf("read changes/: %v", err)
	}
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || name == "archive" || name == "programs" {
			continue
		}
		if !changeFolderName.MatchString(name) {
			t.Errorf("changes/%s does not follow the NNNN-<slug> folder naming changes/README.md describes", name)
		}
	}
}
