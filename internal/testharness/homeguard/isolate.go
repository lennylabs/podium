package homeguard

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// goDirVars are the go command's directories that default to a path under
// the home. isolate pins each one the environment leaves unset to its
// current value before it moves HOME, so the binaries cmdharness builds keep
// using the developer's build and module caches instead of filling empty
// caches under the temporary home, which would rebuild every dependency and,
// offline, fail to download the modules.
var goDirVars = []string{"GOCACHE", "GOMODCACHE", "GOPATH", "GOENV"}

// telemetryOff is disableGoTelemetry, replaced by a test that fails it.
var telemetryOff = disableGoTelemetry

// isolate points HOME and USERPROFILE of the process at a new temporary
// directory, so every binary a test spawns with the inherited environment,
// and every in-process call that resolves the home, uses it. It also unsets
// each inherited PODIUM_* variable whose value names a path inside the
// .podium directory of one of homes, such as a PODIUM_CACHE_DIR exported in
// the developer's shell. With chdir it also makes the directory the working
// directory of the process. It turns the go command's telemetry off under the
// directory (disableGoTelemetry). The returned function restores the
// environment and the working directory and removes the directory.
func isolate(homes []string, chdir bool) (func(), error) {
	dir, err := os.MkdirTemp("", "podium-test-home-")
	if err != nil {
		return nil, fmt.Errorf("create the temporary home: %w", err)
	}
	// The binaries cmdharness builds run the go command under this home, so
	// it gets the telemetry mode file before anything runs there.
	if terr := telemetryOff(dir); terr != nil {
		_ = os.RemoveAll(dir)
		return nil, terr
	}
	env := &savedEnv{}
	goDirs, goErr := goDirDefaults()
	if goErr != nil {
		fmt.Fprintf(os.Stderr, "homeguard: %v; the go command builds with caches under the temporary home\n", goErr)
	}
	for k, v := range goDirs {
		err = errors.Join(err, env.change(k, &v))
	}
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		if !strings.HasPrefix(k, "PODIUM_") {
			continue
		}
		if p := namedPodiumDir(v, homes); p != "" {
			fmt.Fprintf(os.Stderr, "homeguard: unset %s for the run because it names a path inside %s\n", k, p)
			err = errors.Join(err, env.change(k, nil))
		}
	}
	err = errors.Join(err, env.change("HOME", &dir), env.change("USERPROFILE", &dir))
	back := ""
	if chdir && err == nil {
		back, err = enter(dir)
	}
	restore := func() {
		if back != "" {
			if cerr := os.Chdir(back); cerr != nil {
				fmt.Fprintf(os.Stderr, "homeguard: return to %s: %v\n", back, cerr)
			}
		}
		env.restore()
		_ = os.RemoveAll(dir)
	}
	if err != nil {
		restore()
		return nil, err
	}
	return restore, nil
}

// enter makes dir the working directory and returns the previous one. Its
// Getwd failure needs a removed working directory on a platform that
// reports it, which TestEnter_RemovedWorkingDirectory reaches on Linux.
func enter(dir string) (string, error) {
	back, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("read the working directory: %w", err)
	}
	if err := os.Chdir(dir); err != nil {
		return "", fmt.Errorf("enter the temporary home: %w", err)
	}
	return back, nil
}

// namedPodiumDir returns the .podium directory of one of homes that value
// names, or "". A match must end the value or be followed by a path or list
// separator, so a plain path, a file:// URI, and a list match, and a sibling
// such as .podium-old does not.
func namedPodiumDir(value string, homes []string) string {
	for _, h := range homes {
		dir := podiumDir(h)
		for rest := value; ; {
			i := strings.Index(rest, dir)
			if i < 0 {
				break
			}
			rest = rest[i+len(dir):]
			if rest == "" || strings.ContainsRune("/\\:;,", rune(rest[0])) {
				return dir
			}
		}
	}
	return ""
}

// goDirDefaults returns the effective value of each goDirVars entry that
// the environment leaves unset. It runs no go command when every entry is
// set.
func goDirDefaults() (map[string]string, error) {
	var unset []string
	for _, k := range goDirVars {
		if _, ok := os.LookupEnv(k); !ok {
			unset = append(unset, k)
		}
	}
	if len(unset) == 0 {
		return nil, nil
	}
	out, err := exec.Command("go", append([]string{"env", "-json"}, unset...)...).Output()
	if err != nil {
		return nil, fmt.Errorf("read the go command's directories: %w", err)
	}
	values := map[string]string{}
	if err := json.Unmarshal(out, &values); err != nil {
		return nil, fmt.Errorf("decode the go command's directories: %w", err)
	}
	for k, v := range values {
		if v == "" {
			delete(values, k)
		}
	}
	return values, nil
}

// savedEnv records the values of the variables it changes so restore can put
// them back.
type savedEnv struct {
	keys []string
	old  []*string
}

func (s *savedEnv) record(k string) {
	s.keys = append(s.keys, k)
	if v, ok := os.LookupEnv(k); ok {
		s.old = append(s.old, &v)
	} else {
		s.old = append(s.old, nil)
	}
}

// change records k, then sets it to *v, or unsets it when v is nil. It
// fails for a name the platform refuses, such as one that holds "=".
func (s *savedEnv) change(k string, v *string) error {
	s.record(k)
	var err error
	if v == nil {
		err = os.Unsetenv(k)
	} else {
		err = os.Setenv(k, *v)
	}
	if err != nil {
		return fmt.Errorf("change %s: %w", k, err)
	}
	return nil
}

// restore puts the variables back in reverse order, so a variable changed
// twice ends at its first recorded value.
func (s *savedEnv) restore() {
	for i := len(s.keys) - 1; i >= 0; i-- {
		if s.old[i] == nil {
			_ = os.Unsetenv(s.keys[i])
		} else {
			_ = os.Setenv(s.keys[i], *s.old[i])
		}
	}
}
