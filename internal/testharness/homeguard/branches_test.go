package homeguard

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// fakeRunner stands in for *testing.M.
type fakeRunner struct {
	code int
	run  func()
}

func (f fakeRunner) Run() int {
	if f.run != nil {
		f.run()
	}
	return f.code
}

// guardHomes points the guard at home for the test, so no test records the
// real home.
func guardHomes(t *testing.T, home string) {
	t.Helper()
	prev := realHomes
	realHomes = func() []string { return []string{home} }
	t.Cleanup(func() { realHomes = prev })
}

// fakeGo puts a go command on PATH that prints out, so the tests reach the
// decode and set failures of goDirDefaults and isolate.
func fakeGo(t *testing.T, out string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake go command is a shell script")
	}
	dir := t.TempDir()
	// printf is a builtin, so the script runs with PATH naming only dir.
	script := "#!/bin/sh\nprintf '%s\\n' '" + out + "'\n"
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
}

// RunMain and RunMainInHome run m under the guard and pass its code through;
// RunMainInHome also runs m from the temporary home.
func TestRunMain_RunsUnderTheGuard(t *testing.T) {
	home := tempHome(t)
	guardHomes(t, home)
	if got := RunMain(fakeRunner{code: 3}); got != 3 {
		t.Errorf("RunMain = %d, want 3", got)
	}
	var wd string
	got := RunMainInHome(fakeRunner{run: func() { wd, _ = os.Getwd() }})
	if got != 0 {
		t.Errorf("RunMainInHome = %d, want 0", got)
	}
	if wd == "" || sameDir(wd, home) {
		t.Errorf("RunMainInHome ran from %q, want a temporary home", wd)
	}
	got = RunMain(fakeRunner{run: func() { writeFile(t, filepath.Join(home, ".podium", "x"), "x") }})
	if got != 1 {
		t.Errorf("RunMain over a write to the guarded home = %d, want 1", got)
	}
}

func sameDir(a, b string) bool {
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}

// RunWithoutLeaks keeps a failing code, passes a clean run, and fails a
// passing run that leaked a goroutine.
func TestRunWithoutLeaks_Branches(t *testing.T) {
	prev := findLeaks
	t.Cleanup(func() { findLeaks = prev })
	findLeaks = func() error { return errors.New("found unexpected goroutines") }
	if got := RunWithoutLeaks(fakeRunner{code: 2}); got != 2 {
		t.Errorf("failing run = %d, want 2", got)
	}
	if got := RunWithoutLeaks(fakeRunner{}); got != 1 {
		t.Errorf("passing run with a leak = %d, want 1", got)
	}
	findLeaks = func() error { return nil }
	if got := RunWithoutLeaks(fakeRunner{}); got != 0 {
		t.Errorf("clean run = %d, want 0", got)
	}
}

// accountHome looks the user ID up, fails for an ID the account database
// does not list, and uses the current user where the platform has no ID.
func TestAccountHome_Branches(t *testing.T) {
	prev := getuid
	t.Cleanup(func() { getuid = prev })
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no user IDs")
	}
	if h, err := accountHome(); err != nil || h == "" {
		t.Errorf("accountHome = %q, %v; want the account home", h, err)
	}
	getuid = func() int { return 2147480000 }
	if _, err := accountHome(); err == nil {
		t.Error("accountHome for an unlisted user ID returned no error")
	}
	home := tempHome(t)
	t.Setenv("HOME", home)
	if homes := RealHomes(); len(homes) != 1 || homes[0] != home {
		t.Errorf("RealHomes with a failed lookup = %v, want [%s]", homes, home)
	}
	getuid = func() int { return -1 }
	if h, err := accountHome(); err != nil || h == "" {
		t.Errorf("accountHome with no user ID = %q, %v; want the current user's home", h, err)
	}
}

// goDirDefaults asks the go command for the unset directories, drops an
// empty value, and reports output it cannot decode.
func TestGoDirDefaults_ReadsTheGoCommand(t *testing.T) {
	for _, k := range goDirVars {
		t.Setenv(k, "/set")
	}
	if err := os.Unsetenv("GOCACHE"); err != nil {
		t.Fatal(err)
	}
	if err := os.Unsetenv("GOENV"); err != nil {
		t.Fatal(err)
	}
	fakeGo(t, `{"GOCACHE":"/cache","GOENV":""}`)
	got, err := goDirDefaults()
	if err != nil || len(got) != 1 || got["GOCACHE"] != "/cache" {
		t.Errorf("goDirDefaults = %v, %v; want only GOCACHE=/cache", got, err)
	}
	fakeGo(t, "not json")
	if _, err := goDirDefaults(); err == nil {
		t.Error("goDirDefaults over undecodable output returned no error")
	}
}

