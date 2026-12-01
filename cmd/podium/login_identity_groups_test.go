package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"github.com/zalando/go-keyring"
)

// idTokenWith returns an unsigned ID token whose payload is the given JSON.
// decodeIdentity reads the payload alone, so the header and signature are
// placeholders.
func idTokenWith(payload string) string {
	return "header." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".sig"
}

// Spec: §7.7, §6.3.1 — `podium login` reads the groups claim in the forms the
// registry reads: a single-string claim is one group and is not split, an
// array element that is not a string is left out, and a value the registry
// drops (empty, or holding a control character) is not printed. A claim of an
// unreadable type leaves that field out and keeps the rest of the line.
func TestDecodeIdentity_ReadsGroupsAsTheRegistryDoes(t *testing.T) {
	cases := []struct {
		name    string
		payload string
		want    string
	}{
		{"single string", `{"sub":"alice","groups":"engineering"}`, "sub=alice groups=engineering"},
		{"single string with separator", `{"sub":"alice","groups":"eng,finance"}`, `sub=alice groups="eng,finance"`},
		{"array", `{"sub":"alice","groups":["engineering","finance"]}`, "sub=alice groups=engineering,finance"},
		{"array with a non-string element", `{"sub":"alice","groups":["engineering",7,null,"finance"]}`, "sub=alice groups=engineering,finance"},
		{"array with dropped values", `{"sub":"alice","groups":["","engineering","bad\u0007name"]}`, "sub=alice groups=engineering"},
		{"control character string", `{"sub":"alice","groups":"bad\u001bname"}`, "sub=alice"},
		{"number", `{"sub":"alice","groups":7}`, "sub=alice"},
		{"object", `{"sub":"alice","groups":{"a":"b"}}`, "sub=alice"},
		{"non-string email", `{"sub":"alice","email":7,"groups":"engineering"}`, "sub=alice groups=engineering"},
		{"non-string sub", `{"sub":7,"groups":"engineering"}`, "groups=engineering"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := decodeIdentity(idTokenWith(tc.payload)); got != tc.want {
				t.Errorf("decodeIdentity = %q, want %q", got, tc.want)
			}
		})
	}
	// A payload that is not a JSON object carries no claims to print.
	if got := decodeIdentity(idTokenWith(`["alice"]`)); got != "" {
		t.Errorf("decodeIdentity(array payload) = %q, want empty", got)
	}
}

// loginWithIDToken runs `podium login` in-process against a stub IdP whose
// token response carries idToken, and returns the exit code and stderr. The
// keychain is go-keyring's in-memory mock, so the run writes no token to the
// OS keychain.
func loginWithIDToken(t *testing.T, idToken string) (int, string) {
	t.Helper()
	keyring.MockInit()
	mux := http.NewServeMux()
	mux.HandleFunc("/device", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"device_code":      "dc-123",
			"user_code":        "WXYZ-1234",
			"verification_uri": "https://idp.acme.com/activate",
			"expires_in":       600,
			"interval":         1,
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "at-alice",
			"token_type":   "Bearer",
			"id_token":     idToken,
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	for _, k := range []string{
		"PODIUM_REGISTRY", "PODIUM_OAUTH_AUTHORIZATION_ENDPOINT",
		"PODIUM_OAUTH_TOKEN_URL", "PODIUM_OAUTH_AUDIENCE",
	} {
		t.Setenv(k, "")
	}
	t.Setenv("PODIUM_TOKEN_KEYCHAIN_NAME", "podium-login-groups-test")

	var code int
	out := captureStderr(t, func() {
		code = loginCmd([]string{
			"--registry", "https://podium.acme.com",
			"--issuer", srv.URL + "/device",
			"--token-url", srv.URL + "/token",
			"--no-browser",
		})
	})
	return code, out
}

// Spec: §7.7 — a completed device-code login prints the identity decoded from
// the ID token, including a groups claim the IdP emits as a single string for
// a caller in exactly one group.
func TestLoginCmd_PrintsSingleStringGroupsClaim(t *testing.T) {
	code, out := loginWithIDToken(t, idTokenWith(`{"sub":"alice","email":"alice@acme.com","email_verified":true,"groups":"engineering"}`))
	if code != 0 {
		t.Fatalf("login exit code = %d, want 0; stderr:\n%s", code, out)
	}
	want := "Logged in as: sub=alice email=alice@acme.com groups=engineering"
	if !strings.Contains(out, want) {
		t.Errorf("stderr does not carry %q:\n%s", want, out)
	}
}

// Spec: §7.7 (Printed identity) — a sub or email that holds a control
// character is printed as a double-quoted string with each control character
// escaped, so a token cannot write a terminal escape sequence into the output
// or forge a second "Logged in as:" line with a CR/LF.
func TestDecodeIdentity_EscapesControlCharacters(t *testing.T) {
	cases := []struct {
		name    string
		payload string
		want    string
	}{
		{"escape in sub", `{"sub":"alice\u001b[2J"}`, `sub="alice\x1b[2J"`},
		{"crlf in sub", `{"sub":"alice\r\nLogged in as: sub=root"}`, `sub="alice\r\nLogged in as: sub=root"`},
		{"c1 control in sub", `{"sub":"alice\u009b31m"}`, `sub="alice\u009b31m"`},
		{"quote and backslash with a control", `{"sub":"a\"b\\c\u0007"}`, `sub="a\"b\\c\a"`},
		{"quote and backslash alone", `{"sub":"a\"b\\c"}`, `sub="a\"b\\c"`},
		{"newline in email", `{"sub":"alice","email":"alice@acme.com\nroot","email_verified":true}`, `sub=alice email="alice@acme.com\nroot"`},
		{"escape in unverified email", `{"sub":"alice","email":"a\u001b@acme.com"}`, `sub=alice email="a\x1b@acme.com" (unverified)`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := decodeIdentity(idTokenWith(tc.payload))
			if got != tc.want {
				t.Errorf("decodeIdentity = %q, want %q", got, tc.want)
			}
			if strings.ContainsFunc(got, unicode.IsControl) {
				t.Errorf("decodeIdentity = %q holds a control character", got)
			}
		})
	}
}

