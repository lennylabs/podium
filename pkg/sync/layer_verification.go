package sync

import (
	"errors"
	"fmt"
	stdsync "sync"

	"gopkg.in/yaml.v3"

	"github.com/lennylabs/podium/internal/yamlsafe"
)

// RequireLayerVerificationEnv is the environment variable of the §4.7.10
// layer verification setting.
const RequireLayerVerificationEnv = "PODIUM_REQUIRE_LAYER_VERIFICATION"

// requireLayerVerificationKey names the sync.yaml key in messages.
const requireLayerVerificationKey = "defaults.require_layer_verification"

// ErrInvalidLayerVerification reports a value of the layer verification
// setting other than true and false.
var ErrInvalidLayerVerification = errors.New("the layer verification setting must be true | false")

// ParseLayerVerification reads one source of the §4.7.10 layer verification
// setting. The values are true and false. The empty string counts as unset,
// which set reports as false, and every other value is an error that names
// the value and source, so a consumer fails its resolution rather than
// reading a mistyped value as either setting.
//
// Spec: §4.7.10 (Layer verification setting)
func ParseLayerVerification(value, source string) (required, set bool, err error) {
	switch value {
	case "":
		return false, false, nil
	case "true":
		return true, true, nil
	case "false":
		return false, true, nil
	}
	return false, false, fmt.Errorf("%w, got %q from %s", ErrInvalidLayerVerification, value, source)
}

// layerVerificationNode reads defaults.require_layer_verification from the
// undecoded node of one sync.yaml. A file that does not hold the key, and a
// key that holds null or the empty string, leave the setting unset. A YAML
// boolean is its value, and a string reads by ParseLayerVerification, so a
// quoted "true" is true and every other scalar, sequence, or mapping is an
// error that names the file.
//
// Spec: §4.7.10 (Layer verification setting), §7.5.2
func layerVerificationNode(n yaml.Node, path string) (required, set bool, err error) {
	source := requireLayerVerificationKey + " in " + path
	switch {
	case n.Kind == 0:
		return false, false, nil
	case n.Kind != yaml.ScalarNode:
		return false, false, fmt.Errorf("%w, got a YAML %s from %s", ErrInvalidLayerVerification, nodeKindName(n.Kind), source)
	case n.ShortTag() == "!!null":
		return false, false, nil
	case n.ShortTag() == "!!bool":
		var b bool
		if derr := yamlsafe.Decode(&n, &b); derr != nil {
			return false, false, fmt.Errorf("%w, got %q from %s", ErrInvalidLayerVerification, n.Value, source)
		}
		return b, true, nil
	case n.ShortTag() == "!!str":
		return ParseLayerVerification(n.Value, source)
	}
	return false, false, fmt.Errorf("%w, got %q from %s", ErrInvalidLayerVerification, n.Value, source)
}

// nodeKindName names a non-scalar YAML node kind in a message.
func nodeKindName(k yaml.Kind) string {
	switch k {
	case yaml.SequenceNode:
		return "sequence"
	case yaml.MappingNode:
		return "mapping"
	}
	return "alias"
}

// LayerVerificationSetting resolves defaults.require_layer_verification
// across the §7.5.2 file scopes, discovered as for defaults.verify_signatures:
// the workspace's .podium/sync.local.yaml, its .podium/sync.yaml, and then
// <home>/.podium/sync.yaml. The first file that sets the key decides. A file
// that is absent or does not decode contributes nothing, as it does for
// defaults.verify_signatures. path names the file that decided, empty when
// no file sets the key.
//
// Spec: §4.7.10 (Layer verification setting), §7.5.2
func LayerVerificationSetting(cwd, home string) (required, set bool, path string, err error) {
	for _, p := range verifySignaturesScopes(cwd, home) {
		cfg, rerr := ReadConfigFile(p)
		if rerr != nil || cfg == nil {
			continue
		}
		required, set, err = layerVerificationNode(cfg.Defaults.RequireLayerVerification, p)
		if err != nil {
			return false, false, "", err
		}
		if set {
			return required, true, p, nil
		}
	}
	return false, false, "", nil
}

// ResolveLayerVerification resolves a consumer's §4.7.10 layer verification
// setting below its own explicit configuration: a non-empty envValue
// (PODIUM_REQUIRE_LAYER_VERIFICATION, or a value a higher-precedence source
// already set), then defaults.require_layer_verification across the §7.5.2
// scopes, then false. An invalid value at any source is an error, never a
// fall-through to the next source.
//
// Spec: §4.7.10 (Layer verification setting), §7.5.2
func ResolveLayerVerification(envValue, cwd, home string) (bool, error) {
	required, set, err := ParseLayerVerification(envValue, RequireLayerVerificationEnv)
	if err != nil || set {
		return required, err
	}
	required, _, _, err = LayerVerificationSetting(cwd, home)
	return required, err
}

// LayerVerificationFunc returns the layer verification setting a
// server-source sync applies. The sync entry points receive it through their
// options and call it beside the delivery check, before the first request to
// a server source.
type LayerVerificationFunc func() (bool, error)

// NewLayerVerificationFunc returns a LayerVerificationFunc that resolves the
// setting through ResolveLayerVerification on its first call and returns that
// result on every later call, so one invocation resolves once. Building it
// reads nothing. A resolution failure is returned as a *DeliveryConfigError,
// which the CLI maps to exit status 2, as for an invalid signature policy.
//
// Spec: §4.7.10 (Layer verification setting), §7.5
func NewLayerVerificationFunc(startDir, home string, getenv func(string) string) LayerVerificationFunc {
	var (
		once     stdsync.Once
		required bool
		err      error
	)
	return func() (bool, error) {
		once.Do(func() {
			r, rerr := ResolveLayerVerification(getenv(RequireLayerVerificationEnv), startDir, home)
			if rerr != nil {
				err = &DeliveryConfigError{Err: rerr}
				return
			}
			required = r
		})
		return required, err
	}
}

// layerVerification resolves f, reading a nil f as false: a caller that
// passes none has not configured the setting, whose default is false.
func layerVerification(f LayerVerificationFunc) (bool, error) {
	if f == nil {
		return false, nil
	}
	return f()
}
