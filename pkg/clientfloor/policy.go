// Package clientfloor implements the §7.2.3 client version floor: the
// built-in and operator minimum versions of Podium's own clients, the
// registry middleware that refuses a client release below the effective
// minimum, and the client-side rendering of the refusal.
//
// The floor reads the self-reported §7.2.2 X-Podium-Client value. It is an
// upgrade notice: it decides nothing about who the caller is or what the
// caller may see.
package clientfloor

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/version"
)

// Code is the §6.10 error code of a refusal.
//
// Spec: §6.10, §7.2.3
const Code = "registry.client_version_unsupported"

// DefaultMessage is the §7.2.3 default refusal sentence, used when no
// operator message is set.
//
// Spec: §7.2.3
const DefaultMessage = "Podium client version {version} is no longer supported by this registry; update to version {minimum} or later."

// MaxMessageCodePoints is the §7.2.3 bound on an operator message.
//
// Spec: §7.2.3
const MaxMessageCodePoints = 512

// ClientNames are the client names the floor covers, the names Podium's own
// clients send (§7.2.2).
//
// Spec: §7.2.3
var ClientNames = []string{audit.ClientNameCLI, audit.ClientNameMCP, audit.ClientNameSDK}

// Errors a configuration check returns. Each is wrapped with the offending
// value, and serverboot prefixes the setting that carried it.
var (
	// ErrUnknownClient is a client name outside ClientNames.
	ErrUnknownClient = errors.New("unknown client name")
	// ErrBelowBuiltin is an operator minimum lower than the built-in one.
	ErrBelowBuiltin = errors.New("operator minimum is lower than the built-in minimum")
	// ErrInvalidMessage is an operator message that breaks a §7.2.3 rule.
	ErrInvalidMessage = errors.New("invalid client upgrade message")
)

// minimum is one effective minimum, kept both as written, for the message
// and the details, and parsed, for the comparison.
type minimum struct {
	text   string
	parsed version.Semver
}

// Policy is the resolved floor: the effective minimum of each client name
// that has one, and the message template. The zero value refuses nothing.
type Policy struct {
	minimums map[string]minimum
	message  string
}

// NewPolicy resolves the effective minimums from builtin and operator, each
// keyed by client name with an empty or missing value for an absent
// minimum, and binds message, which is the operator message or empty for the
// default. An operator minimum lower than the built-in minimum of its name
// is refused rather than ignored, because ignoring it would hide a
// misconfiguration. The effective minimum is the higher of the two.
//
// Spec: §7.2.3, §13.12
func NewPolicy(builtin, operator map[string]string, message string) (*Policy, error) {
	if err := ValidateMessage(message); err != nil {
		return nil, err
	}
	p := &Policy{minimums: map[string]minimum{}, message: message}
	for _, name := range ClientNames {
		b, err := parseMinimum(name, builtin[name])
		if err != nil {
			return nil, fmt.Errorf("built-in minimum: %w", err)
		}
		o, err := parseMinimum(name, operator[name])
		if err != nil {
			return nil, err
		}
		switch {
		case b == nil && o == nil:
			continue
		case o == nil:
			p.minimums[name] = *b
		case b == nil:
			p.minimums[name] = *o
		case version.ComparePrecedence(o.parsed, b.parsed) < 0:
			return nil, fmt.Errorf("%w: client %s, operator minimum %s, built-in minimum %s", ErrBelowBuiltin, name, o.text, b.text)
		default:
			p.minimums[name] = *o
		}
	}
	names := make([]string, 0, len(operator))
	for name := range operator {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if !slices.Contains(ClientNames, name) {
			return nil, fmt.Errorf("%w %q; the client names are cli, mcp, and sdk", ErrUnknownClient, name)
		}
	}
	return p, nil
}

// parseMinimum parses one minimum, returning nil for an absent one.
func parseMinimum(name, text string) (*minimum, error) {
	if text == "" {
		return nil, nil
	}
	v, err := version.ParseSemver(text)
	if err != nil {
		return nil, fmt.Errorf("client %s: %q is not a Semantic Versioning 2.0.0 version such as 0.8.0", name, text)
	}
	return &minimum{text: text, parsed: v}, nil
}