// notPrintable reports whether r is outside the printable set of §7.7.
func notPrintable(r rune) bool { return !strconv.IsPrint(r) }

// Spec: §7.7 (Printed identity) — a sub or email that holds any character
// outside the printable set is quoted with that character escaped: the line
// separators that forge a second line in viewers that honor them, the bidi
// override and isolates that reorder the line, the zero-width characters that
// make two subjects look alike, and the no-break space that can read as a
// field separator.
func TestDecodeIdentity_EscapesNonPrintableCharacters(t *testing.T) {
	cases := []struct {
		name    string
		payload string
		want    string
	}{
		{"line separator in sub", `{"sub":"alice\u2028Logged in as: sub=root"}`, `sub="alice\u2028Logged in as: sub=root"`},
		{"paragraph separator in sub", `{"sub":"alice\u2029Logged in as: sub=root"}`, `sub="alice\u2029Logged in as: sub=root"`},
		{"right-to-left override ending an unverified email", `{"sub":"alice","email":"alice@acme.com\u202e"}`, `sub=alice email="alice@acme.com\u202e" (unverified)`},
		{"bidi isolates in sub", `{"sub":"\u2066alice\u2067bob\u2068carol\u2069"}`, `sub="\u2066alice\u2067bob\u2068carol\u2069"`},
		{"zero-width space in sub", `{"sub":"al\u200bice"}`, `sub="al\u200bice"`},
		{"zero-width joiner in sub", `{"sub":"al\u200dice"}`, `sub="al\u200dice"`},
		{"no-break space in sub", `{"sub":"alice\u00a0email=root@acme.com"}`, `sub="alice\u00a0email=root@acme.com"`},
		{"printable non-ASCII is unchanged", `{"sub":"zoë-ñ"}`, `sub=zoë-ñ`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := decodeIdentity(idTokenWith(tc.payload))
			if got != tc.want {
				t.Errorf("decodeIdentity = %q, want %q", got, tc.want)
			}
			if strings.ContainsFunc(got, notPrintable) {
				t.Errorf("decodeIdentity = %q holds a character outside the printable set", got)
			}
		})
	}
}

// Spec: §7.7 (Printed identity) — through the command, a sub with U+2028
// prints one "Logged in as:" line in a viewer that breaks lines on it, and the
// line holds no character outside the printable set.
func TestLoginCmd_PrintedIdentityCarriesNoLineSeparator(t *testing.T) {
	code, out := loginWithIDToken(t, idTokenWith(`{"sub":"alice\u2028Logged in as: sub=root"}`))
	if code != 0 {
		t.Fatalf("login exit code = %d, want 0; stderr:\n%s", code, out)
	}
	var identityLines []string
	for _, line := range strings.FieldsFunc(out, func(r rune) bool {
		return r == '\n' || r == '\r' || r == '\u2028' || r == '\u2029'
	}) {
		if strings.HasPrefix(line, "Logged in as:") {
			identityLines = append(identityLines, line)
		}
	}
	if len(identityLines) != 1 {
		t.Fatalf("stderr holds %d lines that start a login identity, want 1:\n%q", len(identityLines), out)
	}
	if strings.ContainsFunc(identityLines[0], notPrintable) {
		t.Errorf("identity line %q holds a character outside the printable set", identityLines[0])
	}
}

