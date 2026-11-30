package sync

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/lennylabs/podium/internal/duration"
	"github.com/lennylabs/podium/pkg/attest"
)

// AttestationBlock is the defaults.attestation block of one sync.yaml file
// (§7.5 Author attestation). Each field is empty when the file leaves its key
// unset. Relative paths are resolved against the directory of the file.
type AttestationBlock struct {
	// Path is the sync.yaml file the block was read from.
	Path string
	// Policy is the default mode the file sets.
	Policy attest.Mode
	// PolicyFile is the policy file the file names, made absolute.
	PolicyFile string
	// TrustedRootFile and RootMaxAge are the public-good root settings of
	// the rules of PolicyFile. RootMaxAgeSet reports that the key is set,
	// because a zero age removes the limit.
	TrustedRootFile string
	RootMaxAge      time.Duration
	RootMaxAgeSet   bool
	// Overlay is allow, deny, or empty.
	Overlay string
	// LayerRoots maps a filesystem-source layer ID to its signed root.
	LayerRoots map[string]string
	// PinSigners is the pin_signers setting, false when unset.
	PinSigners bool
}

// attestationKeys are the keys of the defaults.attestation block.
var attestationKeys = map[string]bool{
	"policy": true, "policy_file": true, "trusted_root_file": true, "root_max_age": true,
	"overlay": true, "layer_roots": true, "pin_signers": true,
}

// ReadAttestationBlock reads the defaults.attestation block of the sync.yaml
// at path. A file that does not exist, or that sets no block, returns nil and
// no error. A file that is not YAML, a block that is not a mapping, a key of
// another name or given twice, and a value of another type or outside its
// values are errors that lead with config.attestation_policy_unavailable and
// name the file, and so is a file that the schema decode of podium-mcp
// (ReadConfigFile) refuses. The block itself is decoded apart from the rest
// of the file, so a reader of the other keys is unaffected by it.
//
// Spec: §7.5 (Author attestation)
func ReadAttestationBlock(path string) (*AttestationBlock, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, blockError(path, "cannot read the file: %v", err)
	}
	if err := checkLeadingMarks(raw); err != nil {
		return nil, blockError(path, "%v", err)
	}
	// Spec: §7.5.2 — the schema decode that podium-mcp runs (ReadConfigFile)
	// runs here first, so a file it refuses, such as one whose aliases
	// expand beyond yaml.v3's limit, loads for no consumer.
	if err := yaml.Unmarshal(raw, &SyncConfig{}); err != nil {
		return nil, blockError(path, "%v", err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, blockError(path, "%v", err)
	}
	if err := checkRepeatedKeys(&doc); err != nil {
		return nil, blockError(path, "%v", err)
	}
	return decodeAttestationBlock(path, attestationNode(&doc))
}

// CheckRepeatedKeys refuses a sync.yaml whose document gives one key twice
// in any mapping, a merge key (<<) included, also in a mapping that no
// reader decodes. Decoding into a yaml.Node keeps both entries, and a lookup
// by name would take the first, so a leading "policy: none" would drop a
// later require. podium sync, podium verify, and podium-mcp run this one
// check on every sync.yaml they read, so a file loads for all of them or
// for none (§7.5.2).
//
// It also refuses a file that begins with a second byte order mark, as
// checkLeadingMarks states.
//
// Spec: §7.5.2 (defaults.attestation)
func CheckRepeatedKeys(data []byte) error {
	if err := checkLeadingMarks(data); err != nil {
		return err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil
	}
	return checkRepeatedKeys(&doc)
}

// byteOrderMarks are the marks of the encodings yaml.v3 reads, each of
// which it strips once at the start of a stream.
var byteOrderMarks = []string{"\xef\xbb\xbf", "\xff\xfe", "\xfe\xff"}

