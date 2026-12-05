package version_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/lennylabs/podium/pkg/version"
)

// Spec: §4.2 (Layer-qualified references), §6.5 — the key encoding of a
// served layer ID is the ID itself for every ID that meets the §4.6 layer ID
// rule, and escapes every other byte, so a key never holds @ or NUL.
func TestEncodeLayerRef(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"team-finance":   "team-finance",
		"acme.legal":     "acme.legal",
		"team finance":   "team%20finance",
		"acme/legal":     "acme%2Flegal",
		"A.b_c~9":        "A.b_c~9",
		"café":           "caf%C3%A9",
		"x@y":            "x%40y",
		"nul\x00byte":    "nul%00byte",
		"":               "",
		"layer:inner@ok": "layer%3Ainner%40ok",
	} {
		if got := version.EncodeLayerRef(raw); got != want {
			t.Errorf("EncodeLayerRef(%q) = %q, want %q", raw, got, want)
		}
	}
}

// Spec: §4.2 (Layer-qualified references), §4.6 (Layer IDs) — a layer-ref
// is the layer ID as it is, and a parser refuses every value that breaks the
// layer ID rule, a percent-encoded byte and the reserved ID included.
func TestParseLayerRef(t *testing.T) {
	t.Parallel()
	if got, err := version.ParseLayerRef("team-finance"); err != nil || got != "team-finance" {
		t.Fatalf("ParseLayerRef(team-finance) = %q, %v", got, err)
	}
	for _, ref := range []string{"", "team%20finance", "team%2Dfinance", "Team", "a~b", "overlay", "a b", "a@b", "a/b"} {
		if _, err := version.ParseLayerRef(ref); !errors.Is(err, version.ErrInvalidLayerRef) {
			t.Errorf("ParseLayerRef(%q) err = %v, want ErrInvalidLayerRef", ref, err)
		}
	}
}

// Spec: §4.2 (Layer-qualified references) — a reference has one reading:
// the ID before the first @, then an optional layer qualifier before an
// optional pin.
func TestParseReference(t *testing.T) {
	t.Parallel()
	ok := []struct {
		in  string
		ref version.Reference
	}{
		{"finance/ap/pay-invoice", version.Reference{ID: "finance/ap/pay-invoice"}},
		{"finance/ap/pay-invoice@1.2.0", version.Reference{ID: "finance/ap/pay-invoice", Pin: "1.2.0"}},
		{"finance/ap/pay-invoice@layer:team-finance", version.Reference{ID: "finance/ap/pay-invoice", Layer: "team-finance"}},
		{"finance/ap/pay-invoice@layer:team-finance@1.2.0", version.Reference{ID: "finance/ap/pay-invoice", Layer: "team-finance", Pin: "1.2.0"}},
		{"finance/ap/pay-invoice@layer:acme.legal@1.x", version.Reference{ID: "finance/ap/pay-invoice", Layer: "acme.legal", Pin: "1.x"}},
		{"x@layer:team_finance@sha256:9f", version.Reference{ID: "x", Layer: "team_finance", Pin: "sha256:9f"}},
		{"x@Layer:y", version.Reference{ID: "x", Pin: "Layer:y"}},
	}
	for _, c := range ok {
		got, err := version.ParseReference(c.in)
		if err != nil || got != c.ref {
			t.Errorf("ParseReference(%q) = %+v, %v; want %+v", c.in, got, err, c.ref)
			continue
		}
		if c.ref.Pin != "Layer:y" && got.String() != c.in {
			t.Errorf("String() = %q, want %q", got.String(), c.in)
		}
	}
	for _, in := range []string{"", "@1.0.0", "x@", "x@@1", "x@1.0.0@2.0.0", "x@1.0.0@layer:a", "x@layer:a@layer:b", "x@layer:", "x@layer:a%2d", "x@layer:team%20finance", "x@layer:Team", "x@layer:a~b", "x@layer:overlay", "x@layer:Team-Finance@1.0.0"} {
		if _, err := version.ParseReference(in); !errors.Is(err, version.ErrInvalidReference) {
			t.Errorf("ParseReference(%q) err = %v, want ErrInvalidReference", in, err)
		}
	}
	if got := (version.Reference{ID: "x"}).String(); got != "x" {
		t.Errorf("String of a bare reference = %q", got)
	}
}

// layerRefVectors is the vector file the web UI's parser is tested against
// as well (web/ui/src/layerref.test.ts), so both sides give the same answers.
type layerRefVectors struct {
	Valid  []string `json:"valid"`
	Refuse []string `json:"refuse"`
}

// Spec: §4.2 (Layer-qualified references), §4.6 (Layer IDs) — the shared
// vectors: each valid layer-ref parses to itself, and each value that breaks
// the layer ID rule is refused.
func TestLayerRefVectors(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "layer_ref_vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v layerRefVectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Valid) == 0 || len(v.Refuse) == 0 {
		t.Fatalf("vector file holds an empty list: %+v", v)
	}
	for _, ref := range v.Valid {
		if got, err := version.ParseLayerRef(ref); err != nil || got != ref {
			t.Errorf("ParseLayerRef(%q) = %q, %v; want it unchanged", ref, got, err)
		}
		if got := version.EncodeLayerRef(ref); got != ref {
			t.Errorf("EncodeLayerRef(%q) = %q; a valid ID is its own key", ref, got)
		}
	}
	for _, ref := range v.Refuse {
		if _, err := version.ParseLayerRef(ref); !errors.Is(err, version.ErrInvalidLayerRef) {
			t.Errorf("ParseLayerRef(%q) err = %v, want ErrInvalidLayerRef", ref, err)
		}
	}
}
