package version_test

import (
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/version"
)

// Spec: §4.7.6, §13.12 (Evaluation) — under cnsa2 a sha256: content pin is
// refused unless content-pin has an entry; a sha384: pin, a version pin, and
// a value that is no pin are not refused.
func TestContentPinRefusal(t *testing.T) {
	t.Parallel()
	def, _ := cryptoprofile.Parse("default", true, "")
	strict, _ := cryptoprofile.Parse("cnsa2", true, "")
	excepted, _ := cryptoprofile.Parse("cnsa2", true, "content-pin")
	sha256Pin := "sha256:" + strings.Repeat("a", 64)
	sha384Pin := "sha384:" + strings.Repeat("b", 96)
	cases := []struct {
		name   string
		pin    string
		s      cryptoprofile.Settings
		refuse bool
	}{
		{"sha256 under default", sha256Pin, def, false},
		{"sha256 under cnsa2", sha256Pin, strict, true},
		{"sha256 with content-pin", sha256Pin, excepted, false},
		{"sha384 under cnsa2", sha384Pin, strict, false},
		{"version under cnsa2", "1.2.3", strict, false},
		{"latest under cnsa2", "", strict, false},
		{"no pin under cnsa2", "sha256:zz", strict, false},
	}
	for _, tc := range cases {
		err := version.ContentPinRefusalOf(tc.pin, tc.s)
		if !tc.refuse {
			if err != nil {
				t.Errorf("%s: %v", tc.name, err)
			}
			continue
		}
		surface, ok := cryptoprofile.UseSurface(err)
		if !ok || surface != cryptoprofile.ContentPin || !strings.HasPrefix(err.Error(), cryptoprofile.CodeMaterializeViolation+": ") || !strings.Contains(err.Error(), sha256Pin) {
			t.Errorf("%s: err = %v, want a content-pin refusal naming the pin", tc.name, err)
		}
	}
}
