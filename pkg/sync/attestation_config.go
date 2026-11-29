package sync

import (
	"errors"
	"fmt"
	"os"
	"time"

	"gopkg.in/yaml.v3"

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

// ReadAttestationBlock reads the defaults.attestation block of the sync.yaml
// at path. A file that does not exist, or that sets no block, returns nil and
// no error. A file that is not YAML, a block that is not a mapping, a key of
// another name or given twice, and a value of another type or outside its
// values are errors that lead with config.attestation_policy_unavailable and
// name the file. The block is decoded apart from the rest of the file, so a
// reader of the other keys is unaffected by it.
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
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, blockError(path, "%v", err)
	}
	node := attestationNode(&doc)
	if node == nil {
		return nil, nil
	}
	if node.Kind != yaml.MappingNode {
		return nil, blockError(path, "defaults.attestation is not a mapping")
	}
	d, err := decodeAttestation(node)
	if err != nil {
		return nil, blockError(path, "%v", err)
	}
	b, err := blockOf(path, d)
	if err != nil {
		return nil, blockError(path, "%v", err)
	}
	return b, nil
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
	defaults := findConfigKey(root, "defaults")
	if defaults == nil {
		return nil
	}
	defaults = resolveAlias(defaults)
	if defaults.Kind != yaml.MappingNode {
		return nil
	}
	n := findConfigKey(defaults, "attestation")
	if n == nil || isNull(resolveAlias(n)) {
		return nil
	}
	return resolveAlias(n)
}

// blockOf checks the values of a decoded block that podium sync reads as
// typed settings: the mode, the maximum age as a Go duration, and each
// layer root. A relative path resolves against the directory of the file.
//
// Spec: §7.5 (Author attestation), §13.11.3
func blockOf(path string, d AttestationDefaults) (*AttestationBlock, error) {
	m, err := attest.ParseMode(d.Policy)
	if err != nil {
		return nil, fmt.Errorf("defaults.attestation.policy: want none, warn, or require, got %q", d.Policy)
	}
	b := &AttestationBlock{
		Path:            path,
		Policy:          m,
		PolicyFile:      ResolvePath(path, d.PolicyFile),
		TrustedRootFile: ResolvePath(path, d.TrustedRootFile),
		Overlay:         d.Overlay,
		LayerRoots:      d.LayerRoots,
		PinSigners:      d.PinSigners,
	}
	if d.RootMaxAge != "" {
		age, err := time.ParseDuration(d.RootMaxAge)
		if err != nil || age < 0 {
			return nil, fmt.Errorf("defaults.attestation.root_max_age: want a duration of zero or more, got %q", d.RootMaxAge)
		}
		b.RootMaxAge, b.RootMaxAgeSet = age, true
	}
	for layer, root := range d.LayerRoots {
		if _, err := attest.CheckLayerRoot(root); err != nil {
			return nil, fmt.Errorf("defaults.attestation.layer_roots: layer %q: %w", layer, err)
		}
	}
	return b, nil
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

// blockError is a config.attestation_policy_unavailable error that names
// the file.
func blockError(path, format string, args ...any) error {
	return fmt.Errorf("%s: %s: %s", attest.CodePolicyUnavailable, path, fmt.Sprintf(format, args...))
}
