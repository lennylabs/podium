package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
)

// resetFlags are the §4.7.11 mark reset flags of `podium layer update` and
// --restore-trust-from, which sends a saved layer's whole trust policy with
// the reset.
type resetFlags struct {
	reset       *bool
	toCommit    *string
	restoreFrom *string
}

// addResetFlags defines the mark reset flags of `podium layer update` on fs.
//
// Spec: §7.3.1 (Layer CLI), §4.7.11 (Mark reset)
func addResetFlags(fs *flag.FlagSet) *resetFlags {
	return &resetFlags{
		reset:       fs.Bool("reset-attestation-mark", false, "clear the layer's attestation mark and recorded attested commit in the update's write"),
		toCommit:    fs.String("to-commit", "", "with --reset-attestation-mark, the commit to record as the attested commit"),
		restoreFrom: fs.String("restore-trust-from", "", "send the trust policy and the attested commit of a layer object that `podium layer show <id>` wrote, with the mark reset"),
	}
}

// body returns the members the reset flags in set add to an update body.
// --to-commit needs --reset-attestation-mark, and --restore-trust-from
// replaces every trust flag and both reset flags, because it sends the whole
// policy and the reset itself; both refusals are usage errors. A file that
// --restore-trust-from cannot read or decode is a trustInputError.
//
// Spec: §7.3.1 (Layer CLI), §4.7.11 (Mark reset)
func (f *resetFlags) body(set map[string]bool) (map[string]any, error) {
	if set["restore-trust-from"] {
		if conflicting := policyFlagsSet(set); len(conflicting) > 0 {
			return nil, fmt.Errorf("--restore-trust-from sends the whole trust policy and the mark reset, so it cannot be combined with %s", strings.Join(conflicting, ", "))
		}
		raw, err := os.ReadFile(*f.restoreFrom)
		if err != nil {
			return nil, trustInputError{fmt.Errorf("read the --restore-trust-from file: %w", err)}
		}
		out, err := restoredTrustMembers(raw)
		if err != nil {
			return nil, trustInputError{fmt.Errorf("%s: %w", *f.restoreFrom, err)}
		}
		return out, nil
	}
	out := map[string]any{}
	if *f.toCommit != "" && !*f.reset {
		return nil, errors.New("--to-commit is only valid with --reset-attestation-mark")
	}
	if *f.reset {
		out["reset_attestation_mark"] = true
		if *f.toCommit != "" {
			out["to_commit"] = *f.toCommit
		}
	}
	return out, nil
}

// policyFlagsSet returns, sorted, the flags in set that a --restore-trust-from
// update would otherwise send: the trust flags, the flags that clear a trust
// member, and the mark reset flags.
func policyFlagsSet(set map[string]bool) []string {
	var out []string
	for name := range set {
		if strings.HasPrefix(name, "trust") || strings.HasPrefix(name, "clear-trust") ||
			name == "reset-attestation-mark" || name == "to-commit" {
			out = append(out, "--"+name)
		}
	}
	sort.Strings(out)
	return out
}

// restoredTrustMembers reads a layer object, as `podium layer show <id>`
// writes it, and returns the update members that restore its trust policy
// with the mark reset: trust_mode, trust_requirements, trust_require_types,
// and trust_layer_root as the object holds them, each cleared when the object
// omits it or holds null, reset_attestation_mark, and the object's
// attested_commit as to_commit when it holds one. The requirements and the
// types are sent as the object holds them, and the registry applies its
// policy rules to them.
//
// Spec: §7.3.1 (Layer CLI), §4.7.11 (Mark reset)
func restoredTrustMembers(raw []byte) (map[string]any, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("decode the layer object: %w", err)
	}
	if obj == nil {
		return nil, errors.New("the file holds null, not a layer object")
	}
	out := map[string]any{"reset_attestation_mark": true}
	for _, name := range []string{"trust_mode", "trust_layer_root"} {
		v, err := objectString(obj, name)
		if err != nil {
			return nil, err
		}
		out[name] = v
	}
	commit, err := objectString(obj, "attested_commit")
	if err != nil {
		return nil, err
	}
	if commit != "" {
		out["to_commit"] = commit
	}
	for _, name := range []string{"trust_requirements", "trust_require_types"} {
		v, ok := obj[name]
		if !ok || isJSONNull(v) {
			out[name] = []any{}
			continue
		}
		out[name] = v
	}
	return out, nil
}

// objectString returns the string member name of obj, the empty string when
// obj omits it or holds null.
func objectString(obj map[string]json.RawMessage, name string) (string, error) {
	v, ok := obj[name]
	if !ok || isJSONNull(v) {
		return "", nil
	}
	var s string
	if err := json.Unmarshal(v, &s); err != nil {
		return "", fmt.Errorf("%s is not a string: %w", name, err)
	}
	return s, nil
}

// isJSONNull reports whether v is the JSON literal null.
func isJSONNull(v json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(v), []byte("null"))
}
