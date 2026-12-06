package e2e

import (
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Spec: §4.7.8 (Shared daily counts, The gate) — through the binary, the daily
// audit-volume count is kept in the metadata store and survives a restart. A
// registry that spends its cap refuses a reingest with 429
// quota.audit_volume_exceeded, stops gracefully, which flushes the buffered
// events, and the next process on the same store still refuses the reingest.
// The flush interval is an hour, so only the shutdown flush stores the events.
// Before the count moved into the store, the restart reset it and the second
// process admitted the reingest.
// Matrix: §6.10 (quota.audit_volume_exceeded)
func TestAuditVolume_CapSurvivesARestart(t *testing.T) {
	t.Parallel()
	repo := newGitJourneyRepo(t)
	repo.commitAgentArtifact(t, "ops/runbook", "1.0.0", "Runbook for the ingest worker", "master")
	env := []string{"HOME=" + t.TempDir(), "PODIUM_SIGN=none",
		"PODIUM_QUOTA_AUDIT_VOLUME_PER_DAY=20", "PODIUM_AUDIT_VOLUME_FLUSH_INTERVAL=1h"}
	srv := startServerArgs(t, env, "serve", "--standalone")
	st, body := apiDo(t, http.MethodPost, srv.BaseURL+"/v1/layers", map[string]any{
		"id": "team", "source_type": "git", "repo": repo.url(), "ref": "master",
	})
	apiWantStatus(t, st, 201, "register the git layer", body)
	st, code := reingestCode(t, srv, "team")
	apiWantStatus(t, st, 200, "first reingest "+code, nil)
	for i := 0; i < 20; i++ {
		st, body := apiDo(t, http.MethodGet, srv.BaseURL+"/v1/search_artifacts?query=runbook", nil)
		apiWantStatus(t, st, 200, "search", body)
	}
	if st, code := reingestCode(t, srv, "team"); st != http.StatusTooManyRequests || code != "quota.audit_volume_exceeded" {
		t.Fatalf("reingest after the cap: HTTP %d %s, want 429 quota.audit_volume_exceeded\nlog:\n%s", st, code, srv.log())
	}

	if err := srv.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("signal the server: %v", err)
	}
	select {
	case <-srv.exited:
	case <-time.After(20 * time.Second):
		t.Fatalf("the server did not stop\nlog:\n%s", srv.log())
	}
	restarted := startServerArgs(t, env, "serve", "--standalone")
	if st, code := reingestCode(t, restarted, "team"); st != http.StatusTooManyRequests || code != "quota.audit_volume_exceeded" {
		t.Fatalf("reingest after the restart: HTTP %d %s, want 429 quota.audit_volume_exceeded\nfirst log:\n%s\nsecond log:\n%s",
			st, code, srv.log(), restarted.log())
	}
}

// Spec: §4.7.8 — every audit event a request emits counts against its tenant,
// including the layer registration and the ingest events of a reingest, so
// writes alone spend the cap with no read in between. Before every event
// counted, only the meta-tool reads did, and these reingests were never
// refused.
func TestAuditVolume_WriteEventsCount(t *testing.T) {
	t.Parallel()
	repo := newGitJourneyRepo(t)
	repo.commitAgentArtifact(t, "ops/runbook", "1.0.0", "Runbook for the ingest worker", "master")
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_SIGN=none", "PODIUM_QUOTA_AUDIT_VOLUME_PER_DAY=3"}, "serve", "--standalone")
	st, body := apiDo(t, http.MethodPost, srv.BaseURL+"/v1/layers", map[string]any{
		"id": "team", "source_type": "git", "repo": repo.url(), "ref": "master",
	})
	apiWantStatus(t, st, 201, "register the git layer", body)
	for i := 0; i < 4; i++ {
		repo.commitAgentArtifact(t, "ops/runbook", "1.0."+strconv.Itoa(i+1), "Runbook for the ingest worker", "master")
		st, code := reingestCode(t, srv, "team")
		if st == http.StatusTooManyRequests && code == "quota.audit_volume_exceeded" {
			return
		}
		apiWantStatus(t, st, 200, "reingest "+code, nil)
	}
	t.Fatalf("four reingests that each store a version were never refused under a cap of 3\nlog:\n%s", srv.log())
}

// Spec: §13.12 (PODIUM_AUDIT_VOLUME_FLUSH_INTERVAL) — `podium config show
// --server` reports the flush interval with its source, and a value below 1s
// or one that does not parse refuses startup with config.invalid naming the
// variable.
func TestAuditVolume_FlushIntervalSetting(t *testing.T) {
	t.Parallel()
	out := runPodium(t, "", []string{"HOME=" + t.TempDir(), "PODIUM_AUDIT_VOLUME_FLUSH_INTERVAL=30s"}, "config", "show", "--server")
	cliWantExit(t, out, 0, "config show --server with PODIUM_AUDIT_VOLUME_FLUSH_INTERVAL=30s")
	cliContains(t, out.Stdout, "audit_volume.flush_interval", "config show settings")
	cliContains(t, out.Stdout, "30s", "config show settings")
	cliContains(t, out.Stdout, "PODIUM_AUDIT_VOLUME_FLUSH_INTERVAL", "config show source")
	for _, v := range []string{"500ms", "soon"} {
		out := runPodium(t, "", []string{"HOME=" + t.TempDir(), "PODIUM_AUDIT_VOLUME_FLUSH_INTERVAL=" + v}, "serve", "--standalone")
		combined := out.Stderr + out.Stdout
		if out.Exit == 0 || !strings.Contains(combined, "config.invalid: PODIUM_AUDIT_VOLUME_FLUSH_INTERVAL") {
			t.Errorf("serve with PODIUM_AUDIT_VOLUME_FLUSH_INTERVAL=%s: exit=%d\n%s", v, out.Exit, combined)
		}
	}
}
