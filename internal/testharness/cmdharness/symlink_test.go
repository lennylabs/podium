package cmdharness

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// victimDir creates a directory outside the swept temp dir that holds an
// unlocked lock file and a file the sweep must never delete, and returns the
// directory and that file's path.
func victimDir(t *testing.T) (string, string) {
	t.Helper()
	victim := t.TempDir()
	lock, err := holdLock(victim)
	if err != nil {
		t.Fatal(err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	precious := filepath.Join(victim, "precious")
	mustWrite(t, precious)
	return victim, precious
}

// TestSweepAbandoned_LeavesASymlinkedEntryAlone sweeps a podium-cmdharness-*
// entry that is a symlink to a directory with an unlocked lock file. MkdirTemp
// never makes such an entry, so the sweep leaves it and the files it points to
// alone. An earlier removal listed the directory through the link and deleted
// the target's files.
func TestSweepAbandoned_LeavesASymlinkedEntryAlone(t *testing.T) {
	requireLocks(t)
	tmp := t.TempDir()
	victim, precious := victimDir(t)
	link := filepath.Join(tmp, buildDirPrefix+"sym")
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	sweepAbandoned(tmp)
	if !exists(precious) {
		t.Fatalf("the sweep deleted %s through the symlink %s", precious, link)
	}
	if !exists(filepath.Join(victim, lockName)) {
		t.Fatal("the sweep deleted the symlink target's lock file")
	}
}

// TestRemoveBuildDir_RefusesASymlink covers a build directory's name replaced
// by a symlink after the sweep's checks passed: the removal refuses it and
// deletes nothing through it.
func TestRemoveBuildDir_RefusesASymlink(t *testing.T) {
	requireLocks(t)
	victim, precious := victimDir(t)
	link := filepath.Join(t.TempDir(), buildDirPrefix+"swapped")
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	if err := removeBuildDir(link); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("removeBuildDir of a symlink: err = %v, want a refusal", err)
	}
	if !exists(precious) {
		t.Fatalf("removeBuildDir deleted %s through the symlink %s", precious, link)
	}
}

// TestRemoveBuildDir_SwapBeforeOpenKeepsTheTarget forces the swap into the
// window between the removal's check that dir is a real directory and its
// opening of dir: the directory is renamed away and a symlink takes its name.
// The removal finds that what it opened is not the directory it checked, and
// deletes nothing through the link.
func TestRemoveBuildDir_SwapBeforeOpenKeepsTheTarget(t *testing.T) {
	requireLocks(t)
	victim, precious := victimDir(t)
	dir := filepath.Join(t.TempDir(), buildDirPrefix+"real")
	mustMkdir(t, dir)
	mustWrite(t, filepath.Join(dir, "podium"))
	moved := dir + ".moved"
	setHook(t, &beforeBuildDirOpen, func(d string) {
		if err := os.Rename(d, moved); err != nil {
			t.Errorf("rename the build directory away: %v", err)
		}
		if err := os.Symlink(victim, d); err != nil {
			t.Errorf("swap in the symlink: %v", err)
		}
	})
	if err := removeBuildDir(dir); err == nil || !strings.Contains(err.Error(), "replaced") {
		t.Fatalf("removeBuildDir across a swap: err = %v, want a refusal", err)
	}
	if !exists(precious) {
		t.Fatalf("removeBuildDir deleted %s through the swapped-in symlink", precious)
	}
	if !exists(filepath.Join(moved, "podium")) {
		t.Fatal("removeBuildDir deleted the renamed directory's entries through a name it no longer owns")
	}
}

// TestRelease_RemovesBeforeUnlocking pins release's order: the lock is still
// held while the directory is removed, so no other process's sweep finds the
// directory unlocked before it is gone.
func TestRelease_RemovesBeforeUnlocking(t *testing.T) {
	requireLocks(t)
	t.Setenv("TMPDIR", t.TempDir())
	var r buildRoot
	r.activate()
	if _, _, err := r.path(); err != nil {
		t.Fatal(err)
	}
	held, called := false, false
	setHook(t, &beforeBuildDirOpen, func(d string) {
		called = true
		held = lockHeld(t, d)
	})
	r.release()
	if !called {
		t.Fatal("release did not remove the build directory")
	}
	if !held {
		t.Fatal("release unlocked the build directory before removing it")
	}
}

// TestRemoveBuildDir_UnlinksSymlinkEntries checks that a symlink inside a
// build directory is removed as a link, and the directory it points to keeps
// its files.
func TestRemoveBuildDir_UnlinksSymlinkEntries(t *testing.T) {
	requireLocks(t)
	victim, precious := victimDir(t)
	dir := filepath.Join(t.TempDir(), buildDirPrefix+"withlink")
	mustMkdir(t, dir)
	if err := os.Symlink(victim, filepath.Join(dir, "out")); err != nil {
		t.Fatal(err)
	}
	if err := removeBuildDir(dir); err != nil {
		t.Fatalf("removeBuildDir: %v", err)
	}
	if exists(dir) {
		t.Fatalf("%s survived its removal", dir)
	}
	if !exists(precious) {
		t.Fatalf("removeBuildDir deleted %s through a symlink entry", precious)
	}
}

// TestRemoveBuildDir_EdgeCases covers the outcomes of removeBuildDir besides a
// plain removal: a path whose parent is a file, a directory removed by a
// concurrent sweep before it is opened, a lock file that cannot be removed,
// and a name replaced after the directory was emptied.
func TestRemoveBuildDir_EdgeCases(t *testing.T) {
	t.Run("parent is a file", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "file")
		mustWrite(t, file)
		if err := removeBuildDir(filepath.Join(file, buildDirPrefix+"x")); err == nil {
			t.Fatal("removeBuildDir under a file: err = nil")
		}
	})
	t.Run("removed before open", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), buildDirPrefix+"gone")
		mustMkdir(t, dir)
		setHook(t, &beforeBuildDirOpen, func(d string) {
			if err := os.Remove(d); err != nil {
				t.Errorf("remove: %v", err)
			}
		})
		if err := removeBuildDir(dir); err != nil {
			t.Fatalf("removeBuildDir of a directory a concurrent sweep removed: %v", err)
		}
	})
	t.Run("lock file cannot be removed", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), buildDirPrefix+"lockdir")
		mustMkdir(t, dir)
		mustMkdir(t, filepath.Join(dir, lockName))
		mustWrite(t, filepath.Join(dir, lockName, "file"))
		if err := removeBuildDir(dir); err == nil {
			t.Fatal("removeBuildDir with a lock path it cannot remove: err = nil")
		}
	})
	t.Run("replaced after emptying", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), buildDirPrefix+"emptied")
		mustMkdir(t, dir)
		mustWrite(t, filepath.Join(dir, "podium"))
		replacement := filepath.Join(dir, "..", "replacement")
		mustMkdir(t, replacement)
		setHook(t, &beforeBuildDirUnlink, func(d string) {
			if err := os.Rename(d, d+".moved"); err != nil {
				t.Errorf("rename: %v", err)
			}
			if err := os.Rename(replacement, d); err != nil {
				t.Errorf("swap in: %v", err)
			}
		})
		if err := removeBuildDir(dir); err != nil {
			t.Fatalf("removeBuildDir: %v", err)
		}
		if !exists(dir) {
			t.Fatal("removeBuildDir removed a directory swapped in after it emptied its own")
		}
	})
}

