package cryptoprofile

import "fmt"

// State is the posture state of a surface under cnsa2.
//
// Spec: §13.12 (Posture)
type State string

// The posture states.
const (
	// StateCNSA2 is a surface that uses CNSA 2.0 cryptography.
	StateCNSA2 State = "cnsa2"
	// StateExceptedCNSA1 is a surface that uses CNSA 1.0 cryptography under
	// a :cnsa1 entry.
	StateExceptedCNSA1 State = "excepted:cnsa1"
	// StateExcepted is a surface that uses other cryptography under a bare
	// entry.
	StateExcepted State = "excepted"
	// StateByProtocol is a primitive that a peer's protocol fixes.
	StateByProtocol State = "by protocol"
	// StateNoCrypto is a surface that uses no cryptography by its
	// configuration.
	StateNoCrypto State = "no cryptography"
	// StateUnanchored is an audit chain with no anchor signer.
	StateUnanchored State = "unanchored"
	// StateOutside is a path Podium does not see, such as the inbound TLS
	// that a front end terminates.
	StateOutside State = "outside Podium"
)

// ConnectionState is the state of a TLS surface whose configuration uses
// TLS: the profile enforces CNSA 2.0 on the surface without an entry, so
// its state follows the entry. Under default it is empty, and the row
// reports the algorithms instead.
func (s Settings) ConnectionState(surface Surface) State {
	if !s.CNSA2() {
		return ""
	}
	switch s.Level(surface) {
	case CNSA1Entry:
		return StateExceptedCNSA1
	case BareEntry:
		return StateExcepted
	}
	return StateCNSA2
}

// KeyState is the state of a surface whose weakest configured algorithm has
// class c, such as the signing keys of a registry. Under default it is
// empty.
func (s Settings) KeyState(surface Surface, c Class) State {
	if !s.CNSA2() {
		return ""
	}
	switch {
	case c == ClassCNSA2:
		return StateCNSA2
	case c == ClassCNSA1 && s.Level(surface) == CNSA1Entry:
		return StateExceptedCNSA1
	}
	return StateExcepted
}

// Row is one row of the posture table.
type Row struct {
	// Name is the surface name, or the name of a row that is no surface,
	// such as "audit chain" or "inbound".
	Name string
	// State is the cnsa2 state; it is empty under default, where Setting
	// reports the algorithms.
	State State
	// Setting is the effective setting as text, such as sslmode=require.
	Setting string
	// Warnings are the 256-bit elliptic-curve warnings and the audit chain
	// warning of the row.
	Warnings []string
	// NoStartupViolation marks an excepted surface whose startup checks
	// found no violation.
	NoStartupViolation bool
}

// Table is the posture table of one process.
type Table struct {
	Settings Settings
	Rows     []Row
}

// Lines renders the table as log lines: a header naming the profile and the
// entries, one line per row, and one line per warning.
//
// Spec: §13.12 (Posture)
func (t Table) Lines() []string {
	lines := []string{"posture: cryptography " + t.Settings.Describe()}
	for _, r := range t.Rows {
		line := "posture: " + r.Name + ": "
		switch {
		case r.State != "" && r.Setting != "":
			line += string(r.State) + ", " + r.Setting
		case r.State != "":
			line += string(r.State)
		default:
			line += r.Setting
		}
		if r.NoStartupViolation {
			line += " (the entry covers no startup violation)"
		}
		lines = append(lines, line)
	}
	for _, r := range t.Rows {
		for _, w := range r.Warnings {
			lines = append(lines, fmt.Sprintf("posture: WARNING: %s: %s", r.Name, w))
		}
	}
	return lines
}

// stateRank orders the states that report cryptography, from the strongest.
var stateRank = map[State]int{StateCNSA2: 0, StateExceptedCNSA1: 1, StateExcepted: 2}

// Weaker returns the weaker of two states, so a row that covers several uses
// reports the weakest. A state outside the ranked three yields to the other.
func Weaker(a, b State) State {
	ra, oka := stateRank[a]
	rb, okb := stateRank[b]
	switch {
	case !oka:
		return b
	case !okb:
		return a
	case rb > ra:
		return b
	}
	return a
}

// WithoutExceptions returns the settings with the same profile and no
// exception entry. The posture uses it to find the startup violations an
// entry covers.
func (s Settings) WithoutExceptions() Settings {
	return Settings{profile: s.profile, levels: map[Surface]Level{}}
}
