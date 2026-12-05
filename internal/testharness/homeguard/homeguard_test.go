package homeguard

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// The tests below change the process environment through isolate, so none
// of them runs in parallel. Every home they guard is a temporary directory.

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// tempHome returns a temporary directory to serve as HOME, with the go
// command's telemetry turned off under it. isolate runs the go command under
// the caller's HOME to read its directory defaults, and with telemetry on the
// detached upload child that command starts can still be writing into the
// directory when the test removes it.
func tempHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	if err := disableGoTelemetry(home); err != nil {
		t.Fatal(err)
	}
	return home
}

// goWrote reports the files the go command's telemetry wrote under home: any
// entry of its telemetry directory other than the mode file.
func goWrote(t *testing.T, home string) []string {
	t.Helper()
	var wrote []string
	dir := filepath.Join(goConfigDir(runtime.GOOS, home), "go", "telemetry")
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() != "mode" {
			wrote = append(wrote, p)
		}
		return nil
	})
	return wrote
}

// The go command writes nothing into the temporary home isolate makes, nor
// into a home tempHome makes, so removing either cannot race a telemetry
// upload child. Without the mode file the go command writes its counter files
// and upload token under the home before it exits.
func TestIsolate_GoCommandWritesNothingIntoTheHome(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go command")
	}
	home := tempHome(t)
	if goConfigDir(runtime.GOOS, home) == "" {
		t.Skip("the go command keeps its configuration outside HOME on this platform")
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	// Unset GOENV so isolate asks the go command for its default.
	t.Setenv("GOENV", "")
	if err := os.Unsetenv("GOENV"); err != nil {
		t.Fatal(err)
	}
	restore, err := isolate([]string{home}, false)
	if err != nil {
		t.Fatal(err)
	}
	defer restore()
	tmp := os.Getenv("HOME")
	if out, err := exec.Command("go", "env", "GOROOT").CombinedOutput(); err != nil {
		t.Fatalf("go env under the temporary home: %v: %s", err, out)
	}
	if w := goWrote(t, tmp); len(w) != 0 {
		t.Errorf("the go command wrote into the temporary home: %v", w)
	}
	if w := goWrote(t, home); len(w) != 0 {
		t.Errorf("the go command wrote into the caller's home: %v", w)
	}
}

// A run that leaves every .podium as it found it returns the code of fn.
func TestRun_UnchangedHomePassesTheCodeThrough(t *testing.T) {
	home := tempHome(t)
	writeFile(t, filepath.Join(home, ".podium", "sync.yaml"), "defaults: {}\n")
	for _, code := range []int{0, 3} {
		if got := run([]string{home}, false, func() int { return code }); got != code {
			t.Errorf("run = %d, want %d", got, code)
		}
	}
}

// A write under a real .podium during the run fails a passing run and keeps
// the code of a failing one. The write goes through the home that the run
// guards, which is the path a leaking test would take.
func TestRun_WriteUnderTheRealPodiumFailsTheRun(t *testing.T) {
	cases := map[string]func(t *testing.T, podium string){
		"created file": func(t *testing.T, podium string) {
			writeFile(t, filepath.Join(podium, "cache", ".resolutions", "index.db"), "x")
		},
		"modified file": func(t *testing.T, podium string) {
			path := filepath.Join(podium, "sync.yaml")
			later := time.Now().Add(time.Hour)
			if err := os.Chtimes(path, later, later); err != nil {
				t.Fatal(err)
			}
		},
		"removed file": func(t *testing.T, podium string) {
			if err := os.Remove(filepath.Join(podium, "sync.yaml")); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			home := tempHome(t)
			podium := filepath.Join(home, ".podium")
			writeFile(t, filepath.Join(podium, "sync.yaml"), "defaults: {}\n")
			if got := run([]string{home}, false, func() int { change(t, podium); return 0 }); got != 1 {
				t.Errorf("run after a change = %d, want 1", got)
			}
			if got := run([]string{home}, false, func() int { change2(t, podium); return 4 }); got != 4 {
				t.Errorf("failing run after a change = %d, want 4", got)
			}
		})
	}
}

