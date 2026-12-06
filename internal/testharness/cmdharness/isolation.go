package cmdharness

import (
	"path/filepath"
	"strings"
	"testing"
)

// IsolatedEnv returns extra with the path settings that keep a spawned
// binary inside the test's temporary home, for each key that extra does not
// set itself:
//
//   - HOME and USERPROFILE name IsolatedHome(t). Every default under
//     ~/.podium (the content cache, the resolution index, the standalone
//     store and signing key, the Sigstore TUF cache, and the local audit
//     log) then resolves inside it.
//   - PODIUM_CACHE_DIR names the cache directory under the effective HOME,
//     which is where the binaries put it by default, so an inherited value
//     from the developer's shell cannot redirect the cache.
//
// A test that sets HOME keeps it, and the cache directory follows it. An
// empty HOME, which a test sets to reach an unresolvable home, gets no cache
// directory. The result goes to a merge that lets later entries win, such as
// exec.Cmd.Env built from os.Environ().
//
// The other PODIUM_* path settings stay unset: each defaults under HOME, and
// setting one to that default is not neutral, because the binaries treat an
// explicit audit sink, store path, or configuration file as configuration
// the operator chose. homeguard unsets an inherited one that names the real
// ~/.podium.
func IsolatedEnv(t testing.TB, extra ...string) []string {
	t.Helper()
	home, hasHome := lookupEnv(extra, "HOME")
	out := append([]string(nil), extra...)
	if !hasHome {
		home = IsolatedHome(t)
		out = append(out, "HOME="+home, "USERPROFILE="+home)
	}
	if _, ok := lookupEnv(extra, "PODIUM_CACHE_DIR"); !ok && home != "" {
		out = append(out, "PODIUM_CACHE_DIR="+filepath.Join(home, ".podium", "cache"))
	}
	return out
}

// MCPSeamArgs returns the hidden flags of a podiumtest build of podium-mcp
// that replace the account home and the machine file directory with
// directories of the test (§4.7.11 Test seam). podium-mcp reads
// ~/.podium/sync.yaml and keeps its Sigstore root copy under the home that
// the account database records rather than under HOME, so no environment
// setting keeps it out of the developer's real ~/.podium; only these flags
// do. The account home is IsolatedHome(t), and the machine file directory
// is a path under it that does not exist.
//
// A test that needs another account home passes its own flags after these:
// the binary applies each flag in order, so the later value wins.
func MCPSeamArgs(t testing.TB) []string {
	t.Helper()
	home := IsolatedHome(t)
	return []string{"--test-account-home", home, "--test-machine-config-dir", filepath.Join(home, ".no-machine-config")}
}

// MaterializeRootSetting is the podium-mcp setting that names the destination
// root of every load (§6.2).
const MaterializeRootSetting = "PODIUM_MATERIALIZE_ROOT"

// MCPEnv returns env with PODIUM_MATERIALIZE_ROOT=none added when env does
// not set the variable. podium-mcp refuses to start without the variable
// (§6.2), and none selects content-only loads, which write no file: a test
// that names no root expects nothing written. A test that names a root keeps
// its own value, and a test of the refusal of an unset root builds its
// environment without MCPEnv.
func MCPEnv(env []string) []string {
	if _, ok := lookupEnv(env, MaterializeRootSetting); ok {
		return env
	}
	return append(append([]string(nil), env...), MaterializeRootSetting+"=none")
}

// lookupEnv returns the value of the last KEY=VALUE entry of env for key.
func lookupEnv(env []string, key string) (string, bool) {
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], key+"="); ok {
			return v, true
		}
	}
	return "", false
}