// checkLeadingMarks refuses a sync.yaml that begins with a second byte
// order mark. yaml.v3 strips the first mark of the stream, skips a second
// one as though it began a line, and then misreads the columns after it:
// a later top-level key loses its first character, so
// "\uFEFF\uFEFFx: 1\ndefaults: ..." reads no defaults and drops the block
// that the file holds rather than refusing it. The SDKs refuse such a file
// as well, so the three readers agree (§7.6.3).
//
// Spec: §7.5.2 (defaults.attestation), §7.6.3
func checkLeadingMarks(data []byte) error {
	for _, m := range byteOrderMarks {
		if strings.HasPrefix(string(data), m+m) {
			return errors.New("the file begins with a second byte order mark")
		}
	}
	return nil
}

// checkRepeatedKeys is CheckRepeatedKeys over a decoded document. It
// refuses an alias cycle first, so no walker of the document recurses
// without end.
func checkRepeatedKeys(doc *yaml.Node) error {
	if err := checkAliasCycles(doc); err != nil {
		return err
	}
	if key, ok := repeatedKey(doc, map[*yaml.Node]bool{}); ok {
		return fmt.Errorf("key %q is given twice in one mapping", key)
	}
	return nil
}

// checkAliasCycles refuses a document in which an alias names a node that
// encloses it, such as "defaults: &d {<<: *d}" or "a: &a [*a]". yaml.v3
// parses such a document into a yaml.Node without an error (its struct
// decoder refuses a merge of an enclosing node, "anchor 'd' value contains
// itself", and a reference to an anchor defined later is refused at parse
// time, "unknown anchor"), and a walker that follows aliases or merge keys
// would recurse until the stack overflows. Every reader of a sync.yaml runs
// this check before any such walk (§7.5.2).
//
// Spec: §7.5.2 (defaults.attestation)
func checkAliasCycles(doc *yaml.Node) error {
	done := map[*yaml.Node]bool{}
	var walk func(n *yaml.Node, onPath map[*yaml.Node]bool) error
	walk = func(n *yaml.Node, onPath map[*yaml.Node]bool) error {
		if n == nil || done[n] {
			return nil
		}
		if n.Kind == yaml.AliasNode {
			if onPath[n.Alias] {
				return fmt.Errorf("alias *%s names a node that encloses it", n.Value)
			}
			return walk(n.Alias, onPath)
		}
		onPath[n] = true
		for _, c := range n.Content {
			if err := walk(c, onPath); err != nil {
				return err
			}
		}
		delete(onPath, n)
		done[n] = true
		return nil
	}
	return walk(doc, map[*yaml.Node]bool{})
}

// repeatedKey returns a scalar key that a mapping of the document gives
// twice. seen guards against alias cycles.
func repeatedKey(n *yaml.Node, seen map[*yaml.Node]bool) (string, bool) {
	if n == nil || seen[n] {
		return "", false
	}
	seen[n] = true
	if n.Kind == yaml.MappingNode {
		keys := map[string]bool{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind == yaml.ScalarNode {
				if keys[k.Value] {
					return k.Value, true
				}
				keys[k.Value] = true
			}
		}
	}
	for _, c := range n.Content {
		if key, ok := repeatedKey(c, seen); ok {
			return key, true
		}
	}
	return repeatedKey(n.Alias, seen)
}

// AttestationBlock decodes the defaults.attestation block that d holds,
// read from the sync.yaml at path, by the rules of ReadAttestationBlock.
// It serves a consumer that has already parsed the file, such as the reader
// of the checked machine file, so the bytes that the check covered are the
// bytes it decodes. A file that sets no block returns nil and no error.
//
// Spec: §7.5 (Author attestation), §4.7.11 (Machine file)
func (d Defaults) AttestationBlock(path string) (*AttestationBlock, error) {
	n := resolveAlias(&d.Attestation)
	if n.Kind == 0 || isNull(n) {
		return nil, nil
	}
	return decodeAttestationBlock(path, n)
}

