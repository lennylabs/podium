package version_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"unicode/utf8"

	"github.com/lennylabs/podium/pkg/version"
)

// Spec: §4.2 (Layer-qualified references) — the canonical encoding writes
// each unreserved byte as itself and every other byte as % and two
// uppercase hexadecimal digits, and decoding reverses it.
func TestEncodeLayerRef(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"team-finance":   "team-finance",
		"team finance":   "team%20finance",
		"acme/legal":     "acme%2Flegal",
		"A.b_c~9":        "A.b_c~9",
		"café":           "caf%C3%A9",
		"x@y":            "x%40y",
		"nul\x00byte":    "nul%00byte",
		"":               "",
		"100%":           "100%25",
		"layer:inner@ok": "layer%3Ainner%40ok",
	} {
		got := version.EncodeLayerRef(raw)
		if got != want {
			t.Errorf("EncodeLayerRef(%q) = %q, want %q", raw, got, want)
		}
		if raw == "" {
			continue
		}
		back, err := version.DecodeLayerRef(got)
		if err != nil || back != raw {
			t.Errorf("DecodeLayerRef(%q) = %q, %v; want %q", got, back, err, raw)
		}
	}
}

// Spec: §4.2 (Layer-qualified references) — a parser refuses every form
// other than the canonical one.
func TestDecodeLayerRef_RefusesNonCanonical(t *testing.T) {
	t.Parallel()
	for _, ref := range []string{"", "team%2ffinance", "team%2", "team%", "%2D", "team%20%7e", "a b", "a@b", "a/b", "%G0"} {
		if _, err := version.DecodeLayerRef(ref); !errors.Is(err, version.ErrInvalidLayerRef) {
			t.Errorf("DecodeLayerRef(%q) err = %v, want ErrInvalidLayerRef", ref, err)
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
		{"finance/ap/pay-invoice@layer:team%20finance@1.x", version.Reference{ID: "finance/ap/pay-invoice", Layer: "team finance", Pin: "1.x"}},
		{"x@layer:acme%2Flegal@sha256:9f", version.Reference{ID: "x", Layer: "acme/legal", Pin: "sha256:9f"}},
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
	for _, in := range []string{"", "@1.0.0", "x@", "x@@1", "x@1.0.0@2.0.0", "x@1.0.0@layer:a", "x@layer:a@layer:b", "x@layer:", "x@layer:a%2d"} {
		if _, err := version.ParseReference(in); !errors.Is(err, version.ErrInvalidReference) {
			t.Errorf("ParseReference(%q) err = %v, want ErrInvalidReference", in, err)
		}
	}
	if got := (version.Reference{ID: "x"}).String(); got != "x" {
		t.Errorf("String of a bare reference = %q", got)
	}
}

// layerRefVectors is the vector file the web UI's encoding is tested against
// as well (web/ui/src/layerref.test.ts), so both sides give the same answers.
type layerRefVectors struct {
	Encode []struct {
		Raw string `json:"raw"`
		Ref string `json:"ref"`
	} `json:"encode"`
	Refuse  []string `json:"refuse"`
	NotText []string `json:"not_text"`
}

// Spec: §4.2 (Layer-qualified references) — the shared vectors: each raw
// layer ID encodes to its canonical layer-ref and decodes back, each value
// outside the canonical encoding is refused, and each canonical value whose
// bytes are not UTF-8 decodes to those bytes, which the web UI refuses.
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
	if len(v.Encode) == 0 || len(v.Refuse) == 0 || len(v.NotText) == 0 {
		t.Fatalf("vector file holds an empty list: %+v", v)
	}
	for _, c := range v.Encode {
		if got := version.EncodeLayerRef(c.Raw); got != c.Ref {
			t.Errorf("EncodeLayerRef(%q) = %q, want %q", c.Raw, got, c.Ref)
		}
		if c.Raw == "" {
			continue
		}
		if back, err := version.DecodeLayerRef(c.Ref); err != nil || back != c.Raw {
			t.Errorf("DecodeLayerRef(%q) = %q, %v; want %q", c.Ref, back, err, c.Raw)
		}
	}
	for _, ref := range v.Refuse {
		if _, err := version.DecodeLayerRef(ref); !errors.Is(err, version.ErrInvalidLayerRef) {
			t.Errorf("DecodeLayerRef(%q) err = %v, want ErrInvalidLayerRef", ref, err)
		}
	}
	for _, ref := range v.NotText {
		got, err := version.DecodeLayerRef(ref)
		if err != nil || utf8.ValidString(got) || version.EncodeLayerRef(got) != ref {
			t.Errorf("DecodeLayerRef(%q) = %q, %v; want bytes that are not UTF-8 and encode back", ref, got, err)
		}
	}
}
