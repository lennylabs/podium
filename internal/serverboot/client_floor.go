package serverboot

import (
	"fmt"
	"strconv"
	"strings"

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

// clientFloorConfig is the resolved §7.2.3 floor, the refusals validate
// starts with, and what `podium config show --server` prints for the two
// settings.
type clientFloorConfig struct {
	policy *clientfloor.Policy
	// minErr and msgErr are the refusals of the minimums and of the message.
	minErr, msgErr error
	// minSource and msgSource are the sources config show prints: the
	// variable, the config-file key, or default.
	minSource, msgSource string
	// minRaw is the minimums as set, which config show prints marked invalid.
	minRaw string
	// message is the operator message in effect, empty for the default.
	message string
}

// err is the refusal validate starts with: the minimums first, then the
// message.
func (c clientFloorConfig) err() error {
	if c.minErr != nil {
		return c.minErr
	}
	return c.msgErr
}

// errs is every refusal, which config show prints as warnings.
func (c clientFloorConfig) errs() []error {
	var out []error
	for _, err := range []error{c.minErr, c.msgErr} {
		if err != nil {
			out = append(out, err)
		}
	}
	return out
}

// minimumsDisplay is the client_min_versions row of config show: the
// effective minimum of each client name, built-in ones included, the value
// as set marked invalid when the registry would refuse it, or none. The
// invalid value is quoted, so a control character the operator wrote is
// printed as an escape and never reaches the terminal.
//
// Spec: §7.2.3, §13.12
func (c clientFloorConfig) minimumsDisplay() string {
	if c.minErr != nil {
		return strconv.Quote(c.minRaw) + " (invalid)"
	}
	var parts []string
	for _, name := range clientfloor.ClientNames {
		if m := c.policy.Minimum(name); m != "" {
			parts = append(parts, name+"="+m)
		}
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ",")
}

// messageDisplay is the client_upgrade_message row of config show. An
// invalid message is not printed, because the refusal is for a control
// character or invalid UTF-8 that would reach the terminal.
//
// Spec: §7.2.3, §13.12
func (c clientFloorConfig) messageDisplay() string {
	switch {
	case c.msgErr != nil:
		return "(invalid)"
	case c.message == "":
		return clientfloor.DefaultMessage
	}
	return c.message
}

// builtinClientMinimums returns the built-in client minimums a start applies.
// A test replaces it to boot under the minimums of a release whose table
// differs from this build's, such as the 0.8.0 table that its release prep
// sets (pkg/clientfloor/builtin.go).
var builtinClientMinimums = clientfloor.BuiltinMinimums

// resolveClientFloor resolves the §7.2.3 floor from the environment and the
// config-file keys over builtin. Each variable, when it holds a value,
// replaces its key whole, so the minimums of the variable and the key never
// merge per client name (§13.12).
//
// Spec: §7.2.3, §13.12
func resolveClientFloor(getenv func(string) string, fileMinimums yaml.Node, fileMessage string, builtin map[string]string) clientFloorConfig {
	c := clientFloorConfig{minSource: "default", msgSource: "default"}
	minimums, minName, err := c.readMinimums(getenv(clientMinVersionsEnv), fileMinimums)
	if err != nil {
		c.minErr = fmt.Errorf("config.invalid: %s: %w", minName, err)
	}
	message, msgName := fileMessage, clientFloorFileKeyPrefix+clientUpgradeMessageKey
	if fileMessage != "" {
		c.msgSource = fileSource(clientUpgradeMessageKey)
	}
	if raw := getenv(clientUpgradeMessageEnv); raw != "" {
		message, msgName, c.msgSource = raw, clientUpgradeMessageEnv, clientUpgradeMessageEnv
	}
	if err := clientfloor.ValidateMessage(message); err != nil {
		c.msgErr = fmt.Errorf("config.invalid: %s: %w", msgName, err)
		message = ""
	}
	c.message = message
	if c.minErr != nil {
		return c
	}
	policy, err := clientfloor.NewPolicy(builtin, minimums, message)
	if err != nil {
		c.minErr = fmt.Errorf("config.invalid: %s: %w", minName, err)
		return c
	}
	c.policy = policy
	return c
}

// readMinimums returns the operator minimums and the name of the setting
// that carried them, the variable when it holds a value and otherwise the
// config-file key, and records the source and the value as set on c.
func (c *clientFloorConfig) readMinimums(raw string, file yaml.Node) (map[string]string, string, error) {
	if raw != "" {
		c.minSource, c.minRaw = clientMinVersionsEnv, raw
		m, err := clientfloor.ParseMinimumList(raw)
		return m, clientMinVersionsEnv, err
	}
	if file.Kind != 0 {
		c.minSource, c.minRaw = fileSource(clientMinVersionsKey), fileMinimumsRaw(file)
	}
	m, err := fileClientMinimums(file)
	return m, clientFloorFileKeyPrefix + clientMinVersionsKey, err
}

// fileMinimumsRaw renders the client_min_versions node as config show prints
// an invalid value: the entries of a mapping as name=version, or the
// scalar's text.
func fileMinimumsRaw(n yaml.Node) string {
	if n.Kind != yaml.MappingNode {
		return n.Value
	}
	var parts []string
	for i := 0; i+1 < len(n.Content); i += 2 {
		parts = append(parts, n.Content[i].Value+"="+n.Content[i+1].Value)
	}
	return strings.Join(parts, ",")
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
			return nil, fmt.Errorf("line %d: client %q has an empty version", v.Line, k.Value)
		}
		if _, dup := out[k.Value]; dup {
			return nil, fmt.Errorf("line %d: client %q is listed twice", k.Line, k.Value)
		}
		out[k.Value] = v.Value
	}
	return out, nil
}

// isStringScalar reports whether n is a scalar YAML resolves to a string.
func isStringScalar(n *yaml.Node) bool {
	return n.Kind == yaml.ScalarNode && n.ShortTag() == "!!str"
}
