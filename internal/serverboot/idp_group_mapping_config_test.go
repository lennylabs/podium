package serverboot

// Coverage for the §6.3.1 / §13.12 group-mapping setting at the configuration
// level: LoadConfig records why a non-empty PODIUM_IDP_GROUP_MAPPING did not
// resolve to a table, and (*Config).validate reports it as
// config.invalid_idp_group_mapping.

import (
	"strings"
	"testing"
)

// gmConfig loads the configuration from the environment alone with the
// storage backends validate requires already selected. set distinguishes an
// unset variable from one set to the empty string, which os.Getenv cannot.
func gmConfig(t *testing.T, spec string, set bool) *Config {
	t.Helper()
	noConfigFile(t)
	setEnvForTest(t, "PODIUM_IDP_GROUP_MAPPING", spec, set)
	c := LoadConfig()
	c.bind = "127.0.0.1:8080"
	c.storeType = "sqlite"
	c.objectStore = "filesystem"
	return c
}

// settingValue returns the value and source columns `podium config show`
// renders for the named row.
func settingValue(t *testing.T, c *Config, name string) (string, string) {
	t.Helper()
	for _, s := range c.Settings() {
		if s.Name == name {
			return s.Value, s.Source
		}
	}
	t.Fatalf("Settings() has no %q row", name)
	return "", ""
}

// Spec: §6.3.1 / §13.12 — PODIUM_IDP_GROUP_MAPPING_STRICT makes the loaded
// table drop unmapped claim values, and `config show` reports it. A strict
// setting with no table fails startup with config.invalid_idp_group_mapping,
// and a malformed table keeps its own refusal message.
// Matrix: §6.10 (config.invalid_idp_group_mapping)
func TestConfig_IdpGroupMappingStrict(t *testing.T) {
	t.Run("strict with a table", func(t *testing.T) {
		t.Setenv("PODIUM_IDP_GROUP_MAPPING_STRICT", "true")
		c := gmConfig(t, "00g1financeOID=finance", true)
		if err := c.validate(); err != nil {
			t.Fatalf("validate() = %v, want nil", err)
		}
		if !c.idpGroupMapping.Strict() {
			t.Fatalf("idpGroupMapping is not strict")
		}
		if got := c.idpGroupMapping.Map([]string{"finance"}); got != nil {
			t.Errorf("Map([finance]) = %v, want the unmapped value dropped", got)
		}
		if value, source := settingValue(t, c, "idp_group_mapping_strict"); value != "true" || source != "PODIUM_IDP_GROUP_MAPPING_STRICT" {
			t.Errorf("idp_group_mapping_strict row = (%q, %q)", value, source)
		}
	})
	t.Run("strict without a table", func(t *testing.T) {
		t.Setenv("PODIUM_IDP_GROUP_MAPPING_STRICT", "true")
		c := gmConfig(t, "", false)
		err := c.validate()
		if err == nil || !strings.Contains(err.Error(), "config.invalid_idp_group_mapping") ||
			!strings.Contains(err.Error(), "PODIUM_IDP_GROUP_MAPPING_STRICT") {
			t.Fatalf("validate() = %v, want config.invalid_idp_group_mapping naming the strict setting", err)
		}
	})
	t.Run("strict with a malformed table", func(t *testing.T) {
		t.Setenv("PODIUM_IDP_GROUP_MAPPING_STRICT", "true")
		c := gmConfig(t, "00g1financeOID", true)
		err := c.validate()
		if err == nil || !strings.Contains(err.Error(), `"00g1financeOID"`) {
			t.Fatalf("validate() = %v, want the malformed-entry refusal", err)
		}
	})
	t.Run("unset", func(t *testing.T) {
		c := gmConfig(t, "00g1financeOID=finance", true)
		if c.idpGroupMapping.Strict() {
			t.Fatalf("idpGroupMapping is strict without the setting")
		}
		if value, source := settingValue(t, c, "idp_group_mapping_strict"); value != "false" || source != "default" {
			t.Errorf("idp_group_mapping_strict row = (%q, %q), want (false, default)", value, source)
		}
	})
}

