package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/lennylabs/podium/pkg/store"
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

// usage refuses a misuse of the reset flags in set: --to-commit without
// --reset-attestation-mark, a --restore-trust-from that names no file, and
// --restore-trust-from beside a trust flag or a reset flag, which belong to
// the other form of the command, because the file sends the whole policy and
// the reset itself. The command exits 2 for each.
//
// Spec: §7.3.1 (Layer CLI)
func (f *resetFlags) usage(set map[string]bool) error {
	if set["restore-trust-from"] {
		if *f.restoreFrom == "" {
			return errors.New("--restore-trust-from names no file")
		}
		if conflicting := policyFlagsSet(set); len(conflicting) > 0 {
			return fmt.Errorf("--restore-trust-from sends the whole trust policy and the mark reset, so it cannot be combined with %s", strings.Join(conflicting, ", "))
		}
		return nil
	}
	if *f.toCommit != "" && !*f.reset {
		return errors.New("--to-commit is only valid with --reset-attestation-mark")
	}
	return nil
}

// body returns the members the reset flags in set add to the update body of
// the layer id, after usage accepted them. A --restore-trust-from file that
// the command cannot read, or whose content restoredTrustMembers refuses, is
// a trustInputError, so the command exits 1 before any request.
//
// Spec: §7.3.1 (Layer CLI), §4.7.11 (Mark reset)
func (f *resetFlags) body(set map[string]bool, id string) (map[string]any, error) {
	if set["restore-trust-from"] {
		raw, err := os.ReadFile(*f.restoreFrom)
		if err != nil {
			return nil, trustInputError{fmt.Errorf("read the --restore-trust-from file: %w", err)}
		}
		out, err := restoredTrustMembers(raw, id)
		if err != nil {
			return nil, trustInputError{fmt.Errorf("%s: %w", *f.restoreFrom, err)}
		}
		return out, nil
	}
	out := map[string]any{}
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

// restoredTrustMembers reads the layer object of the layer id, as `podium
// layer show <id>` writes it, and returns the update members that restore
// its trust policy with the mark reset: trust_mode, trust_requirements,
// trust_require_types, and trust_layer_root as the object holds them, each
// cleared when the object omits it or holds null, reset_attestation_mark,
// and the object's attested_commit as to_commit when it holds one and its
// source_type is not local. A local layer relies on the mark alone, and the
// registry refuses a to_commit on it.
//
// It recognizes a layer object of id by its string id, equal to id byte for
// byte, and its non-empty string source_type, and refuses content that is
// not one JSON object, a member of the wrong type, and an attested_commit it
// would send that is not 40 or 64 lowercase hexadecimal digits. It does not
// rewrite that value: the registry stores a to_commit in lowercase, so a
// lowered value would make the restored layer report another commit than
// the saved object.
//
// Spec: §7.3.1 (Layer CLI), §4.7.11 (Mark reset)
func restoredTrustMembers(raw []byte, id string) (map[string]any, error) {
	obj, err := oneJSONObject(raw)
	if err != nil {
		return nil, err
	}
	if err := recognizeLayerObject(obj, id); err != nil {
		return nil, err
	}
	out := map[string]any{"reset_attestation_mark": true}
	for _, name := range []string{"trust_mode", "trust_layer_root"} {
		v, err := objectString(obj, name)
		if err != nil {
			return nil, err
		}
		out[name] = v
	}
	if err := restoredLists(obj, out); err != nil {
		return nil, err
	}
	commit, err := objectString(obj, "attested_commit")
	if err != nil {
		return nil, err
	}
	sourceType, _ := objectString(obj, "source_type")
	if commit == "" || sourceType == "local" {
		return out, nil
	}
	if !lowerFullCommitName(commit) {
		return nil, fmt.Errorf("attested_commit %q is not a full commit name of 40 or 64 lowercase hexadecimal digits; lower the value or remove the member", commit)
	}
	out["to_commit"] = commit
	return out, nil
}

// oneJSONObject decodes raw as exactly one JSON object, with nothing after
// it but white space.
func oneJSONObject(raw []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var obj map[string]json.RawMessage
	if err := dec.Decode(&obj); err != nil {
		return nil, fmt.Errorf("the file holds no JSON object: %w", err)
	}
	if obj == nil {
		return nil, errors.New("the file holds null, not a layer object")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("the file holds more than one JSON value")
	}
	return obj, nil
}

// recognizeLayerObject refuses an object that is not the layer object of id:
// one with no string id, an id other than id, or no non-empty string
// source_type, members that every layer object carries.
func recognizeLayerObject(obj map[string]json.RawMessage, id string) error {
	got, err := objectString(obj, "id")
	switch {
	case err != nil:
		return err
	case got == "":
		return errors.New("the object has no id, so it is no layer object that `podium layer show` wrote")
	case got != id:
		return fmt.Errorf("the object is the layer object of %q, and --id names %q", got, id)
	}
	sourceType, err := objectString(obj, "source_type")
	if err != nil {
		return err
	}
	if sourceType == "" {
		return errors.New("the object has no source_type, so it is no layer object that `podium layer show` wrote")
	}
	return nil
}

// restoredLists sets trust_requirements and trust_require_types in out from
// obj, as the object holds them, or empty when it omits them or holds null.
// A trust_requirements that is not an array of requirements and a
// trust_require_types that is not an array of strings are refused.
func restoredLists(obj map[string]json.RawMessage, out map[string]any) error {
	for name, typed := range map[string]any{"trust_requirements": &[]store.TrustRequirement{}, "trust_require_types": &[]string{}} {
		v, ok := obj[name]
		if !ok || isJSONNull(v) {
			out[name] = []any{}
			continue
		}
		if err := json.Unmarshal(v, typed); err != nil {
			return fmt.Errorf("%s is not of the type a layer object gives it: %w", name, err)
		}
		out[name] = v
	}
	return nil
}

// lowerFullCommitName reports whether s is a full Git object name in
// lowercase: 40 hexadecimal digits under SHA-1 or 64 under SHA-256.
func lowerFullCommitName(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	return strings.Trim(s, "0123456789abcdef") == ""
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
