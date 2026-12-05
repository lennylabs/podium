package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/lennylabs/podium/pkg/layer/source"
)

// repoTransportFixture is the table the web UI's classifier test reads
// (web/ui/src/layerrights.test.ts): for each repository string, the form the
// layer object reports it in and whether the registry's local-source rule
// classifies it as naming a filesystem path on the registry host. Generating
// it from the registry's own classifier keeps the client's copy from drifting.
const repoTransportFixture = "../../../web/ui/src/testdata/repo-transport.json"

// repoTransportInputs are the repository strings the table covers: the
// network forms, the file transport, scp-like forms at the edges of go-git's
// pattern, and strings the layer object reports as [redacted].
var repoTransportInputs = []string{
	"", " ", "\t",
	"https://github.com/acme/layer.git", "HTTPS://github.com/acme/layer.git", "http://git.acme.com/layer.git",
	"https://alice:token@github.com/acme/layer.git",
	"ssh://git@github.com/acme/layer.git", "SSH://git@github.com/acme/layer.git", "git://git.acme.com/layer.git",
	"git+ssh://git@github.com/acme/layer.git", "foo://bar",
	"file:///srv/repos/layer.git", "FILE:///srv/repos/layer.git", "file://host/x", "file:/x", "file:relative",
	"git@github.com:acme/layer.git", "github.com:acme/layer.git", "host:22:path", "git@[::1]:a/b", "@h:x",
	"/srv/repos/layer.git", "./layer", "layer", "~/repos/layer", "//server/share", `\\server\share`, `C:\repos`,
	"/srv/repos@h:x", "a/b:c", "u@h", "h:", ":x", "://x",
	"host:", "github.com:", `host:\path`, `git@host:\x`, "my host:path", "host\t:path", "user@my host:a/b",
	"git@github.com:a/b.git\n", "C:/repos/layer", "c:repo", "a:b", "h:/abs", "[::1]:repo",
	"file:///srv/%zz", "https://[::1/x", "https://h:abc/x", "ssh://h:abc/x", " https://github.com/a/b.git",
	"\ufb01le:///x", "[redacted]", "1abc://x", "foo bar://x",
}

// repoTransportRow is one row of the fixture.
type repoTransportRow struct {
	Input    string `json:"input"`
	Reported string `json:"reported"`
	HostPath bool   `json:"host_path"`
}

// Spec: §7.3.1 (Local-source authorization), §13.10 (Layer panel) — the
// fixture the web UI's classifier test reads states the registry's
// classification of each repository string and the form the layer object
// reports it in. UPDATE_GOLDEN=1 rewrites it.
func TestRepoTransportFixture(t *testing.T) {
	rows := make([]repoTransportRow, 0, len(repoTransportInputs))
	for _, in := range repoTransportInputs {
		rows = append(rows, repoTransportRow{Input: in, Reported: source.RedactRepo(in), HostPath: isFileTransportRepo(in)})
	}
	want, err := json.MarshalIndent(rows, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')
	path := filepath.FromSlash(repoTransportFixture)
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(path, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v; regenerate it with UPDATE_GOLDEN=1 go test ./pkg/registry/server/ -run TestRepoTransportFixture", path, err)
	}
	if string(got) != string(want) {
		t.Fatalf("%s is stale; regenerate it with UPDATE_GOLDEN=1 go test ./pkg/registry/server/ -run TestRepoTransportFixture", path)
	}
}
