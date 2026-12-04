package serverboot

import (
	"fmt"

	"gopkg.in/yaml.v3"

	"github.com/lennylabs/podium/pkg/clientfloor"
)

// The §13.12 client version settings and their config-file keys.
const (
	clientMinVersionsEnv     = "PODIUM_CLIENT_MIN_VERSIONS"
	clientMinVersionsKey     = "client_min_versions"
	clientUpgradeMessageEnv  = "PODIUM_CLIENT_UPGRADE_MESSAGE"
	clientUpgradeMessageKey  = "client_upgrade_message"
	clientFloorFileKeyPrefix = "registry.yaml "
)

// clientFloorConfig is the resolved §7.2.3 floor, or the refusal validate
// starts with.
type clientFloorConfig struct {
	policy *clientfloor.Policy
	err    error
}

// resolveClientFloor resolves the §7.2.3 floor from the environment and the
// config-file keys over builtin. Each variable, when it holds a value,
// replaces its key whole, so the minimums of the variable and the key never
// merge per client name (§13.12).
//
// Spec: §7.2.3, §13.12
func resolveClientFloor(getenv func(string) string, fileMinimums yaml.Node, fileMessage string, builtin map[string]string) clientFloorConfig {
	minimums, source, err := clientMinimums(getenv(clientMinVersionsEnv), fileMinimums)
	if err != nil {
		return clientFloorConfig{err: fmt.Errorf("config.invalid: %s: %w", source, err)}
	}
	message, messageSource := fileMessage, clientFloorFileKeyPrefix+clientUpgradeMessageKey
	if raw := getenv(clientUpgradeMessageEnv); raw != "" {
		message, messageSource = raw, clientUpgradeMessageEnv
	}
	if err := clientfloor.ValidateMessage(message); err != nil {
		return clientFloorConfig{err: fmt.Errorf("config.invalid: %s: %w", messageSource, err)}
	}
	policy, err := clientfloor.NewPolicy(builtin, minimums, message)
	if err != nil {
		return clientFloorConfig{err: fmt.Errorf("config.invalid: %s: %w", source, err)}
	}
	return clientFloorConfig{policy: policy}
}

// clientMinimums returns the operator minimums and the name of the setting
// that carried them: the variable when it holds a value, and otherwise the
// config-file key.
func clientMinimums(raw string, file yaml.Node) (map[string]string, string, error) {
	if raw != "" {
		m, err := clientfloor.ParseMinimumList(raw)
		return m, clientMinVersionsEnv, err
	}
	source := clientFloorFileKeyPrefix + clientMinVersionsKey
	m, err := fileClientMinimums(file)
	return m, source, err
}

// fileClientMinimums decodes the client_min_versions mapping. Each key and
// value must be a string scalar, so a value YAML reads as a number, such as
// 1, is refused with the key rather than compared as text. An empty version
// and a key given twice are refused.
//
// Spec: §13.12
func fileClientMinimums(n yaml.Node) (map[string]string, error) {
	out := map[string]string{}
	if n.Kind == 0 {
		return out, nil
	}
	if n.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("line %d: the key is a mapping from client name to version, such as {cli: 0.8.0}", n.Line)
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if !isStringScalar(k) || !isStringScalar(v) {
			return nil, fmt.Errorf("line %d: each client name and version is a string, such as cli: 0.8.0", k.Line)
		}
		// An empty version is no Semantic Versioning version. NewPolicy reads
		// an empty minimum as absent, so it is refused here, as the
		// variable's syntax refuses "cli=".
		if v.Value == "" {
			return nil, fmt.Errorf("line %d: client %s has an empty version", v.Line, k.Value)
		}
		if _, dup := out[k.Value]; dup {
			return nil, fmt.Errorf("line %d: client %s is listed twice", k.Line, k.Value)
		}
		out[k.Value] = v.Value
	}
	return out, nil
}

// isStringScalar reports whether n is a scalar YAML resolves to a string.
func isStringScalar(n *yaml.Node) bool {
	return n.Kind == yaml.ScalarNode && n.ShortTag() == "!!str"
}
