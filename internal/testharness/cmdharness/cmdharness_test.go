package cmdharness

import (
	"os"
	"testing"
)

// TestIsolatedHome_StableWithinATestAndFreshPerRun pins the cache contract:
// repeated calls in one test share a directory, and a later test never
// receives a directory an earlier one removed. The second subtest stands in for
// the second run of `go test -count=2`, which has the same name as the first.
func TestIsolatedHome_StableWithinATestAndFreshPerRun(t *testing.T) {
	var first string
	t.Run("first", func(t *testing.T) {
		first = IsolatedHome(t)
		if again := IsolatedHome(t); again != first {
			t.Fatalf("second call = %q, want the first call's %q", again, first)
		}
	})
	if _, err := os.Stat(first); !os.IsNotExist(err) {
		t.Fatalf("first run's HOME %q still exists after the run ended (err=%v)", first, err)
	}
	t.Run("second", func(t *testing.T) {
		second := IsolatedHome(t)
		if second == first {
			t.Fatalf("second run reused the removed HOME %q", first)
		}
		if _, err := os.Stat(second); err != nil {
			t.Fatalf("second run's HOME: %v", err)
		}
	})
	n := 0
	testHome.Range(func(_, _ any) bool { n++; return true })
	if n != 0 {
		t.Fatalf("cache holds %d entries after the tests ended, want 0", n)
	}
}