// Spec: §13.12 — PODIUM_IDP_GROUP_MAPPING_STRICT accepts the true spellings
// true, 1, yes, and on and the false spellings false, 0, no, and off, in any
// letter case and with surrounding white space. Any other value fails startup
// with config.invalid_idp_group_mapping naming the value, rather than leaving
// strict mode off.
// Matrix: §6.10 (config.invalid_idp_group_mapping)
func TestConfig_IdpGroupMappingStrictValues(t *testing.T) {
	for _, tc := range []struct {
		value  string
		strict bool
	}{
		{"true", true}, {" ON ", true}, {"Yes", true}, {"1", true},
		{"false", false}, {"OFF", false}, {"no", false}, {"0", false}, {"", false},
	} {
		t.Run("accepted "+tc.value, func(t *testing.T) {
			t.Setenv("PODIUM_IDP_GROUP_MAPPING_STRICT", tc.value)
			c := gmConfig(t, "00g1financeOID=finance", true)
			if err := c.validate(); err != nil {
				t.Fatalf("validate() = %v, want nil", err)
			}
			if got := c.idpGroupMapping.Strict(); got != tc.strict {
				t.Errorf("Strict() = %v, want %v", got, tc.strict)
			}
		})
	}
	for _, v := range []string{"enabled", "strict", "ture", "2"} {
		t.Run("refused "+v, func(t *testing.T) {
			t.Setenv("PODIUM_IDP_GROUP_MAPPING_STRICT", v)
			c := gmConfig(t, "00g1financeOID=finance", true)
			err := c.validate()
			if err == nil || !strings.Contains(err.Error(), "config.invalid_idp_group_mapping") || !strings.Contains(err.Error(), `"`+v+`"`) {
				t.Fatalf("validate() = %v, want config.invalid_idp_group_mapping naming %q", err, v)
			}
		})
	}
}

// Spec: §13.12 — `podium config show --server` prints a refusal of the
// group-mapping settings as a warning: SettingErrors reports the same
// config.invalid_idp_group_mapping refusal validate returns, for a strict
// setting with no table, for an unrecognized strict value, and for a
// malformed table, and nothing for settings that resolve.
func TestConfig_IdpGroupMappingSettingErrors(t *testing.T) {
	for _, tc := range []struct {
		name, strict, table string
		setTable            bool
		want                string
	}{
		{"strict without a table", "true", "", false, "PODIUM_IDP_GROUP_MAPPING_STRICT is set"},
		{"unrecognized strict value", "enabled", "a=b", true, `"enabled"`},
		{"malformed table", "", "finance", true, `"finance"`},
		{"resolved", "true", "a=b", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PODIUM_IDP_GROUP_MAPPING_STRICT", tc.strict)
			c := gmConfig(t, tc.table, tc.setTable)
			var found []string
			for _, err := range c.SettingErrors() {
				if strings.Contains(err.Error(), "config.invalid_idp_group_mapping") {
					found = append(found, err.Error())
				}
			}
			if tc.want == "" {
				if len(found) != 0 {
					t.Fatalf("SettingErrors() = %q, want no group-mapping refusal", found)
				}
				return
			}
			if len(found) != 1 || !strings.Contains(found[0], tc.want) {
				t.Fatalf("SettingErrors() group-mapping refusals = %q, want one naming %s", found, tc.want)
			}
			if err := c.validate(); err == nil || err.Error() != found[0] {
				t.Errorf("validate() = %v, want the refusal SettingErrors reports", err)
			}
		})
	}
}

