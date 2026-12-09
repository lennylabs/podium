// Package cryptoprofile implements the §13.12 cryptography profile: the
// PODIUM_CRYPTO_PROFILE and PODIUM_CRYPTO_EXCEPTIONS settings, the surfaces
// and exception levels, the algorithm classes the profile admits, the
// startup violations it reports, and the posture table every registry and
// MCP server logs at start.
//
// The package does no I/O and imports no other Podium package, so every
// package that classifies a key or builds a client can import it.
package cryptoprofile

import (
	"errors"
	"fmt"
	"strings"
)

// The environment variables of the profile.
const (
	EnvProfile    = "PODIUM_CRYPTO_PROFILE"
	EnvExceptions = "PODIUM_CRYPTO_EXCEPTIONS"
)

// Profile is a value of PODIUM_CRYPTO_PROFILE.
type Profile string

// The profiles.
const (
	// Default behaves as the rest of the specification states.
	Default Profile = "default"
	// CNSA2 admits only CNSA 2.0 algorithms on every surface without an
	// exception.
	CNSA2 Profile = "cnsa2"
)

// Surface is a named place where Podium uses cryptography, and the unit of
// an exception.
//
// Spec: §13.12 (Cryptography profile, Surfaces)
type Surface string

// The surfaces, in the order of the §13.12 table.
const (
	Signing        Surface = "signing"
	ContentPin     Surface = "content-pin"
	Identity       Surface = "identity"
	ObjectStore    Surface = "objectstore"
	Postgres       Surface = "postgres"
	GitTransport   Surface = "git-transport"
	Attestation    Surface = "attestation"
	Sigstore       Surface = "sigstore"
	Webhooks       Surface = "webhooks"
	SMTP           Surface = "smtp"
	AuditExport    Surface = "audit-export"
	Tracing        Surface = "tracing"
	Embedding      Surface = "embedding"
	Vector         Surface = "vector"
	RegistryClient Surface = "registry-client"
	URLProbes      Surface = "url-probes"
)

// Surfaces lists every surface in the order of the §13.12 table.
var Surfaces = []Surface{
	Signing, ContentPin, Identity, ObjectStore, Postgres, GitTransport,
	Attestation, Sigstore, Webhooks, SMTP, AuditExport, Tracing, Embedding,
	Vector, RegistryClient, URLProbes,
}

// AllowsCNSA1 reports whether the surface takes a :cnsa1 entry. The two
// surfaces that decide a key or a digest rather than a CNSA 1.0 transport
// take a bare entry alone.
//
// Spec: §13.12 (Surfaces, Levels column)
func (s Surface) AllowsCNSA1() bool {
	return s != Signing && s != ContentPin
}

// known reports whether s names a surface of the table.
func (s Surface) known() bool {
	for _, k := range Surfaces {
		if k == s {
			return true
		}
	}
	return false
}

// index is the position of s in the table, for ordering. Every caller
// passes a surface of the table, so the final return, which sorts an unknown
// surface last, does not run.
func (s Surface) index() int {
	for i, k := range Surfaces {
		if k == s {
			return i
		}
	}
	return len(Surfaces)
}

// Level is the exception level an entry gives a surface.
type Level int

// The levels, from the strictest.
const (
	// NoEntry is a surface that PODIUM_CRYPTO_EXCEPTIONS does not name.
	NoEntry Level = iota
	// CNSA1Entry is a surface named with :cnsa1.
	CNSA1Entry
	// BareEntry is a surface named alone, which admits what the surface
	// does under default.
	BareEntry
)

// String names the level as an entry writes it.
func (l Level) String() string {
	switch l {
	case CNSA1Entry:
		return "cnsa1"
	case BareEntry:
		return "bare"
	}
	return "none"
}

// Settings are the resolved profile and exceptions of one process.
type Settings struct {
	profile Profile
	levels  map[Surface]Level
	// entries are the exception entries in the order the variable lists
	// them, trimmed.
	entries []string
}

// ErrInvalid marks a refusal of a profile or exception value. Every such
// refusal carries config.invalid.
var ErrInvalid = errors.New("config.invalid")

