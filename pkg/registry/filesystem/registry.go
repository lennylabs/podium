// Package filesystem implements the filesystem-source registry
// described in spec §13.11. A directory becomes a registry;
// subdirectories optionally become layers depending on the
// .registry-config dispatch (§13.11.1, §13.10 --layer-path modes).
package filesystem

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/lennylabs/podium/internal/yamlsafe"
	"github.com/lennylabs/podium/pkg/layer/layerid"
)

// Errors returned by Open. Tests assert against them via errors.Is. Codes
// align with the canonical error namespace in spec §6.10.
var (
	// ErrConfigMissing signals that the configured path does not exist.
	ErrConfigMissing = errors.New("filesystem: registry path does not exist")
	// ErrConfigInvalid signals a malformed .registry-config file.
	// Maps to config.invalid in §6.10.
	ErrConfigInvalid = errors.New("filesystem: invalid .registry-config")
	// ErrLayerPathAmbiguous signals that .registry-config sets
	// multi_layer: true but manifest files appear at the top level.
	// The message leads with the config.layer_path_ambiguous code so the
	// §13.10 startup refusal surfaces the documented code verbatim to
	// operators and tooling, not only an English description.
	ErrLayerPathAmbiguous = errors.New("config.layer_path_ambiguous: multi_layer: true but manifest files are present at the top level")
	// ErrLayerID signals a layer directory whose §4.6 derived ID is empty
	// or the reserved ID, or two layer directories whose derived IDs are
	// equal. The message leads with config.invalid, the code §4.6 names.
	ErrLayerID = errors.New("config.invalid: layer directory names derive no distinct layer ID")
)

// Mode is the dispatch result for a filesystem registry path.
type Mode int

// Mode values per §13.10 ("--layer-path modes") and §13.11.1.
const (
	// ModeSingleLayer is the default: <path> is one local-source layer
	// rooted at the path. Triggered when .registry-config is absent or
	// sets multi_layer: false.
	ModeSingleLayer Mode = iota
	// ModeMultiLayer is the filesystem-registry root mode: each
	// subdirectory of <path> is a separate local-source layer.
	// Triggered by .registry-config with multi_layer: true.
	ModeMultiLayer
)

// String returns "single-layer" / "multi-layer".
func (m Mode) String() string {
	switch m {
	case ModeSingleLayer:
		return "single-layer"
	case ModeMultiLayer:
		return "multi-layer"
	default:
		return fmt.Sprintf("Mode(%d)", int(m))
	}
}

// Config is the parsed .registry-config file (§13.11.1).
type Config struct {
	MultiLayer bool     `yaml:"multi_layer"`
	LayerOrder []string `yaml:"layer_order,omitempty"`
}

// Layer is a single local-source layer in a filesystem registry.
type Layer struct {
	// ID is the layer identifier: the §4.6 derived ID of the subdirectory's
	// basename in multi-layer mode, or of the registry path's basename in
	// single-layer mode. OpenOverlay keeps the directory name.
	ID string
	// Path is the absolute filesystem path to the layer's root.
	Path string
	// Visibility is the §4.6 visibility declared in the layer's optional
	// .layer-config file. HasVisibility reports whether such a file was
	// present. A server bootstrap applies its own default when the layer
	// declares no visibility, meaning either no file or a present file
	// whose visibility block is empty.
	Visibility    Visibility
	HasVisibility bool
}

// Registry is an opened filesystem registry: the dispatched mode plus the
// ordered layer list.
type Registry struct {
	Mode   Mode
	Path   string
	Layers []Layer
	Config Config
}

// configFileName is the filename for the per-registry config (§13.11.1).
const configFileName = ".registry-config"

// manifestFileNames are the filenames that signal "manifest is here" (§4.3,
// §4.5.1). Their presence at the top level of a multi_layer: true root
// triggers ErrLayerPathAmbiguous (§13.10).
var manifestFileNames = []string{
	"ARTIFACT.md",
	"SKILL.md",
	"DOMAIN.md",
}