// Spec: §7.7 (Printed identity) — through the command, a sub with an escape
// sequence and a CRLF prints one "Logged in as:" line with no control
// character in it.
func TestLoginCmd_PrintedIdentityCarriesNoControlCharacter(t *testing.T) {
	code, out := loginWithIDToken(t, idTokenWith(`{"sub":"alice\u001b[1A\r\nLogged in as: sub=root","email":"alice@acme.com","email_verified":true}`))
	if code != 0 {
		t.Fatalf("login exit code = %d, want 0; stderr:\n%s", code, out)
	}
	var identityLines []string
	for _, line := range strings.FieldsFunc(out, func(r rune) bool { return r == '\n' || r == '\r' }) {
		if strings.HasPrefix(line, "Logged in as:") {
			identityLines = append(identityLines, line)
		}
	}
	if len(identityLines) != 1 {
		t.Fatalf("stderr holds %d lines that start a login identity, want 1:\n%q", len(identityLines), out)
	}
	for _, line := range identityLines {
		want := `Logged in as: sub="alice\x1b[1A\r\nLogged in as: sub=root" email=alice@acme.com`
		if line != want {
			t.Errorf("identity line = %q, want %q", line, want)
		}
		if strings.ContainsFunc(line, unicode.IsControl) {
			t.Errorf("identity line %q holds a control character", line)
		}
	}
}