// Spec: §6.3.1 / §13.12 — a non-empty PODIUM_IDP_GROUP_MAPPING that carries a
// malformed entry, or that resolves to no claim=group entry at all, fails
// startup with config.invalid_idp_group_mapping, and the message names the
// setting the operator has to correct. An unset or empty variable is the
// legitimate no-mapping state. The whitespace-only value is the boundary the
// parse-site guard is written on: the guard tests the raw value, so a
// whitespace-only setting reaches the parser, resolves to an empty table, and
// is refused alongside the separators-only one, which is the same operator
// mistake.
// Matrix: §6.10 (config.invalid_idp_group_mapping)
func TestConfig_IdpGroupMapping(t *testing.T) {
	cases := []struct {
		name string
		// spec is the PODIUM_IDP_GROUP_MAPPING value, set only when
		// setEnv is true.
		spec   string
		setEnv bool
		// wantErrText is the fragment the refusal message carries
		// beside the error code; empty means the setting is accepted.
		wantErrText   string
		wantEntries   int
		wantNilTable  bool
		wantRowValue  string
		wantRowSource string
	}{
		{
			name:        "malformed entry with no separator",
			spec:        "00g1financeOID",
			setEnv:      true,
			wantErrText: `"00g1financeOID"`,
		},
		{
			name:        "malformed entry with no claim",
			spec:        "=finance",
			setEnv:      true,
			wantErrText: `"=finance"`,
		},
		{
			name:        "malformed entry with no group",
			spec:        "okta=",
			setEnv:      true,
			wantErrText: `"okta="`,
		},
		{
			name:        "separator only",
			spec:        ",",
			setEnv:      true,
			wantErrText: `","`,
		},
		{
			name:        "separators and whitespace only",
			spec:        " , ",
			setEnv:      true,
			wantErrText: `" , "`,
		},
		{
			name:        "whitespace only",
			spec:        "   ",
			setEnv:      true,
			wantErrText: `"   "`,
		},
		{
			// One typo discards every well-formed entry beside it, so
			// the refusal has to leave no partial table behind.
			name:         "one malformed entry beside a well-formed one",
			spec:         "00g1financeOID=finance,platformOID",
			setEnv:       true,
			wantErrText:  `"platformOID"`,
			wantNilTable: true,
		},
		{
			name:          "well-formed table",
			spec:          "00g1financeOID=finance, 00g2platformOID = platform ",
			setEnv:        true,
			wantEntries:   2,
			wantRowValue:  "2 mappings",
			wantRowSource: "PODIUM_IDP_GROUP_MAPPING",
		},
		{
			name:          "empty value",
			spec:          "",
			setEnv:        true,
			wantNilTable:  true,
			wantRowSource: "default",
		},
		{
			name:          "unset",
			wantNilTable:  true,
			wantRowSource: "default",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := gmConfig(t, tc.spec, tc.setEnv)
			err := c.validate()
			switch {
			case tc.wantErrText == "" && err != nil:
				t.Fatalf("validate() = %v, want nil", err)
			case tc.wantErrText != "":
				if err == nil || !strings.Contains(err.Error(), "config.invalid_idp_group_mapping") {
					t.Fatalf("validate() = %v, want config.invalid_idp_group_mapping", err)
				}
				if !strings.Contains(err.Error(), tc.wantErrText) {
					t.Errorf("validate() = %v, want the message to name %s", err, tc.wantErrText)
				}
			}
			if tc.wantNilTable && c.idpGroupMapping != nil {
				t.Errorf("idpGroupMapping = %v, want no table", c.idpGroupMapping)
			}
			if got := c.idpGroupMapping.Len(); got != tc.wantEntries {
				t.Errorf("idpGroupMapping.Len() = %d, want %d", got, tc.wantEntries)
			}
			if tc.wantRowSource == "" {
				return
			}
			value, source := settingValue(t, c, "idp_group_mapping")
			if value != tc.wantRowValue || source != tc.wantRowSource {
				t.Errorf("idp_group_mapping row = (%q, %q), want (%q, %q)", value, source, tc.wantRowValue, tc.wantRowSource)
			}
		})
	}
}
