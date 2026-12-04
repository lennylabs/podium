package source

import (
	"errors"
	"testing"
	"time"
)

// Spec: §4.6, §13.12, §4.7.11 (Mark reset) — BuiltinProvider maps the built-in source types to
// their providers, hands the Git provider the PODIUM_GIT_FETCH_TIMEOUT
// deadline and the PODIUM_GIT_FETCH_DEPTH starting depth, and reports an
// unknown type as an invalid config so the runner can surface
// registry.invalid_argument. Git declares that it answers lineage
// queries and Local declares none, which a mark reset reads for to_commit.
func TestBuiltinProvider_KnownAndUnknown(t *testing.T) {
	t.Parallel()

	gitSource := Git{FetchTimeout: 90 * time.Second, FetchDepth: 4}
	git, err := BuiltinProvider("git", gitSource)
	if err != nil {
		t.Fatalf("git: unexpected error %v", err)
	}
	if g, ok := git.(Git); !ok || g != gitSource {
		t.Errorf("git provider = %#v, want %#v", git, gitSource)
	}

	local, err := BuiltinProvider("local", gitSource)
	if err != nil {
		t.Fatalf("local: unexpected error %v", err)
	}
	if _, ok := local.(Local); !ok {
		t.Errorf("local provider type = %T, want Local", local)
	}

	prov, err := BuiltinProvider("svn", gitSource)
	if prov != nil {
		t.Errorf("unknown source provider = %T, want nil", prov)
	}
	if !errors.Is(err, ErrInvalidConfig) {
		t.Errorf("unknown source error = %v, want ErrInvalidConfig", err)
	}
	if !AnswersLineage(git) || AnswersLineage(local) {
		t.Errorf("lineage declarations: git %v, local %v", AnswersLineage(git), AnswersLineage(local))
	}
}
