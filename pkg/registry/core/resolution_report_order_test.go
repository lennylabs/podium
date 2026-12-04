package core_test

import (
	"context"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/registry/core"
)

// resBypassOrder is the order the §4.6 example layers take, lowest precedence
// first, for a bypass caller: the user-defined layers, which no bypass caller
// owns, below the admin-defined layers, and alice-personal below bob-personal
// because both store one order and the greater layer ID ranks higher.
const resBypassOrder = "alice-personal,bob-personal,org-defaults,team-finance"

// resOwnerOrder is the order for alice, who owns alice-personal and sees no
// other user's layer: the composition order, admin-defined layers first.
const resOwnerOrder = "org-defaults,team-finance,alice-personal"

// Spec: §7.3.5 (Attestation coverage), §4.6 (Resolution order, Layers the
// caller does not own) — the coverage report lists the layers of the
// caller's view in the §4.6 precedence order of that view, lowest first: on a
// bypass registry every user-defined layer ranks below the admin-defined
// layers, and an owner's personal layer ranks above them.
func TestResolution_CoverageListsLayersInResolutionOrder(t *testing.T) {
	t.Parallel()
	reg, _ := newResRegistry(t, resWorld{bobCopy: true})
	for caller, want := range map[string]string{"anon": resBypassOrder, "alice": resOwnerOrder} {
		cov, err := reg.AttestationCoverage(context.Background(), resCallers[caller])
		if err != nil {
			t.Fatalf("AttestationCoverage: %v", err)
		}
		got := make([]string, len(cov.Layers))
		for i, l := range cov.Layers {
			got[i] = l.Layer
		}
		if strings.Join(got, ",") != want {
			t.Errorf("%s: coverage layers %v, want %s", caller, got, want)
		}
	}
}

// Spec: §8.7, §4.6 (Resolution order, Layers the caller does not own) — the
// usage report lists the layers it covers in the §4.6 precedence order of the
// caller's effective view, lowest first, so a bypass caller's list puts every
// user-defined layer below the admin-defined layers.
func TestResolution_UsageReportListsLayersInResolutionOrder(t *testing.T) {
	t.Parallel()
	reg, _ := newResRegistry(t, resWorld{bobCopy: true})
	for caller, want := range map[string]string{"anon": resBypassOrder, "alice": resOwnerOrder} {
		report, err := reg.UsageReport(context.Background(), resCallers[caller], core.UsageQuery{Days: 1})
		if err != nil {
			t.Fatalf("UsageReport: %v", err)
		}
		got := make([]string, len(report.Layers))
		for i, l := range report.Layers {
			got[i] = l.Layer
		}
		if strings.Join(got, ",") != want {
			t.Errorf("%s: usage layers %v, want %s", caller, got, want)
		}
	}
}

// Spec: §3.5, §4.6 (Resolution order, Layers the caller does not own) — the
// scope preview lists the composition of the caller's view lowest precedence
// first, and on a bypass registry, where no caller owns a layer, that order
// ranks every user-defined layer below the admin-defined layers.
func TestResolution_ScopePreviewListsLayersInResolutionOrder(t *testing.T) {
	t.Parallel()
	reg, _ := newResRegistry(t, resWorld{bobCopy: true})
	for caller, want := range map[string]string{"anon": resBypassOrder, "alice": resOwnerOrder} {
		preview, err := reg.PreviewScope(context.Background(), resCallers[caller])
		if err != nil {
			t.Fatalf("PreviewScope: %v", err)
		}
		if got := strings.Join(preview.Layers, ","); got != want {
			t.Errorf("%s: preview layers %s, want %s", caller, got, want)
		}
	}
}