// A setting isolate cannot make fails it and leaves HOME as it was.
func TestIsolate_RefusedSettingRestoresTheEnvironment(t *testing.T) {
	home := tempHome(t)
	t.Setenv("HOME", home)
	t.Setenv("GOCACHE", "")
	if err := os.Unsetenv("GOCACHE"); err != nil {
		t.Fatal(err)
	}
	fakeGo(t, `{"GO=CACHE":"/cache"}`)
	if _, err := isolate([]string{home}, false); err == nil {
		t.Fatal("isolate with a refused name returned no error")
	}
	if os.Getenv("HOME") != home {
		t.Errorf("HOME = %q after a failed isolate, want %s", os.Getenv("HOME"), home)
	}
	if got := run([]string{home}, false, func() int { return 0 }); got != 1 {
		t.Errorf("run with a failed isolate = %d, want 1", got)
	}
}

// enter fails for a directory that does not exist and leaves the working
// directory alone.
func TestEnter_MissingDirectory(t *testing.T) {
	start, _ := os.Getwd()
	if _, err := enter(filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Error("enter into a missing directory returned no error")
	}
	if wd, _ := os.Getwd(); wd != start {
		t.Errorf("working directory = %s, want %s", wd, start)
	}
}

// A PODIUM_* value that names a sibling of .podium stays; one that ends at
// .podium or continues with a separator is unset.
func TestNamedPodiumDir_MatchesWholeComponents(t *testing.T) {
	home := "/h/alice"
	dir := filepath.Join(home, ".podium")
	cases := map[string]string{
		dir:                            dir,
		dir + "/cache":                 dir,
		"file://" + dir + "/x":         dir,
		"/srv/a:" + dir:                dir,
		dir + "-old/x":                 "",
		"/h/alice/.podium-old:" + "/b": "",
		"":                             "",
	}
	for value, want := range cases {
		if got := namedPodiumDir(value, []string{home}); got != want {
			t.Errorf("namedPodiumDir(%q) = %q, want %q", value, got, want)
		}
	}
}

// With the check off, an unreadable entry fails nothing; with it on, the
// run fails before fn runs.
func TestRun_DisabledCheckSkipsTheFirstScan(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads a directory of mode 000")
	}
	home := tempHome(t)
	locked := filepath.Join(home, ".podium", "locked")
	if err := os.MkdirAll(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	t.Setenv(DisableVar, "0")
	ran := false
	if got := run([]string{home}, false, func() int { ran = true; return 0 }); got != 0 || !ran {
		t.Errorf("disabled run over an unreadable entry = %d (fn ran: %v), want 0 with fn run", got, ran)
	}
}

// An entry that becomes unreadable during the run fails the run.
func TestRun_UnreadableAfterTheRunFails(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads a directory of mode 000")
	}
	home := tempHome(t)
	dir := filepath.Join(home, ".podium", "d")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	got := run([]string{home}, false, func() int {
		if err := os.Chmod(dir, 0); err != nil {
			t.Error(err)
		}
		return 0
	})
	if got != 1 {
		t.Errorf("run whose .podium became unreadable = %d, want 1", got)
	}
}

// A home whose .podium cannot be examined at all fails closed.
func TestSnapshot_UnreadableParent(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads a directory of mode 000")
	}
	home := tempHome(t)
	if err := os.Chmod(home, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(home, 0o755) })
	if _, err := snapshot(podiumDir(home)); err == nil {
		t.Error("snapshot under an unreadable home returned no error")
	}
}

