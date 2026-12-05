package chart

import (
	"regexp"
	"strings"
	"testing"
)

// serveLine is the serving command the NOTES print, alone on its line: an
// upgrade with the values file and no per-step value.
var serveLine = regexp.MustCompile(`(?m)^  helm upgrade t <chart> -f <values>$`)

// migrationNotes renders the NOTES of a migration upgrade of the release t:
// zero replicas, the previous image, the mode, and the extra arguments.
func migrationNotes(t *testing.T, mode string, extra ...string) string {
	t.Helper()
	args := []string{"--set", "replicaCount=0", "--set", "migration.previousImage=" + previousImage,
		"--set", "migration.mode=" + mode}
	return renderNotes(t, append(args, extra...)...)
}

// notesCarry requires every want in the NOTES and none of absent.
func notesCarry(t *testing.T, notes string, want, absent []string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(notes, w) {
			t.Errorf("the NOTES do not carry %q:\n%s", w, notes)
		}
	}
	for _, a := range absent {
		if strings.Contains(notes, a) {
			t.Errorf("the NOTES carry %q:\n%s", a, notes)
		}
	}
}

// After a sign-stored-rows run, the next step of the upgrade procedure is the
// per-layer key migration, because a registry pod over a store that lacks it
// exits at start with config.layer_keys_migration_required. The run NOTES name
// that step and print no serving command, in every signing mode.
//
// Spec: §13.4 (Key migrations)
func TestChart_NotesRunNamesTheKeyMigration(t *testing.T) {
	t.Parallel()
	digest := []string{"--set", "migration.planDigest=" + zeroDigest}
	cases := map[string][]string{
		"signing on":                append([]string{"--set", withSigningKey}, digest...),
		"signing on, unsigned left": append([]string{"--set", withSigningKey, "--set", "migration.includeUnsigned=false"}, digest...),
		"signing off":               append([]string{"--set", "signing.mode=none", "--set", "migration.includeUnsigned=false"}, digest...),
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			notes := migrationNotes(t, "run", args...)
			notesCarry(t, notes,
				[]string{"--set migration.mode=layer-keys --timeout 2h", "config.layer_keys_migration_required", "podium-server layer-keys migrate"},
				[]string{"Then serve"})
			if serveLine.MatchString(notes) {
				t.Errorf("the run NOTES print the serving command before the key migration:\n%s", notes)
			}
		})
	}
}

// A layer-keys render prints its own NOTES: what the Job ran, where its log
// is, the sign-stored-rows steps a v0.4.0 store also needs, and the serving
// command. The zero-replica stop notes do not stand in for them.
//
// Spec: §13.4 (Key migrations)
func TestChart_NotesLayerKeys(t *testing.T) {
	t.Parallel()
	for name, signing := range map[string][]string{
		"signing on":  {"--set", withSigningKey},
		"signing off": {"--set", "signing.mode=none"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			notes := migrationNotes(t, "layer-keys", signing...)
			notesCarry(t, notes,
				[]string{"ran `podium-server layer-keys migrate`", "kubectl logs -n default job/t-podium-migrate",
					"Upgrading the chart from v0.4.0", "sign-stored-rows", "without migration.mode"},
				[]string{"runs no replica", "kubectl wait --for=delete"})
			if !serveLine.MatchString(notes) {
				t.Errorf("the layer-keys NOTES print no serving command:\n%s", notes)
			}
		})
	}
}

// Every migrate Job opens the store, and the open applies the additive
// schema, which can create a table or an index on a store the dry run
// otherwise leaves unchanged. The dry-run NOTES say so, naming the index the
// per-layer keys add.
//
// Spec: §13.4 (Key migrations)
func TestChart_NotesDryRunNamesTheSchemaOpen(t *testing.T) {
	t.Parallel()
	notes := migrationNotes(t, "dry-run", "--set", withSigningKey)
	notesCarry(t, notes, []string{"data_migrations", "idx_deps_from", "Every migrate Job opens the store"}, nil)
}

// specSection matches a specification section ID. The documentation rule
// keeps them out of everything the chart prints, because an operator reads
// that output without the spec at hand.
var specSection = regexp.MustCompile(`§\s*\d`)

// The chart's output cites no specification section: the NOTES of every
// mode, the rendered manifests, a render refusal, and what `helm show chart`
// and `helm show values` print.
func TestChart_OutputCitesNoSpecSection(t *testing.T) {
	t.Parallel()
	check := func(t *testing.T, what, out string) {
		t.Helper()
		if loc := specSection.FindStringIndex(out); loc != nil {
			start := max(loc[0]-80, 0)
			t.Errorf("%s cites a spec section: ...%s...", what, out[start:min(loc[1]+80, len(out))])
		}
	}
	digest := []string{"--set", "migration.planDigest=" + zeroDigest}
	for name, args := range map[string][]string{
		"serving":             {"--set", withSigningKey},
		"zero replicas":       {"--set", withSigningKey, "--set", "replicaCount=0"},
		"dry-run":             {"--set", withSigningKey, "--set", "replicaCount=0", "--set", "migration.previousImage=" + previousImage, "--set", "migration.mode=dry-run"},
		"dry-run signing off": {"--set", "signing.mode=none", "--set", "migration.includeUnsigned=false", "--set", "replicaCount=0", "--set", "migration.previousImage=" + previousImage, "--set", "migration.mode=dry-run"},
		"run":                 append([]string{"--set", withSigningKey, "--set", "replicaCount=0", "--set", "migration.previousImage=" + previousImage, "--set", "migration.mode=run"}, digest...),
		"run signing off":     append([]string{"--set", "signing.mode=none", "--set", "migration.includeUnsigned=false", "--set", "replicaCount=0", "--set", "migration.previousImage=" + previousImage, "--set", "migration.mode=run"}, digest...),
		"layer-keys":          {"--set", withSigningKey, "--set", "replicaCount=0", "--set", "migration.previousImage=" + previousImage, "--set", "migration.mode=layer-keys"},
	} {
		t.Run("notes "+name, func(t *testing.T) {
			t.Parallel()
			check(t, "the "+name+" NOTES", renderNotes(t, args...))
		})
	}
	t.Run("manifests", func(t *testing.T) {
		t.Parallel()
		check(t, "the default manifests", render(t, withSigningKey))
		for _, mode := range []string{"dry-run", "run", "layer-keys"} {
			check(t, "the "+mode+" manifests", renderMigration(t, mode))
		}
	})
	t.Run("refusal", func(t *testing.T) {
		t.Parallel()
		out, err := renderArgs(t, "--is-upgrade", "--set", withSigningKey, "--set", "replicaCount=2",
			"--set", "migration.previousImage="+previousImage, "--set", "migration.mode=layer-keys")
		if err == nil {
			t.Fatalf("a layer-keys render with serving replicas succeeded:\n%s", out)
		}
		check(t, "the replica refusal", out)
	})
	t.Run("show", func(t *testing.T) {
		t.Parallel()
		for _, what := range []string{"chart", "values"} {
			out, err := helmRun(t, "show", what, chartDir)
			if err != nil {
				t.Fatalf("helm show %s: %v\n%s", what, err, out)
			}
			check(t, "helm show "+what, out)
		}
	})
}