// change2 makes a second, independent change, so the failing-run case of
// TestRun_WriteUnderTheRealPodiumFailsTheRun sees a change of its own.
func change2(t *testing.T, podium string) {
	t.Helper()
	writeFile(t, filepath.Join(podium, "audit.log"), strings.Repeat("y", 3))
	later := time.Now().Add(2 * time.Hour)
	if err := os.Chtimes(filepath.Join(podium, "audit.log"), later, later); err != nil {
		t.Fatal(err)
	}
}

// A .podium that the run creates under a home that had none fails the run,
// and the guard itself creates nothing when the directory is absent.
func TestRun_CreatedPodiumFailsAndAbsentStaysAbsent(t *testing.T) {
	home := tempHome(t)
	if got := run([]string{home}, false, func() int { return 0 }); got != 0 {
		t.Fatalf("run over an absent .podium = %d, want 0", got)
	}
	if _, err := os.Lstat(filepath.Join(home, ".podium")); !os.IsNotExist(err) {
		t.Fatalf("the guard created .podium: %v", err)
	}
	got := run([]string{home}, false, func() int {
		writeFile(t, filepath.Join(home, ".podium", "cache", "x"), "x")
		return 0
	})
	if got != 1 {
		t.Errorf("run that creates .podium = %d, want 1", got)
	}
}

// The disable variable turns the check off and keeps the isolation.
func TestRun_DisableVarSkipsTheCheck(t *testing.T) {
	t.Setenv(DisableVar, "0")
	home := tempHome(t)
	got := run([]string{home}, false, func() int {
		writeFile(t, filepath.Join(home, ".podium", "x"), "x")
		if h := os.Getenv("HOME"); h == home {
			t.Errorf("HOME was not isolated: %s", h)
		}
		return 0
	})
	if got != 0 {
		t.Errorf("run with the check disabled = %d, want 0", got)
	}
}

// isolate moves HOME and USERPROFILE to a new directory, unsets a PODIUM_*
// variable that names a path inside a guarded .podium, keeps one that does
// not, and restores all of them.
func TestIsolate_MovesTheHomeAndRestoresIt(t *testing.T) {
	home := tempHome(t)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PODIUM_CACHE_DIR", filepath.Join(home, ".podium", "cache"))
	t.Setenv("PODIUM_LAYER_PATH", "/srv/a:"+filepath.Join(home, ".podium", "layers"))
	t.Setenv("PODIUM_REGISTRY", "http://127.0.0.1:1")
	restore, err := isolate([]string{home}, false)
	if err != nil {
		t.Fatal(err)
	}
	tmp := os.Getenv("HOME")
	if tmp == home || os.Getenv("USERPROFILE") != tmp {
		t.Errorf("HOME = %q, USERPROFILE = %q; want one new directory", tmp, os.Getenv("USERPROFILE"))
	}
	if fi, err := os.Stat(tmp); err != nil || !fi.IsDir() {
		t.Errorf("the temporary home is not a directory: %v", err)
	}
	for _, k := range []string{"PODIUM_CACHE_DIR", "PODIUM_LAYER_PATH"} {
		if v, ok := os.LookupEnv(k); ok {
			t.Errorf("%s = %q survived the isolation", k, v)
		}
	}
	if os.Getenv("PODIUM_REGISTRY") != "http://127.0.0.1:1" {
		t.Error("isolate unset a variable that names no guarded path")
	}
	for _, k := range goDirVars {
		if os.Getenv(k) == "" {
			t.Errorf("%s is unset after isolate; the go command would cache under the temporary home", k)
		}
	}
	restore()
	if os.Getenv("HOME") != home || os.Getenv("USERPROFILE") != home {
		t.Errorf("restore left HOME = %q", os.Getenv("HOME"))
	}
	if os.Getenv("PODIUM_CACHE_DIR") != filepath.Join(home, ".podium", "cache") {
		t.Error("restore did not put PODIUM_CACHE_DIR back")
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Errorf("restore left the temporary home: %v", err)
	}
}

