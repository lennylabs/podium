package chart

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Two renders of the same chart version, release name, and values are
// byte-identical, so a GitOps controller that renders the chart shows no drift
// between syncs.
//
// Spec: §13.1.2
func TestChart_RendersAreByteIdentical(t *testing.T) {
	t.Parallel()
	values := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(values, []byte("shutdown:\n  drainDelaySeconds: 10\n  timeoutSeconds: 20\nreplicaCount: 4\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := map[string][]string{
		"default":          {"--set", withSigningKey},
		"bundled postgres": {"--set", withSigningKey, "--set", "postgresql.enabled=true", "--set", "postgresql.existingSecret=pg"},
		"values file":      {"--set", withSigningKey, "-f", values},
		"migration":        upgradeArgs("dry-run"),
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			first, err := renderArgs(t, args...)
			if err != nil {
				t.Fatalf("render: %v\n%s", err, first)
			}
			second, err := renderArgs(t, args...)
			if err != nil {
				t.Fatalf("second render: %v\n%s", err, second)
			}
			if first != second {
				t.Errorf("two renders of the same values differ:\nfirst:\n%s\nsecond:\n%s", first, second)
			}
		})
	}
}

// pdb is the PodDisruptionBudget subset the tests read.
type pdb struct {
	Metadata objectMeta `yaml:"metadata"`
	Spec     struct {
		MaxUnavailable any `yaml:"maxUnavailable"`
		Selector       struct {
			MatchLabels map[string]string `yaml:"matchLabels"`
		} `yaml:"selector"`
	} `yaml:"spec"`
}

func budgets(t *testing.T, manifests string) []pdb {
	t.Helper()
	var out []pdb
	for _, n := range docsOfKind(t, manifests, "PodDisruptionBudget") {
		var b pdb
		if err := n.Decode(&b); err != nil {
			t.Fatalf("decode PodDisruptionBudget: %v", err)
		}
		out = append(out, b)
	}
	return out
}

