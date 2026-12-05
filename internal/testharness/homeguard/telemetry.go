package homeguard

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// disableGoTelemetry writes the go command's telemetry mode file under home
// with the mode off. The go command keeps its telemetry under the user
// configuration directory, which on macOS and, without XDG_CONFIG_HOME, on
// Linux lies under HOME, and no environment variable turns it off: with the
// default mode a go command run under a temporary home writes counter files
// there and starts a detached upload child that keeps writing after the
// command exits. Removing the temporary home then races that child and can
// fail with "directory not empty". With the mode file present, the go command
// writes nothing else under the directory and starts no child.
func disableGoTelemetry(home string) error {
	cfg := goConfigDir(home)
	if cfg == "" {
		return nil
	}
	dir := filepath.Join(cfg, "go", "telemetry")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create the go telemetry directory: %w", err)
	}
	// The write fails only when the directory MkdirAll just made or found
	// refuses a file, such as a mode path that is itself a directory, which
	// no test arranges.
	if err := os.WriteFile(filepath.Join(dir, "mode"), []byte("off"), 0o644); err != nil {
		return fmt.Errorf("turn go telemetry off: %w", err)
	}
	return nil
}

// goConfigDir is the user configuration directory os.UserConfigDir resolves
// for a process whose HOME is home, or "" when that directory does not lie
// under home: on Windows and Plan 9, and where XDG_CONFIG_HOME names an
// absolute path.
func goConfigDir(home string) string {
	switch runtime.GOOS {
	case "darwin", "ios":
		return filepath.Join(home, "Library", "Application Support")
	case "windows", "plan9":
		return ""
	}
	if x := os.Getenv("XDG_CONFIG_HOME"); filepath.IsAbs(x) {
		return ""
	}
	return filepath.Join(home, ".config")
}