// decodeAttestationBlock decodes the value node of a defaults.attestation
// block. A nil node is a file that sets no block.
func decodeAttestationBlock(path string, node *yaml.Node) (*AttestationBlock, error) {
	if node == nil {
		return nil, nil
	}
	if node.Kind != yaml.MappingNode {
		return nil, blockError(path, "defaults.attestation is not a mapping")
	}
	b := &AttestationBlock{Path: path}
	seen := map[string]bool{}
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, val := node.Content[i].Value, resolveAlias(node.Content[i+1])
		if !attestationKeys[key] || seen[key] {
			return nil, blockError(path, "defaults.attestation: key %q is unknown or given twice", key)
		}
		seen[key] = true
		if isNull(val) {
			continue
		}
		if err := b.set(key, val); err != nil {
			return nil, blockError(path, "defaults.attestation.%s: %v", key, err)
		}
	}
	return b, nil
}

// UserOnlyKeys returns the keys of the block that take effect from a user
// source alone (the user's own sync.yaml and the machine file) and that the
// block sets. A consumer names them on standard error when a workspace
// sync.yaml sets them and ignores them. layer_roots is one of them: a
// repository that maps a layer to another root would make the signed
// content of that root meet a user's require.
//
// Spec: §4.7.11 (Policy sources), §7.5 (Author attestation)
func (b *AttestationBlock) UserOnlyKeys() []string {
	var out []string
	for _, k := range []struct {
		name string
		set  bool
	}{{"trusted_root_file", b.TrustedRootFile != ""}, {"root_max_age", b.RootMaxAgeSet}, {"overlay", b.Overlay != ""}, {"layer_roots", len(b.LayerRoots) > 0}} {
		if k.set {
			out = append(out, k.name)
		}
	}
	return out
}

// attestationNode returns the value node of defaults.attestation in a
// decoded document, nil when the file sets none.
func attestationNode(doc *yaml.Node) *yaml.Node {
	if len(doc.Content) == 0 {
		return nil
	}
	root := resolveAlias(doc.Content[0])
	if root.Kind != yaml.MappingNode {
		return nil
	}
	defaults := lookupMerged(root, "defaults")
	if defaults == nil {
		return nil
	}
	defaults = resolveAlias(defaults)
	if defaults.Kind != yaml.MappingNode {
		return nil
	}
	n := lookupMerged(defaults, "attestation")
	if n == nil || isNull(resolveAlias(n)) {
		return nil
	}
	return resolveAlias(n)
}

// lookupMerged returns the value of key in the mapping m as YAML reads it: a
// key of m itself, or else the key as a merge key (<<) of m supplies it,
// from a mapping or from the mappings of a sequence, the earlier one first.
// Defaults.AttestationBlock receives the block from the YAML decoder, which
// follows merge keys, so ReadAttestationBlock follows them the same way and
// the two entry points read one block from one file.
//
// Spec: §7.5.2 (defaults.attestation)
func lookupMerged(m *yaml.Node, key string) *yaml.Node {
	return lookupMergedSeen(m, key, map[*yaml.Node]bool{})
}

// lookupMergedSeen is lookupMerged with the mappings already searched, so a
// merge cycle that checkAliasCycles did not see ends rather than recursing.
func lookupMergedSeen(m *yaml.Node, key string, seen map[*yaml.Node]bool) *yaml.Node {
	if seen[m] {
		return nil
	}
	seen[m] = true
	if n := findConfigKey(m, key); n != nil {
		return n
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		k := m.Content[i]
		if k.Kind != yaml.ScalarNode || k.Value != "<<" || k.Tag != "!!merge" {
			continue
		}
		v := resolveAlias(m.Content[i+1])
		sources := []*yaml.Node{v}
		if v.Kind == yaml.SequenceNode {
			sources = v.Content
		}
		for _, src := range sources {
			if src = resolveAlias(src); src.Kind == yaml.MappingNode {
				if n := lookupMergedSeen(src, key, seen); n != nil {
					return n
				}
			}
		}
	}
	return nil
}