// Open opens the filesystem registry rooted at path, dispatches between
// single-layer and multi-layer mode per §13.10 / §13.11.1, and returns the
// resolved layer list. The dispatch logic:
//
//  1. If <path> does not exist, return ErrConfigMissing.
//  2. If <path>/.registry-config is missing or sets multi_layer: false,
//     return ModeSingleLayer with one layer rooted at <path>.
//  3. If <path>/.registry-config sets multi_layer: true, every subdirectory
//     of <path> becomes a layer; ordering follows layer_order: when set,
//     alphabetical otherwise. If a manifest file appears at the top level,
//     return ErrLayerPathAmbiguous.
//
// Each layer's ID is the §4.6 derived ID of its directory name. A name whose
// derived ID is empty or the reserved ID, and two layer directories whose
// derived IDs are equal, return ErrLayerID.
func Open(path string) (*Registry, error) {
	return open(path, deriveStrict)
}

// OpenOverlay opens the §6.4 workspace local overlay at path with Open's
// dispatch. The overlay is no registry layer and has no layer ID (§6.4), so
// each layer keeps its directory name as its ID, which only names the layer
// in messages, and no derivation refuses it: a workspace whose overlay sits
// at .podium/overlay/ has a directory name equal to the reserved ID.
func OpenOverlay(path string) (*Registry, error) {
	return open(path, deriveNone)
}

// OpenForLint opens the directory at path for `podium lint`, which §4.6
// names no refusal of a directory name for: each layer takes the derived ID
// of its directory name where that ID exists and no other layer directory
// derives it, and keeps its directory name otherwise, so lint runs on the
// workspace overlay, whose directory name is the reserved ID, and on a
// directory whose name derives no ID.
//
// Spec: §4.6 (Layer IDs), §7.3.1 (podium lint output)
func OpenForLint(path string) (*Registry, error) {
	return open(path, deriveLenient)
}

// deriveMode selects how open turns directory names into layer IDs.
type deriveMode int

const (
	// deriveStrict derives every ID and refuses one that cannot be derived.
	deriveStrict deriveMode = iota
	// deriveLenient derives where it can and keeps the name otherwise.
	deriveLenient
	// deriveNone keeps every directory name.
	deriveNone
)

// CheckRoot makes the refusals of Open that the path alone decides: a path
// that does not exist, and one that is not a directory. It reads nothing
// beneath the path, so the registry makes them before any side effect of its
// start (§13.12). An error is the one Open returns for the same path.
//
// Spec: §13.10 (--layer-path modes), §13.12
func CheckRoot(path string) error {
	_, err := checkedRoot(path)
	return err
}

// checkedRoot returns the absolute form of path once CheckRoot's checks pass.
func checkedRoot(path string) (string, error) {
	// filepath.Abs fails only when the working directory cannot be read.
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("%w: %s", ErrConfigMissing, abs)
		}
		return "", err
	}
	if !st.IsDir() {
		return "", fmt.Errorf("%w: not a directory: %s", ErrConfigMissing, abs)
	}
	return abs, nil
}

func open(path string, mode deriveMode) (*Registry, error) {
	abs, err := checkedRoot(path)
	if err != nil {
		return nil, err
	}

	cfg, hasCfg, err := readConfig(abs)
	if err != nil {
		return nil, err
	}
	var reg *Registry
	if !hasCfg || !cfg.MultiLayer {
		reg, err = openSingleLayer(abs, cfg)
	} else {
		reg, err = openMultiLayer(abs, cfg)
	}
	if err != nil || mode == deriveNone {
		return reg, err
	}
	if mode == deriveLenient {
		deriveLayerIDsLenient(reg.Layers)
		return reg, nil
	}
	if err := deriveLayerIDs(reg.Layers); err != nil {
		return nil, err
	}
	return reg, nil
}

// deriveLayerIDsLenient replaces each layer's directory name with its §4.6
// derived ID where the name derives one that no other layer directory
// derives, and leaves the other names as they are.
func deriveLayerIDsLenient(layers []Layer) {
	ids := make([]string, len(layers))
	count := map[string]int{}
	for i := range layers {
		if id, err := layerid.Derive(layers[i].ID); err == nil {
			ids[i] = id
			count[id]++
		}
	}
	for i := range layers {
		if ids[i] != "" && count[ids[i]] == 1 {
			layers[i].ID = ids[i]
		}
	}
}