// The default render carries a PodDisruptionBudget with maxUnavailable 1 that
// selects the Deployment's pods and no migrate Job pod. A replicaCount of 0 or
// 1, or podDisruptionBudget.enabled=false, renders none.
//
// Spec: §13.1.2
func TestChart_DisruptionBudget(t *testing.T) {
	t.Parallel()
	m := render(t, withSigningKey)
	bs := budgets(t, m)
	if len(bs) != 1 {
		t.Fatalf("the default render carries %d PodDisruptionBudget(s); want 1", len(bs))
	}
	b := bs[0]
	if b.Spec.MaxUnavailable != 1 {
		t.Errorf("maxUnavailable is %v; want 1", b.Spec.MaxUnavailable)
	}
	d := oneWorkload(t, m, "Deployment")
	if !mapsEqual(b.Spec.Selector.MatchLabels, d.Spec.Selector.MatchLabels) {
		t.Errorf("the budget selects %v; the Deployment selects %v", b.Spec.Selector.MatchLabels, d.Spec.Selector.MatchLabels)
	}
	job := oneWorkload(t, renderMigration(t, "dry-run"), "Job")
	if selects(b.Spec.Selector.MatchLabels, job.Spec.Template.Metadata.Labels) {
		t.Errorf("the budget's selector %v matches the migrate Job pod's labels %v", b.Spec.Selector.MatchLabels, job.Spec.Template.Metadata.Labels)
	}
	if got := budgets(t, render(t, withSigningKey, "podDisruptionBudget.maxUnavailable=2", "replicaCount=5")); len(got) != 1 || got[0].Spec.MaxUnavailable != 2 {
		t.Errorf("podDisruptionBudget.maxUnavailable=2 renders %+v", got)
	}
	for _, sets := range [][]string{{"replicaCount=1"}, {"replicaCount=0"}, {"podDisruptionBudget.enabled=false"}} {
		if got := budgets(t, render(t, append([]string{withSigningKey}, sets...)...)); len(got) != 0 {
			t.Errorf("%v renders %d PodDisruptionBudget(s); want none", sets, len(got))
		}
	}
	if got := budgets(t, renderMigration(t, "layer-keys")); len(got) != 0 {
		t.Errorf("a migration render at replicaCount 0 carries %d PodDisruptionBudget(s); want none", len(got))
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// selects reports whether a label selector's matchLabels match labels.
func selects(sel, labels map[string]string) bool {
	for k, v := range sel {
		if labels[k] != v {
			return false
		}
	}
	return true
}

// The registry pod template carries one topology spread constraint over the
// hostname with maxSkew 1 and ScheduleAnyway, selecting the registry pods; the
// migrate Job's pod carries none. topologyKey overrides the label, and
// topologySpread.enabled=false renders none.
//
// Spec: §13.1.2
func TestChart_TopologySpread(t *testing.T) {
	t.Parallel()
	d := oneWorkload(t, render(t, withSigningKey), "Deployment")
	c := d.Spec.Template.Spec.TopologySpreadConstraints
	if len(c) != 1 {
		t.Fatalf("the Deployment carries %d topology spread constraint(s); want 1", len(c))
	}
	got, _ := c[0].(map[string]any)
	sel, _ := got["labelSelector"].(map[string]any)
	ml, _ := sel["matchLabels"].(map[string]any)
	if got["maxSkew"] != 1 || got["topologyKey"] != "kubernetes.io/hostname" || got["whenUnsatisfiable"] != "ScheduleAnyway" {
		t.Errorf("the constraint is %v; want maxSkew 1 over kubernetes.io/hostname with ScheduleAnyway", got)
	}
	// The skew counts only the current ReplicaSet's pods, so the old pods of
	// a rollout that are about to stop do not steer the new ones.
	if keys, _ := got["matchLabelKeys"].([]any); len(keys) != 1 || keys[0] != "pod-template-hash" {
		t.Errorf("the constraint's matchLabelKeys is %v; want [pod-template-hash]", got["matchLabelKeys"])
	}
	if len(ml) != len(d.Spec.Selector.MatchLabels) {
		t.Errorf("the constraint selects %v; want the Deployment's selector %v", ml, d.Spec.Selector.MatchLabels)
	}
	for k, v := range d.Spec.Selector.MatchLabels {
		if ml[k] != v {
			t.Errorf("the constraint selects %v; want the Deployment's selector %v", ml, d.Spec.Selector.MatchLabels)
		}
	}
	job := oneWorkload(t, renderMigration(t, "dry-run"), "Job")
	if n := len(job.Spec.Template.Spec.TopologySpreadConstraints); n != 0 {
		t.Errorf("the migrate Job's pod carries %d topology spread constraint(s); want none", n)
	}
	zone := oneWorkload(t, render(t, withSigningKey, "topologySpread.topologyKey=topology.kubernetes.io/zone"), "Deployment")
	if got, _ := zone.Spec.Template.Spec.TopologySpreadConstraints[0].(map[string]any); got["topologyKey"] != "topology.kubernetes.io/zone" {
		t.Errorf("topologySpread.topologyKey renders %v", got["topologyKey"])
	}
	off := oneWorkload(t, render(t, withSigningKey, "topologySpread.enabled=false"), "Deployment")
	if n := len(off.Spec.Template.Spec.TopologySpreadConstraints); n != 0 {
		t.Errorf("topologySpread.enabled=false renders %d constraint(s)", n)
	}
}

// The pod's grace period is the drain delay plus three shutdown deadlines plus
// 30 seconds, and the container carries both shutdown variables from the same
// values, after the Secret's envFrom so they win over it, and before extraEnv.
// The migrate Job carries the same variables, because the two pods share their
// environment, and no grace period of its own.
//
// Spec: §13.1.2, §13.12 (Shutdown)
func TestChart_GracePeriodCoversTheStop(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		sets          []string
		grace         int
		drain, period string
	}{
		{nil, 90, "5s", "15s"},
		{[]string{"shutdown.drainDelaySeconds=10", "shutdown.timeoutSeconds=20"}, 110, "10s", "20s"},
		{[]string{"shutdown.drainDelaySeconds=0", "shutdown.timeoutSeconds=1"}, 43, "0s", "1s"},
	} {
		d := oneWorkload(t, render(t, append([]string{withSigningKey, "extraEnv[0].name=EXTRA", "extraEnv[0].value=x"}, tc.sets...)...), "Deployment")
		if g := d.Spec.Template.Spec.TerminationGracePeriodSecs; g == nil || *g != tc.grace {
			t.Errorf("%v: terminationGracePeriodSeconds = %v; want %d", tc.sets, g, tc.grace)
		}
		c := containerOf(t, d, "podium-server")
		if got := envValue(c, "PODIUM_SHUTDOWN_DRAIN_DELAY"); got != tc.drain {
			t.Errorf("%v: PODIUM_SHUTDOWN_DRAIN_DELAY = %q; want %q", tc.sets, got, tc.drain)
		}
		if got := envValue(c, "PODIUM_SHUTDOWN_TIMEOUT"); got != tc.period {
			t.Errorf("%v: PODIUM_SHUTDOWN_TIMEOUT = %q; want %q", tc.sets, got, tc.period)
		}
		if names := envNames(c); names[len(names)-1] != "EXTRA" {
			t.Errorf("%v: the env does not end with the extraEnv entry: %v", tc.sets, names)
		}
		if len(c.EnvFrom) == 0 {
			t.Errorf("%v: the registry container carries no envFrom", tc.sets)
		}
	}
	values := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(values, []byte("shutdown:\n  drainDelaySeconds: 7\n  timeoutSeconds: 11\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := renderArgs(t, "--set", withSigningKey, "-f", values)
	if err != nil {
		t.Fatalf("render with a values file: %v\n%s", err, out)
	}
	if g := oneWorkload(t, out, "Deployment").Spec.Template.Spec.TerminationGracePeriodSecs; g == nil || *g != 80 {
		t.Errorf("a values file with 7 and 11 renders a grace period of %v; want 80", g)
	}
	job := oneWorkload(t, renderMigration(t, "dry-run"), "Job")
	if got := envValue(containerOf(t, job, migrateContainer), "PODIUM_SHUTDOWN_DRAIN_DELAY"); got != "5s" {
		t.Errorf("the migrate Job's PODIUM_SHUTDOWN_DRAIN_DELAY = %q; want the Deployment's 5s", got)
	}
}

// A render fails when extraEnv names either shutdown variable, when a shutdown
// value is not a whole number in its range, and when the rolling update's
// maxSurge and maxUnavailable are both zero.
//
// Spec: §13.1.2
func TestChart_DisruptionGuards(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		sets []string
		want string
	}{
		{[]string{"extraEnv[0].name=PODIUM_SHUTDOWN_DRAIN_DELAY", "extraEnv[0].value=1s"}, "extraEnv sets PODIUM_SHUTDOWN_DRAIN_DELAY"},
		{[]string{"extraEnv[0].name=A", "extraEnv[0].value=b", "extraEnv[1].name=PODIUM_SHUTDOWN_TIMEOUT", "extraEnv[1].value=1s"}, "extraEnv sets PODIUM_SHUTDOWN_TIMEOUT"},
		{[]string{"shutdown.drainDelaySeconds=-1"}, "shutdown.drainDelaySeconds is -1"},
		{[]string{"shutdown.drainDelaySeconds=1.5"}, "shutdown.drainDelaySeconds is 1.5"},
		{[]string{"shutdown.timeoutSeconds=0"}, "shutdown.timeoutSeconds is 0"},
		{[]string{"shutdown.drainDelaySeconds=100000000000"}, "shutdown.drainDelaySeconds is 100000000000"},
		{[]string{"shutdown.drainDelaySeconds=3601"}, "from 0 to 3600"},
		{[]string{"shutdown.timeoutSeconds=3601"}, "from 1 to 3600"},
		{[]string{"strategy.rollingUpdate.maxSurge=0"}, "both zero"},
		{[]string{"strategy.rollingUpdate.maxSurge=0%", "strategy.rollingUpdate.maxUnavailable=0%"}, "both zero"},
	} {
		out, err := renderErr(t, append([]string{withSigningKey}, tc.sets...)...)
		if err == nil || !strings.Contains(out, tc.want) {
			t.Errorf("%v: render err=%v; want a refusal naming %q\n%s", tc.sets, err, tc.want, out)
		}
	}
	out, err := renderArgs(t, "--set", withSigningKey, "--set", "strategy.rollingUpdate.maxSurge=0",
		"--set-string", "strategy.rollingUpdate.maxUnavailable=00")
	if err == nil || !strings.Contains(out, "both zero") {
		t.Errorf("a string-valued zero maxUnavailable rendered: err=%v\n%s", err, out)
	}
	if g := oneWorkload(t, render(t, withSigningKey, "shutdown.drainDelaySeconds=3600", "shutdown.timeoutSeconds=3600"), "Deployment").Spec.Template.Spec.TerminationGracePeriodSecs; g == nil || *g != 14440 {
		t.Errorf("the largest shutdown values render a grace period of %v; want 14440", g)
	}
	out, err = renderArgs(t, "--set", withSigningKey, "--set-string", "shutdown.timeoutSeconds=15")
	if err == nil || !strings.Contains(out, "shutdown.timeoutSeconds is 15") {
		t.Errorf("a string timeout rendered: err=%v\n%s", err, out)
	}
	if _, err := renderErr(t, withSigningKey, "strategy.rollingUpdate.maxSurge=0", "strategy.rollingUpdate.maxUnavailable=1"); err != nil {
		t.Errorf("maxSurge 0 with maxUnavailable 1 is refused: %v", err)
	}
	if _, err := renderErr(t, withSigningKey, "strategy.type=Recreate", "strategy.rollingUpdate.maxSurge=0"); err != nil {
		t.Errorf("a Recreate strategy with a zero maxSurge value is refused: %v", err)
	}
}

// The readiness probe requests /readyz every 5 seconds with a 3-second
// timeout, longer than the registry's 2-second dependency probe bound, and
// marks the pod unready after 2 failures; each value is tunable.
//
// Spec: §13.1.2, §13.9
func TestChart_ReadinessProbeValues(t *testing.T) {
	t.Parallel()
	p := containerOf(t, oneWorkload(t, render(t, withSigningKey), "Deployment"), "podium-server").ReadinessProbe
	if p == nil || p.HTTPGet.Path != "/readyz" || p.PeriodSeconds != 5 || p.TimeoutSeconds != 3 || p.FailureThreshold != 2 {
		t.Fatalf("the readiness probe is %+v; want /readyz every 5s, timeout 3s, 2 failures", p)
	}
	p = containerOf(t, oneWorkload(t, render(t, withSigningKey, "readinessProbe.periodSeconds=2",
		"readinessProbe.timeoutSeconds=4", "readinessProbe.failureThreshold=6"), "Deployment"), "podium-server").ReadinessProbe
	if p.PeriodSeconds != 2 || p.TimeoutSeconds != 4 || p.FailureThreshold != 6 {
		t.Errorf("the tuned readiness probe is %+v", p)
	}
}