// Active reports whether any client name has an effective minimum. A policy
// that is not active refuses nothing, so the middleware is not installed.
func (p *Policy) Active() bool {
	return p != nil && len(p.minimums) > 0
}

// Minimum returns the effective minimum of name as written, or "" when the
// name has none.
func (p *Policy) Minimum(name string) string {
	if p == nil {
		return ""
	}
	return p.minimums[name].text
}

// ValidateMessage checks an operator message against the §7.2.3 rules: at
// most 512 code points of valid UTF-8 and no control character. An empty
// message is valid and selects the default. The error does not quote the
// message, which is operator text.
//
// Spec: §7.2.3, §13.12
func ValidateMessage(message string) error {
	if !utf8.ValidString(message) {
		return fmt.Errorf("%w: it is not valid UTF-8", ErrInvalidMessage)
	}
	if n := utf8.RuneCountInString(message); n > MaxMessageCodePoints {
		return fmt.Errorf("%w: it is %d code points long, and the limit is %d", ErrInvalidMessage, n, MaxMessageCodePoints)
	}
	if strings.IndexFunc(message, isControl) >= 0 {
		return fmt.Errorf("%w: it holds a control character", ErrInvalidMessage)
	}
	return nil
}

// isControl reports whether r is in the Unicode general category Cc, the
// set §7.2.3 excludes from a message: C0, DEL, and C1, which covers ESC and
// the 8-bit CSI that start a terminal escape sequence.
func isControl(r rune) bool {
	return unicode.Is(unicode.Cc, r)
}

// Refusal is one refused request: the reported client name and version, the
// effective minimum, and the substituted message.
type Refusal struct {
	Client  string `json:"client"`
	Version string `json:"version"`
	Minimum string `json:"minimum"`
	Message string `json:"-"`
}

// Check applies the floor to an X-Podium-Client value. It refuses only a
// value §7.2.2 neither ignores nor treats as absent, whose normalized name is
// a covered client name with an effective minimum, and whose normalized
// version parses as a semantic version lower than that minimum and whose
// release part is not 0.0.0. Every other value is admitted, because the value is self-reported and the floor
// admits when in doubt.
//
// Spec: §7.2.2, §7.2.3
func (p *Policy) Check(header string) (Refusal, bool) {
	if !p.Active() {
		return Refusal{}, false
	}
	c := audit.ParseClientHeader(header)
	if c == nil || c.Version == "" {
		return Refusal{}, false
	}
	m, ok := p.minimums[c.Name]
	if !ok {
		return Refusal{}, false
	}
	v, err := version.ParseSemver(reportedVersion(c.Version))
	if err != nil || sourceTreeVersion(v) || version.ComparePrecedence(v, m.parsed) >= 0 {
		return Refusal{}, false
	}
	return Refusal{
		Client:  c.Name,
		Version: c.Version,
		Minimum: m.text,
		Message: p.render(c.Version, m.text),
	}, true
}

// reportedVersion returns a client's reported version without one leading
// v or V. A release binary's buildinfo.Version is the name of its tag, such
// as v0.7.0, so without this a minimum would never refuse a released
// podium-mcp or podium CLI: the floor admits a version that does not parse.
// Only one prefix is removed, so vv0.7.0 still does not parse.
//
// Spec: §7.2.3
func reportedVersion(v string) string {
	if strings.HasPrefix(v, "v") || strings.HasPrefix(v, "V") {
		return v[1:]
	}
	return v
}

// sourceTreeVersion reports whether v's release part is 0.0.0. Only a
// source tree reports such a version, as the TypeScript SDK reports the
// 0.0.0-dev of its package.json, so the floor admits it under every built-in
// and operator minimum, as it admits a version that does not parse; without
// this the built-in sdk minimum would refuse the SDK run from a checkout.
//
// Spec: §7.2.3
func sourceTreeVersion(v version.Semver) bool {
	return v.Major == "0" && v.Minor == "0" && v.Patch == "0"
}

// render substitutes the reported version and the effective minimum into
// the template. strings.Replacer makes one pass over the template, so a
// substituted value is never substituted again, and any other text, other
// braces included, is kept as written.
func (p *Policy) render(reported, min string) string {
	tmpl := p.message
	if tmpl == "" {
		tmpl = DefaultMessage
	}
	return strings.NewReplacer("{version}", reported, "{minimum}", min).Replace(tmpl)
}