// TestRemoveBuildDir_SwapAfterOpenRemovesThroughTheRoot forces the swap into
// the window after removeBuildDir opened and checked the directory: the
// directory is renamed away and a symlink to a directory with an entry of the
// same name takes its place. The entries are removed through the Root, which
// references the renamed directory, so the symlink target keeps its file. A
// removal by path would go through the symlink and delete it.
func TestRemoveBuildDir_SwapAfterOpenRemovesThroughTheRoot(t *testing.T) {
	requireLocks(t)
	victim := t.TempDir()
	precious := filepath.Join(victim, "podium")
	mustWrite(t, precious)
	dir := filepath.Join(t.TempDir(), buildDirPrefix+"opened")
	mustMkdir(t, dir)
	mustWrite(t, filepath.Join(dir, "podium"))
	moved := dir + ".moved"
	setHook(t, &afterBuildDirOpen, func(d string) {
		if err := os.Rename(d, moved); err != nil {
			t.Errorf("rename the build directory away: %v", err)
		}
		if err := os.Symlink(victim, d); err != nil {
			t.Errorf("swap in the symlink: %v", err)
		}
	})
	if err := removeBuildDir(dir); err != nil {
		t.Fatalf("removeBuildDir: %v", err)
	}
	if !exists(precious) {
		t.Fatalf("removeBuildDir deleted %s through the swapped-in symlink", precious)
	}
	if exists(filepath.Join(moved, "podium")) {
		t.Fatal("removeBuildDir left the opened directory's entry in place")
	}
}
