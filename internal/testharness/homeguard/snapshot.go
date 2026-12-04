package homeguard

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// entry is the metadata the guard compares for one path.
type entry struct {
	mode    fs.FileMode
	size    int64
	modTime time.Time
}

// tree is the recorded metadata of one .podium directory. exists is false
// when the directory was absent; entries maps each path relative to root,
// root itself as ".", to its metadata.
type tree struct {
	root    string
	exists  bool
	entries map[string]entry
}

// podiumDir is the .podium directory under home.
func podiumDir(home string) string { return filepath.Join(home, ".podium") }

// snapshot records the metadata of every path under root. A root that is a
// symbolic link is recorded under the key "" and followed to its target,
// which the walk covers with keys relative to the target; a dangling link
// records the link alone, so a target created later shows as created
// entries. Links below the root are not followed. A path that disappears
// between the listing of its directory and its Lstat is skipped, because a
// concurrent removal is a change the next snapshot reports.
func snapshot(root string) (tree, error) {
	t := tree{root: root, entries: map[string]entry{}}
	info, err := os.Lstat(root)
	if errors.Is(err, fs.ErrNotExist) {
		return t, nil
	}
	if err != nil {
		return t, err
	}
	t.exists = true
	walkRoot := root
	if info.Mode()&fs.ModeSymlink != 0 {
		t.entries[""] = entryOf(info)
		resolved, err := filepath.EvalSymlinks(root)
		if errors.Is(err, fs.ErrNotExist) {
			return t, nil
		}
		if err != nil {
			return t, err
		}
		walkRoot = resolved
	}
	err = filepath.WalkDir(walkRoot, func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		info, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		// Rel cannot fail: WalkDir hands back walkRoot and paths under it.
		rel, _ := filepath.Rel(walkRoot, path)
		t.entries[rel] = entryOf(info)
		return nil
	})
	return t, err
}

// entryOf is the metadata of info that the guard compares.
func entryOf(info fs.FileInfo) entry {
	return entry{mode: info.Mode(), size: info.Size(), modTime: info.ModTime()}
}

// diff names every path of after that was created, removed, or changed in
// mode, size, or modification time since before, sorted by path. A
// directory's modification time changes when an entry is created in it or
// removed from it, so a file created and removed again during the run still
// shows as a change of its directory.
func diff(before, after tree) []string {
	if !before.exists && !after.exists {
		return nil
	}
	if !before.exists {
		return []string{"created " + after.root}
	}
	if !after.exists {
		return []string{"removed " + before.root}
	}
	var out []string
	for rel, b := range before.entries {
		a, ok := after.entries[rel]
		switch {
		case !ok:
			out = append(out, "removed "+filepath.Join(before.root, rel))
		case a.mode != b.mode || a.size != b.size || !a.modTime.Equal(b.modTime):
			out = append(out, "modified "+filepath.Join(before.root, rel))
		}
	}
	for rel := range after.entries {
		if _, ok := before.entries[rel]; !ok {
			out = append(out, "created "+filepath.Join(after.root, rel))
		}
	}
	sort.Slice(out, func(i, j int) bool { return pathOf(out[i]) < pathOf(out[j]) })
	return out
}

// pathOf returns the path of a diff line, after its verb.
func pathOf(line string) string {
	_, path, _ := strings.Cut(line, " ")
	return path
}