// entryWhiteSpace is the set trimmed around each exception entry: space,
// horizontal tab, line feed, vertical tab, form feed, and carriage return.
// strings.TrimSpace also trims Unicode spaces such as U+00A0, which the
// SDKs' own trims treat differently, so the set is spelled out and the
// three implementations read one value the same way.
//
// Spec: §13.12 (Cryptography profile)
const entryWhiteSpace = " \t\n\v\f\r"

// Parse resolves the two settings. profileSet reports whether
// PODIUM_CRYPTO_PROFILE is set at all, because an unset variable selects
// default while every other value but default and cnsa2, the empty string
// and white space included, is refused.
//
// Spec: §13.12 (Cryptography profile)
func Parse(profile string, profileSet bool, exceptions string) (Settings, error) {
	s := Settings{profile: Default, levels: map[Surface]Level{}}
	if profileSet {
		switch Profile(profile) {
		case Default, CNSA2:
			s.profile = Profile(profile)
		default:
			return Settings{}, fmt.Errorf("%w: %s=%q is not default or cnsa2; an empty value is refused rather than read as unset, so set default or cnsa2, or unset the variable", ErrInvalid, EnvProfile, profile)
		}
	}
	for _, raw := range strings.Split(exceptions, ",") {
		entry := strings.Trim(raw, entryWhiteSpace)
		if entry == "" {
			continue
		}
		surface, level, err := parseEntry(entry)
		if err != nil {
			return Settings{}, err
		}
		if _, dup := s.levels[surface]; dup {
			return Settings{}, fmt.Errorf("%w: %s names the surface %s in two entries; name each surface once (surfaces: %s)", ErrInvalid, EnvExceptions, surface, surfaceList())
		}
		s.levels[surface] = level
		s.entries = append(s.entries, entry)
	}
	return s, nil
}

// parseEntry reads one exception entry.
func parseEntry(entry string) (Surface, Level, error) {
	name, lvl, hasLevel := strings.Cut(entry, ":")
	surface := Surface(name)
	if !surface.known() {
		return "", NoEntry, fmt.Errorf("%w: %s entry %q names no surface; the surfaces are %s", ErrInvalid, EnvExceptions, entry, surfaceList())
	}
	if !hasLevel {
		return surface, BareEntry, nil
	}
	if lvl != "cnsa1" {
		return "", NoEntry, fmt.Errorf("%w: %s entry %q has the level %q; the only level is :cnsa1 (surfaces: %s)", ErrInvalid, EnvExceptions, entry, lvl, surfaceList())
	}
	if !surface.AllowsCNSA1() {
		return "", NoEntry, fmt.Errorf("%w: %s entry %q: the surface %s takes a bare entry alone (surfaces: %s)", ErrInvalid, EnvExceptions, entry, surface, surfaceList())
	}
	return surface, CNSA1Entry, nil
}

// surfaceList names the surfaces for a refusal message.
func surfaceList() string {
	names := make([]string, len(Surfaces))
	for i, s := range Surfaces {
		names[i] = string(s)
	}
	return strings.Join(names, ", ")
}

// FromEnv resolves the settings from the environment through lookup, which
// has the signature of os.LookupEnv.
//
// Spec: §13.12 (Cryptography profile)
func FromEnv(lookup func(string) (string, bool)) (Settings, error) {
	profile, set := lookup(EnvProfile)
	exceptions, _ := lookup(EnvExceptions)
	return Parse(profile, set, exceptions)
}

// Profile returns the resolved profile.
func (s Settings) Profile() Profile {
	if s.profile == "" {
		return Default
	}
	return s.profile
}

// CNSA2 reports whether the profile is cnsa2.
func (s Settings) CNSA2() bool { return s.profile == CNSA2 }

// Level returns the exception level of a surface.
func (s Settings) Level(surface Surface) Level { return s.levels[surface] }

// Entries returns the exception entries as listed, trimmed.
func (s Settings) Entries() []string { return append([]string(nil), s.entries...) }

// Describe names the profile and the entries for a log line or for
// `podium version`.
func (s Settings) Describe() string {
	entries := "none"
	if len(s.entries) > 0 {
		entries = strings.Join(s.entries, ",")
	}
	return fmt.Sprintf("profile %s, exceptions %s", s.Profile(), entries)
}

// Strict reports whether the profile constrains surface: cnsa2 with no bare
// entry. A bare entry admits what the surface does under default.
func (s Settings) Strict(surface Surface) bool {
	return s.CNSA2() && s.Level(surface) != BareEntry
}