// RealHomes names the platform home that HOME selects, once.
func TestRealHomes_IncludesThePlatformHome(t *testing.T) {
	home := tempHome(t)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	homes := RealHomes()
	if !slices.Contains(homes, home) {
		t.Errorf("RealHomes = %v, want it to contain %s", homes, home)
	}
	for i, h := range homes {
		if slices.Contains(homes[i+1:], h) {
			t.Errorf("RealHomes = %v names %s twice", homes, h)
		}
	}
}

// diff orders its lines by path and names the verb of each change.
func TestDiff_NamesEachChange(t *testing.T) {
	now := time.Now()
	before := tree{root: "/h/.podium", exists: true, entries: map[string]entry{
		".":     {mode: os.ModeDir, modTime: now},
		"a":     {size: 1, modTime: now},
		"b":     {size: 1, modTime: now},
		"c/old": {size: 1, modTime: now},
	}}
	after := tree{root: "/h/.podium", exists: true, entries: map[string]entry{
		".":     {mode: os.ModeDir, modTime: now},
		"a":     {size: 2, modTime: now},
		"b":     {size: 1, modTime: now},
		"c/new": {size: 1, modTime: now},
	}}
	got := diff(before, after)
	want := []string{
		"modified " + filepath.Join("/h/.podium", "a"),
		"created " + filepath.Join("/h/.podium", "c/new"),
		"removed " + filepath.Join("/h/.podium", "c/old"),
	}
	if !slices.Equal(got, want) {
		t.Errorf("diff = %q, want %q", got, want)
	}
	if got := diff(tree{root: "/h/.podium", exists: true}, tree{root: "/h/.podium"}); !slices.Equal(got, []string{"removed /h/.podium"}) {
		t.Errorf("diff of a removed root = %q", got)
	}
}

// RunInHome's isolation makes the temporary home the working directory
// while fn runs and returns to the previous directory afterwards.
func TestRun_InHomeMovesTheWorkingDirectory(t *testing.T) {
	start, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	home := tempHome(t)
	got := run([]string{home}, true, func() int {
		wd, err := os.Getwd()
		if err != nil {
			t.Error(err)
			return 0
		}
		if resolved, _ := filepath.EvalSymlinks(os.Getenv("HOME")); wd != os.Getenv("HOME") && wd != resolved {
			t.Errorf("working directory = %s, want the temporary home %s", wd, os.Getenv("HOME"))
		}
		return 0
	})
	if got != 0 {
		t.Errorf("run = %d, want 0", got)
	}
	if wd, _ := os.Getwd(); wd != start {
		t.Errorf("working directory after the run = %s, want %s", wd, start)
	}
}

// goDirDefaults runs no go command when every directory is already set.
func TestGoDirDefaults_AllSetReturnsNothing(t *testing.T) {
	for _, k := range goDirVars {
		t.Setenv(k, t.TempDir())
	}
	t.Setenv("PATH", "")
	got, err := goDirDefaults()
	if err != nil || got != nil {
		t.Errorf("goDirDefaults = %v, %v; want nil, nil", got, err)
	}
}

// Without a go command on PATH, goDirDefaults reports the failure, and
// isolate still moves the home.
func TestIsolate_WithoutTheGoCommand(t *testing.T) {
	home := tempHome(t)
	t.Setenv("HOME", home)
	t.Setenv("GOCACHE", "")
	if err := os.Unsetenv("GOCACHE"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "")
	if _, err := goDirDefaults(); err == nil {
		t.Error("goDirDefaults without a go command returned no error")
	}
	restore, err := isolate([]string{home}, false)
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("HOME") == home {
		t.Error("HOME was not moved")
	}
	restore()
}

// A .podium that the guard cannot list fails the run before fn runs.
func TestRun_UnreadablePodiumFailsClosed(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads a directory of mode 000")
	}
	home := tempHome(t)
	podium := filepath.Join(home, ".podium")
	writeFile(t, filepath.Join(podium, "cache", "x"), "x")
	if err := os.Chmod(filepath.Join(podium, "cache"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(podium, "cache"), 0o755) })
	ran := false
	if got := run([]string{home}, false, func() int { ran = true; return 0 }); got != 1 || ran {
		t.Errorf("run over an unreadable .podium = %d (fn ran: %v), want 1 without running fn", got, ran)
	}
}