// A .podium that is a symbolic link is followed: a write through it fails
// the run, and a target created for a dangling link fails the run too.
func TestRun_FollowsASymlinkedPodium(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links need privileges on Windows")
	}
	home := tempHome(t)
	target := filepath.Join(t.TempDir(), "real")
	writeFile(t, filepath.Join(target, "victim.txt"), "a")
	if err := os.Symlink(target, filepath.Join(home, ".podium")); err != nil {
		t.Fatal(err)
	}
	got := run([]string{home}, false, func() int {
		writeFile(t, filepath.Join(home, ".podium", "victim.txt"), "changed")
		return 0
	})
	if got != 1 {
		t.Errorf("run that writes through the link = %d, want 1", got)
	}

	dangling := t.TempDir()
	missing := filepath.Join(t.TempDir(), "missing")
	if err := os.Symlink(missing, filepath.Join(dangling, ".podium")); err != nil {
		t.Fatal(err)
	}
	got = run([]string{dangling}, false, func() int {
		writeFile(t, filepath.Join(missing, "cache", "x"), "x")
		return 0
	})
	if got != 1 {
		t.Errorf("run that creates the target of a dangling link = %d, want 1", got)
	}
	if got := run([]string{dangling}, false, func() int { return 0 }); got != 0 {
		t.Errorf("unchanged run over the link = %d, want 0", got)
	}
}

// Without HOME, RealHomes keeps the account home alone.
func TestRealHomes_NoPlatformHome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows resolves the home from USERPROFILE")
	}
	t.Setenv("HOME", "")
	if err := os.Unsetenv("HOME"); err != nil {
		t.Fatal(err)
	}
	want, err := accountHome()
	if err != nil {
		t.Skipf("no account database entry: %v", err)
	}
	if homes := RealHomes(); len(homes) != 1 || homes[0] != want {
		t.Errorf("RealHomes without HOME = %v, want [%s]", homes, want)
	}
	t.Setenv("HOME", want)
	if homes := RealHomes(); len(homes) != 1 || homes[0] != want {
		t.Errorf("RealHomes with HOME at the account home = %v, want it once", homes)
	}
}

// enter fails when the current working directory was removed, because it
// cannot name the directory to return to. macOS still names a removed
// directory, so the test runs on Linux.
func TestEnter_RemovedWorkingDirectory(t *testing.T) {
	gone := t.TempDir()
	t.Chdir(gone)
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PWD", "")
	if _, err := os.Getwd(); err == nil {
		t.Skip("the platform still names a removed working directory")
	}
	if _, err := enter(t.TempDir()); err == nil {
		t.Error("enter from a removed working directory returned no error")
	}
}

// disableGoTelemetry reports a home it cannot create the telemetry directory
// under and a mode path it cannot write, and goConfigDir resolves each
// platform's directory, naming none under the home where the platform or
// XDG_CONFIG_HOME keeps the configuration elsewhere.
func TestDisableGoTelemetry_Branches(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "")
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := disableGoTelemetry(file); err == nil {
		t.Error("disableGoTelemetry under a regular file returned no error")
	}
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(goConfigDir(runtime.GOOS, home), "go", "telemetry", "mode"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := disableGoTelemetry(home); err == nil {
		t.Error("disableGoTelemetry over a mode directory returned no error")
	}
	for goos, want := range map[string]string{
		"darwin":  filepath.Join("/home/alice", "Library", "Application Support"),
		"linux":   filepath.Join("/home/alice", ".config"),
		"windows": "",
		"plan9":   "",
	} {
		if got := goConfigDir(goos, "/home/alice"); got != want {
			t.Errorf("goConfigDir(%s) = %q, want %q", goos, got, want)
		}
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if got := goConfigDir("linux", "/home/alice"); got != "" {
		t.Errorf("goConfigDir with XDG_CONFIG_HOME set = %q, want none", got)
	}
	if runtime.GOOS != "darwin" && runtime.GOOS != "ios" {
		if err := disableGoTelemetry("/nonexistent/home"); err != nil {
			t.Errorf("disableGoTelemetry with no directory under the home = %v", err)
		}
	}
}

// A temporary home isolate cannot turn telemetry off under fails isolate,
// which removes the directory and leaves HOME as it was.
func TestIsolate_TelemetryFailureFails(t *testing.T) {
	home := tempHome(t)
	t.Setenv("HOME", home)
	var made string
	telemetryOff = func(dir string) error {
		made = dir
		return errors.New("refused")
	}
	t.Cleanup(func() { telemetryOff = disableGoTelemetry })
	if _, err := isolate([]string{home}, false); err == nil {
		t.Fatal("isolate with a failed telemetry setting returned no error")
	}
	if os.Getenv("HOME") != home {
		t.Errorf("HOME = %q, want %s", os.Getenv("HOME"), home)
	}
	if _, err := os.Stat(made); !os.IsNotExist(err) {
		t.Errorf("the temporary home %s was not removed: %v", made, err)
	}
}
