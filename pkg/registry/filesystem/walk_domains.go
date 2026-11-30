package filesystem

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/lennylabs/podium/pkg/manifest"
)

// DomainRecord is one DOMAIN.md discovered under a layer's tree, with its
// canonical domain path (the directory relative to the layer root,
// slash-separated; "" for a root-level DOMAIN.md), the containing layer, the
// parsed Domain, and the raw bytes. ParseErr is the reason a DOMAIN.md does
// not parse; Domain then sets unlisted: true and nothing else (§4.5.1).
//
// spec: §4.5.1 / §6.4 — the workspace overlay carries DOMAIN.md files that
// merge as the highest-precedence layer in the caller's effective view. The
// artifact walk (Walk) deliberately skips DOMAIN.md; this walk surfaces them
// so a consumer that exposes load_domain can apply the §4.5.4 client-side
// merge.
type DomainRecord struct {
	Path   string
	Layer  Layer
	Domain *manifest.Domain
	Raw    []byte
	// ParseErr is non-nil for a DOMAIN.md that does not parse, so a consumer
	// can warn about the file it reads as unlisted.
	ParseErr error
}

// WalkDomains walks every layer in r and returns the discovered DOMAIN.md
// records in a stable order: layer order first, alphabetical domain path
// within each layer. A DOMAIN.md whose frontmatter fails to parse is read as
// one that sets unlisted: true and nothing else, with ParseErr set, as the
// registry reads a stored one (§4.5.1), so a folder its author meant to hide
// stays hidden. Unlike Walk, the root-level DOMAIN.md (path "") is retained: a
// domain path may be empty, even though an artifact ID may not.
func (r *Registry) WalkDomains() ([]DomainRecord, error) {
	var all []DomainRecord
	for _, layer := range r.Layers {
		recs, err := walkLayerDomains(layer)
		if err != nil {
			return nil, err
		}
		all = append(all, recs...)
	}
	return all, nil
}

// walkLayerDomains reads the layer through its resolved root (layerRoot), as
// walkLayer does, so a layer path that is a symbolic link yields its domains
// together with its packages.
func walkLayerDomains(layer Layer) ([]DomainRecord, error) {
	root, err := layerRoot(layer)
	if err != nil {
		return nil, err
	}
	var records []DomainRecord
	walkErr := filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") && path != root {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() != "DOMAIN.md" {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		// Spec: §4.5.1 (A DOMAIN.md that does not parse) — fail closed: the
		// folder is hidden rather than listed, and the record says why.
		dom, perr := manifest.ParseDomain(data)
		if perr != nil {
			dom = &manifest.Domain{Unlisted: true}
		}
		rel, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		key := filepath.ToSlash(rel)
		if key == "." {
			key = ""
		}
		records = append(records, DomainRecord{
			Path:     key,
			Layer:    layer,
			Domain:   dom,
			Raw:      data,
			ParseErr: perr,
		})
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}
	sort.Slice(records, func(i, j int) bool { return records[i].Path < records[j].Path })
	return records, nil
}