// deriveLayerIDs replaces each layer's directory name with its §4.6 derived
// ID, and refuses a name that derives no usable ID and two names that derive
// one ID.
//
// Spec: §4.6 (Layer IDs), §13.10, §13.11.1
func deriveLayerIDs(layers []Layer) error {
	byID := map[string]string{}
	for i := range layers {
		name := layers[i].ID
		id, err := layerid.Derive(name)
		if err != nil {
			return fmt.Errorf("%w: directory %s: %v", ErrLayerID, layerid.Quote(name), err)
		}
		if other, dup := byID[id]; dup {
			return fmt.Errorf("%w: directories %s and %s both derive the layer ID %s", ErrLayerID, layerid.Quote(other), layerid.Quote(name), id)
		}
		byID[id] = name
		layers[i].ID = id
	}
	return nil
}

func readConfig(root string) (Config, bool, error) {
	data, err := os.ReadFile(filepath.Join(root, configFileName))
	if err != nil {
		if os.IsNotExist(err) {
			return Config{}, false, nil
		}
		return Config{}, false, err
	}
	var cfg Config
	if err := yamlsafe.Unmarshal(data, &cfg); err != nil {
		return Config{}, false, fmt.Errorf("%w: %v", ErrConfigInvalid, err)
	}
	return cfg, true, nil
}

func openSingleLayer(root string, cfg Config) (*Registry, error) {
	id := filepath.Base(root)
	vis, has, err := readLayerVisibility(root)
	if err != nil {
		return nil, err
	}
	return &Registry{
		Mode:   ModeSingleLayer,
		Path:   root,
		Config: cfg,
		Layers: []Layer{{ID: id, Path: root, Visibility: vis, HasVisibility: has}},
	}, nil
}

func openMultiLayer(root string, cfg Config) (*Registry, error) {
	if err := assertNoTopLevelManifests(root); err != nil {
		return nil, err
	}
	subdirs, err := listSubdirs(root)
	if err != nil {
		return nil, err
	}
	ordered, err := orderLayers(subdirs, cfg.LayerOrder)
	if err != nil {
		return nil, err
	}
	layers := make([]Layer, 0, len(ordered))
	for _, name := range ordered {
		dir := filepath.Join(root, name)
		vis, has, err := readLayerVisibility(dir)
		if err != nil {
			return nil, err
		}
		layers = append(layers, Layer{
			ID:            name,
			Path:          dir,
			Visibility:    vis,
			HasVisibility: has,
		})
	}
	return &Registry{
		Mode:   ModeMultiLayer,
		Path:   root,
		Config: cfg,
		Layers: layers,
	}, nil
}

func assertNoTopLevelManifests(root string) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	var found []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		for _, name := range manifestFileNames {
			if strings.EqualFold(e.Name(), name) {
				found = append(found, e.Name())
			}
		}
	}
	if len(found) > 0 {
		return fmt.Errorf("%w: top-level manifest(s): %s", ErrLayerPathAmbiguous, strings.Join(found, ", "))
	}
	return nil
}

func listSubdirs(root string) ([]string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		// Skip dotfile / dot-directory entries (e.g., .git).
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out, nil
}

// orderLayers respects layer_order: when set; everything else falls in
// alphabetical order after the explicit list. Layers in layer_order: that
// don't exist on disk are silently dropped (a future phase's lint surfaces
// them as warnings).
func orderLayers(subdirs, explicit []string) ([]string, error) {
	if len(explicit) == 0 {
		return subdirs, nil
	}
	have := map[string]bool{}
	for _, s := range subdirs {
		have[s] = true
	}
	seen := map[string]bool{}
	var out []string
	for _, name := range explicit {
		if !have[name] {
			continue
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	for _, s := range subdirs {
		if !seen[s] {
			out = append(out, s)
		}
	}
	return out, nil
}
