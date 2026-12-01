package metrics

import (
	"strings"
	"testing"
)

// Spec: §8.4, §13.8 — a deferred layer purge increments
// podium_layer_purge_deferred_total, which carries no labels, so the scrape
// names no layer and no tenant.
func TestRegistry_LayerPurgeDeferredHasNoLabels(t *testing.T) {
	m := New()
	m.IncLayerPurgeDeferred()
	m.IncLayerPurgeDeferred()
	body := scrape(t, m)
	if !strings.Contains(body, "\npodium_layer_purge_deferred_total 2\n") {
		t.Errorf("scrape lacks the unlabeled counter at 2:\n%s", body)
	}
	if strings.Contains(body, "podium_layer_purge_deferred_total{") {
		t.Errorf("podium_layer_purge_deferred_total carries labels")
	}
	// The help text covers both purges the counter counts.
	help := "# HELP podium_layer_purge_deferred_total Total purges the retention sweep deferred because vectors could not be deleted: an expired unregistered layer, or a tenant's expired removed versions."
	if !strings.Contains(body, help) {
		t.Errorf("scrape lacks the help text %q:\n%s", help, body)
	}
}
