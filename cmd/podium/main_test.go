package main

import (
	"os"
	"os/user"
	"path/filepath"
	"testing"

	"github.com/lennylabs/podium/internal/testharness/homeguard"
)

// TestMain pins PODIUM_NO_BROWSER for the whole cmd/podium test binary so an
// in-process loginCmd test never launches the system browser. The device-code
// login flow auto-opens the verification URL (openBrowser); a test that drives
// loginCmd past the device-auth step (for example TestLoginCmd_PollFailureExits1,
// whose stub returns verification_uri https://x) would otherwise exec
// `open https://x`. Subprocess tests are covered by the e2e harness's
// mergeEnv and by cmdharness.Run; this covers the in-process callers here.
//
// It runs the tests under homeguard.RunInHome, which points HOME (and
// USERPROFILE) and the working directory at a temporary directory, so an
// in-process registry start, such as bootServer's, writes its default SQLite
// store, signing key, and standalone files there rather than under the
// developer's real home, and a command a test runs without its own working
// directory does not discover ~/.podium as its workspace when the checkout
// lies under the home. A test that sets HOME or changes directory itself
// still wins.
func TestMain(m *testing.M) {
	if os.Getenv("PODIUM_NO_BROWSER") == "" {
		_ = os.Setenv("PODIUM_NO_BROWSER", "1")
	}
	os.Exit(homeguard.RunMainInHome(m))
}

// TestMain_RunsInTheTemporaryHome pins TestMain's isolation: HOME is not the
// account home, and the working directory is HOME, so workspace discovery
// from an in-process command starts outside the checkout.
func TestMain_RunsInTheTemporaryHome(t *testing.T) {
	home := os.Getenv("HOME")
	if u, err := user.Current(); err == nil && home == u.HomeDir {
		t.Fatalf("HOME = %q, the account home", home)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if !sameDir(t, wd, home) {
		t.Errorf("working directory = %s, want HOME %s", wd, home)
	}
}

// sameDir reports whether a and b name one directory after resolving
// symbolic links, such as /var and /private/var on macOS.
func sameDir(t *testing.T, a, b string) bool {
	t.Helper()
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}