// set decodes one key of the block.
func (b *AttestationBlock) set(key string, val *yaml.Node) error {
	if key == "layer_roots" {
		return b.setLayerRoots(val)
	}
	if key == "pin_signers" {
		if val.Kind != yaml.ScalarNode || val.Tag != "!!bool" {
			return errors.New("want a boolean")
		}
		return val.Decode(&b.PinSigners)
	}
	if val.Kind != yaml.ScalarNode || val.Tag != "!!str" {
		return errors.New("want a string")
	}
	dir := filepath.Dir(b.Path)
	switch key {
	case "policy":
		m, err := attest.ParseMode(val.Value)
		if err != nil || m == "" {
			return fmt.Errorf("want none, warn, or require, got %q", val.Value)
		}
		b.Policy = m
	case "policy_file":
		p, err := blockPath(dir, val.Value)
		if err != nil {
			return err
		}
		b.PolicyFile = p
	case "trusted_root_file":
		p, err := blockPath(dir, val.Value)
		if err != nil {
			return err
		}
		b.TrustedRootFile = p
	case "root_max_age":
		d, err := duration.Parse(val.Value)
		if err != nil || d < 0 {
			return fmt.Errorf("want a duration of zero or more, got %q", val.Value)
		}
		b.RootMaxAge, b.RootMaxAgeSet = d, true
	case "overlay":
		if val.Value != OverlayAllow && val.Value != OverlayDeny {
			return fmt.Errorf("want allow or deny, got %q", val.Value)
		}
		b.Overlay = val.Value
	}
	return nil
}

// setLayerRoots decodes the layer_roots mapping of layer IDs to roots.
func (b *AttestationBlock) setLayerRoots(val *yaml.Node) error {
	if val.Kind != yaml.MappingNode {
		return errors.New("want a mapping of layer IDs to roots")
	}
	b.LayerRoots = map[string]string{}
	for i := 0; i+1 < len(val.Content); i += 2 {
		k, v := resolveAlias(val.Content[i]), resolveAlias(val.Content[i+1])
		// Spec: §7.5 (Author attestation) — a layer ID is a string, so a key
		// that YAML reads as another type, such as 123, is a value of
		// another type.
		if k.Kind != yaml.ScalarNode || k.Tag != "!!str" || v.Kind != yaml.ScalarNode || v.Tag != "!!str" {
			return errors.New("want a mapping of layer IDs to root strings")
		}
		if _, dup := b.LayerRoots[k.Value]; dup {
			return fmt.Errorf("layer %q is given twice", k.Value)
		}
		if _, err := attest.CheckLayerRoot(v.Value); err != nil {
			return fmt.Errorf("layer %q: %w", k.Value, err)
		}
		b.LayerRoots[k.Value] = v.Value
	}
	return nil
}

// resolveAlias follows a YAML alias to the node it names.
func resolveAlias(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	return n
}

// isNull reports whether n is a YAML null, which leaves a key unset.
func isNull(n *yaml.Node) bool {
	return n == nil || n.Kind == yaml.ScalarNode && n.Tag == "!!null"
}

// blockPath returns a path the block names, resolved against dir when it is
// relative. An empty defaults.attestation value is never unset, so an empty
// path is refused rather than read as no file.
//
// Spec: §4.7.11 (User sources of the MCP server)
func blockPath(dir, p string) (string, error) {
	if p == "" {
		return "", errors.New("want a path, got an empty string")
	}
	if filepath.IsAbs(p) {
		return p, nil
	}
	return filepath.Join(dir, p), nil
}

// blockError is a config.attestation_policy_unavailable error that names
// the file.
func blockError(path, format string, args ...any) error {
	return fmt.Errorf("%s: %s: %s", attest.CodePolicyUnavailable, path, fmt.Sprintf(format, args...))
}