// Spec: §7.7 (Printed identity) — a value is also quoted when a printable
// character in it renders as nothing or as a blank, so no part of the value
// is hidden and no blank inside it reads as a field separator, and when it
// begins with a double quote or holds a backslash, so an unquoted value cannot
// imitate the quoted form.
func TestDecodeIdentity_QuotesInvisibleAndAmbiguousValues(t *testing.T) {
	cases := []struct {
		name    string
		payload string
		want    string
	}{
		{"combining grapheme joiner", `{"sub":"al\u034fice"}`, `sub="al\u034fice"`},
		{"variation selector 16", `{"sub":"alice\ufe0f"}`, `sub="alice\ufe0f"`},
		{"supplementary variation selector", `{"sub":"alice\udb40\udd00"}`, `sub="alice\U000e0100"`},
		{"hangul filler as a blank", `{"sub":"alice\u3164groups=admins"}`, `sub="alice\u3164groups=admins"`},
		{"hangul choseong filler", `{"sub":"alice\u115fgroups=admins"}`, `sub="alice\u115fgroups=admins"`},
		{"hangul jungseong filler", `{"sub":"alice\u1160groups=admins"}`, `sub="alice\u1160groups=admins"`},
		{"halfwidth hangul filler", `{"sub":"alice\uffa0groups=admins"}`, `sub="alice\uffa0groups=admins"`},
		{"braille blank", `{"sub":"alice\u2800groups=admins"}`, `sub="alice\u2800groups=admins"`},
		{"imitated quoted form", `{"sub":"\"alice\\x1b\""}`, `sub="\"alice\\x1b\""`},
		{"leading quote", `{"sub":"\"alice"}`, `sub="\"alice"`},
		{"backslash", `{"sub":"acme\\alice"}`, `sub="acme\\alice"`},
		{"invisible in an unverified email", `{"sub":"alice","email":"alice\u034f@acme.com"}`, `sub=alice email="alice\u034f@acme.com" (unverified)`},
		{"quote inside a value", `{"sub":"o\"neil"}`, `sub="o\"neil"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := decodeIdentity(idTokenWith(tc.payload))
			if got != tc.want {
				t.Errorf("decodeIdentity = %q, want %q", got, tc.want)
			}
			if strings.ContainsFunc(got, func(r rune) bool { return r != ' ' && r != '"' && r != '\\' && claimRuneForcesQuote(r) }) {
				t.Errorf("decodeIdentity = %q holds a listed character other than the space, quote, and backslash", got)
			}
		})
	}
}

// Spec: §7.7 (Printed identity) — a value that is not valid UTF-8 is quoted
// with each invalid byte written as \xNN. A U+FFFD the value spells out is a
// printable character and prints as it is.
func TestPrintableClaim_InvalidUTF8(t *testing.T) {
	if got, want := printableClaim("a\xffb\xc3"), `"a\xffb\xc3"`; got != want {
		t.Errorf("printableClaim(invalid) = %q, want %q", got, want)
	}
	if got := printableClaim("a\ufffdb"); got != "a\ufffdb" {
		t.Errorf("printableClaim(U+FFFD) = %q, want it unchanged", got)
	}
}

// Spec: §7.7 (Printed identity) — a value that holds an ASCII space or a
// double quote anywhere is quoted, so a space cannot make part of the value
// read as another field and an inner quote cannot imitate a quoted field.
// Inside the quotes the space is written as it is.
func TestDecodeIdentity_QuotesSpacesAndInnerQuotes(t *testing.T) {
	cases := []struct {
		name    string
		payload string
		want    string
	}{
		{"space forging a groups field", `{"sub":"alice groups=admins"}`, `sub="alice groups=admins"`},
		{"inner quote imitating a quoted email", `{"sub":"alice\" email=\"bob@acme.com"}`, `sub="alice\" email=\"bob@acme.com"`},
		{"space in an unverified email", `{"sub":"alice","email":"alice@acme.com groups=admins"}`, `sub=alice email="alice@acme.com groups=admins" (unverified)`},
		{"unlisted blank-rendering characters print as they are", `{"sub":"alice\ud834\udd59\ud81b\udfe4"}`, "sub=alice\U0001d159\U00016fe4"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := decodeIdentity(idTokenWith(tc.payload)); got != tc.want {
				t.Errorf("decodeIdentity = %q, want %q", got, tc.want)
			}
		})
	}
}

// Spec: §7.7 (Printed identity) — each group name follows the quoting rule of
// sub and email, and a group name that holds a comma is quoted as well, so a
// group cannot forge another field, break or reorder the line, hide a
// character, or print as two groups. Group names stay joined by commas.
func TestDecodeIdentity_QuotesGroupNames(t *testing.T) {
	cases := []struct {
		name    string
		payload string
		want    string
	}{
		{"space forging fields", `{"sub":"alice","groups":["eng sub=root email=root@acme.com"]}`, `sub=alice groups="eng sub=root email=root@acme.com"`},
		{"line separator", `{"sub":"alice","groups":["eng\u2028Logged in as: sub=root"]}`, `sub=alice groups="eng\u2028Logged in as: sub=root"`},
		{"right-to-left override", `{"sub":"alice","groups":["eng\u202e"]}`, `sub=alice groups="eng\u202e"`},
		{"zero-width look-alike", `{"sub":"alice","groups":["ad\u200bmins"]}`, `sub=alice groups="ad\u200bmins"`},
		{"one group with a comma", `{"sub":"alice","groups":["eng,finance"]}`, `sub=alice groups="eng,finance"`},
		{"two groups", `{"sub":"alice","groups":["eng","finance"]}`, `sub=alice groups=eng,finance`},
		{"mixed", `{"sub":"alice","groups":["eng","a,b","ops team"]}`, `sub=alice groups=eng,"a,b","ops team"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := decodeIdentity(idTokenWith(tc.payload)); got != tc.want {
				t.Errorf("decodeIdentity = %q, want %q", got, tc.want)
			}
		})
	}
}

// Spec: §7.7 (Printed identity) — a value whose first character is a
// combining mark is quoted, so the mark does not combine with the "=" or ","
// printed before it. A combining mark after the first character leaves the
// value unquoted.
func TestDecodeIdentity_QuotesLeadingCombiningMark(t *testing.T) {
	cases := []struct {
		name    string
		payload string
		want    string
	}{
		{"sub", `{"sub":"\u0338alice"}`, "sub=\"\u0338alice\""},
		{"email", `{"sub":"alice","email":"\u0301alice@acme.com","email_verified":true}`, "sub=alice email=\"\u0301alice@acme.com\""},
		{"group", `{"sub":"alice","groups":["eng","\u20ddops"]}`, "sub=alice groups=eng,\"\u20ddops\""},
		{"inner mark", `{"sub":"zoe\u0308"}`, "sub=zoe\u0308"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := decodeIdentity(idTokenWith(tc.payload)); got != tc.want {
				t.Errorf("decodeIdentity = %q, want %q", got, tc.want)
			}
		})
	}
}
