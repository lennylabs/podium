package chart

import (
	"reflect"
	"strings"
	"testing"
)

// layerKeysContainer is the migrate Job's container in the layer-keys mode.
const layerKeysContainer = "layer-keys"

// Spec: §13.4 (Key migrations) — the layer-keys mode renders the migrate Job
// as the same post-install and post-upgrade hook, with `layer-keys migrate`
// and no plan digest or unsigned-row flag, on the store, object store, and
// signing key the registry serves from, beside the Deployment at zero
// replicas.
func TestChart_MigrateJobLayerKeys(t *testing.T) {
	t.Parallel()
	m := renderMigration(t, "layer-keys", "migration.planDigest="+zeroDigest)
	job := oneWorkload(t, m, "Job")
	jc := containerOf(t, job, layerKeysContainer)
	if want := []string{"layer-keys", "migrate"}; !reflect.DeepEqual(jc.Args, want) {
		t.Errorf("layer-keys args are %v; want %v", jc.Args, want)
	}
	ann := job.Metadata.Annotations
	if ann["helm.sh/hook"] != "post-install,post-upgrade" || ann["helm.sh/hook-delete-policy"] != "before-hook-creation" {
		t.Errorf("layer-keys Job hook annotations are %v", ann)
	}
	if job.Spec.BackoffLimit == nil || *job.Spec.BackoffLimit != 0 || job.Spec.ActiveDeadlineSeconds != nil {
		t.Errorf("layer-keys Job backoffLimit %v activeDeadlineSeconds %v; want 0 and none", job.Spec.BackoffLimit, job.Spec.ActiveDeadlineSeconds)
	}
	if d := containerOf(t, job, layerKeysContainer); d.StartupProbe != nil || len(d.Ports) != 0 {
		t.Errorf("the layer-keys container carries a probe or a port: %+v", d)
	}
	dep := oneWorkload(t, m, "Deployment")
	if dep.Spec.Replicas == nil || *dep.Spec.Replicas != 0 {
		t.Errorf("the Deployment renders replicas %v beside the layer-keys Job; want 0", dep.Spec.Replicas)
	}
	dc := containerOf(t, dep, "podium-server")
	if !reflect.DeepEqual(dc.Env, jc.Env) || !reflect.DeepEqual(dc.EnvFrom, jc.EnvFrom) ||
		!reflect.DeepEqual(dc.VolumeMounts, jc.VolumeMounts) || dc.Image != jc.Image {
		t.Errorf("the layer-keys Job reads another store or key than the registry:\njob %+v\ndeployment %+v", jc, dc)
	}
	// signing.mode none needs no includeUnsigned=false here, because the key
	// migration signs nothing.
	off := renderMigration(t, "layer-keys", "signing.mode=none")
	if c := containerOf(t, oneWorkload(t, off, "Job"), layerKeysContainer); !reflect.DeepEqual(c.Args, []string{"layer-keys", "migrate"}) {
		t.Errorf("a signing-off layer-keys Job passes %v", c.Args)
	}
	if got := renderMigration(t, "layer-keys", "migration.activeDeadlineSeconds=3600"); !strings.Contains(got, "activeDeadlineSeconds: 3600") {
		t.Error("a layer-keys Job drops migration.activeDeadlineSeconds")
	}
}

// Spec: §13.4 (Key migrations) — the layer-keys mode refuses serving
// replicas, a missing migration.previousImage, and a Job on that image, whose
// 0.7.0 podium-server treats only sign-stored-rows as a command.
func TestChart_MigrateJobLayerKeysGuards(t *testing.T) {
	t.Parallel()
	base := []string{"--is-upgrade", "--set", withSigningKey, "--set", "migration.mode=layer-keys"}
	with := func(args ...string) []string { return append(append([]string{}, base...), args...) }
	mustFail(t, "layer-keys with serving replicas",
		with("--set", "replicaCount=3", "--set", "migration.previousImage="+previousImage),
		"replicaCount=0", "stopped", "docs/deployment/operations/upgrade-notes.md")
	mustFail(t, "layer-keys without migration.previousImage",
		with("--set", "replicaCount=0"),
		"migration.previousImage", "0.7.0", "sign-stored-rows")
	mustFail(t, "layer-keys on the previous image",
		with("--set", "replicaCount=0", "--set", "image.repository=r", "--set", "image.tag=t", "--set", "migration.previousImage=r:t"),
		"migration.previousImage", "r:t")
	mustFail(t, "an unknown mode",
		[]string{"--is-upgrade", "--set", withSigningKey, "--set", "replicaCount=0", "--set", "migration.mode=keys"},
		"layer-keys")
}
