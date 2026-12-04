package sync

import (
	"errors"
	"testing"
)

// Spec: §7.5.1 (Layer-qualified includes), §7.5.5, §13.11.3 — the
// filesystem-source choice of copy follows the server-source load order: a
// toggles.add layer that holds a copy wins, then the one qualified include
// whose layer holds a copy, and otherwise the highest copy. A qualified layer
// that holds no copy selects nothing, and two qualified layers that both hold
// a copy refuse the run with a *ScopeError.
func TestLayerPlan_ChooseCopy(t *testing.T) {
	t.Parallel()
	plan := newLayerPlan(ScopeFilter{Include: []string{"shared/**@layer:layer-a", "shared/two@layer:layer-b", "other/**@layer:absent"}},
		map[string]string{"shared/toggled": "layer-b"})
	for _, c := range []struct {
		id     string
		layers []string
		want   string
	}{
		{"shared/thing", []string{"layer-b", "layer-a"}, "layer-a"},
		{"shared/toggled", []string{"layer-b", "layer-a"}, "layer-b"},
		{"shared/thing", []string{"layer-b"}, ""},
		{"other/x", []string{"layer-b"}, ""},
		{"plain/x", []string{"layer-b", "layer-a"}, ""},
	} {
		got, err := plan.chooseCopy(c.id, c.layers)
		if err != nil || got != c.want {
			t.Errorf("chooseCopy(%s, %v) = %q, %v; want %q", c.id, c.layers, got, err, c.want)
		}
	}
	_, err := plan.chooseCopy("shared/two", []string{"layer-b", "layer-a"})
	var scopeErr *ScopeError
	if !errors.As(err, &scopeErr) {
		t.Errorf("two qualified layers that hold a copy = %v, want a *ScopeError", err)
	}
	if got, err := plan.chooseCopy("shared/two", []string{"layer-b"}); err != nil || got != "layer-b" {
		t.Errorf("one of the two qualified layers holds a copy: %q, %v; want layer-b", got, err)
	}
}

// Spec: §6.4, §7.5.1, §7.5.5 — a record names a layer explicitly when a
// qualified include or a toggles.add entry names that layer for its ID; a
// record with no layer is never so named.
func TestLayerPlan_SelectsNamedLayer(t *testing.T) {
	t.Parallel()
	plan := newLayerPlan(ScopeFilter{Include: []string{"shared/**@layer:layer-a"}}, map[string]string{"t/x": "layer-b"})
	for _, c := range []struct {
		id, layer string
		want      bool
	}{
		{"shared/thing", "layer-a", true},
		{"shared/thing", "layer-b", false},
		{"t/x", "layer-b", true},
		{"t/x", "layer-a", false},
		{"t/x", "", false},
	} {
		if got := plan.selectsNamedLayer(c.id, c.layer); got != c.want {
			t.Errorf("selectsNamedLayer(%s, %q) = %v, want %v", c.id, c.layer, got, c.want)
		}
	}
}
