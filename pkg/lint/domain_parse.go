package lint

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/registry/filesystem"
)

// DomainUnparseableCode is the code of the warning on a DOMAIN.md that does
// not parse.
//
// Spec: §4.5.1 (A DOMAIN.md that does not parse)
const DomainUnparseableCode = "lint.domain_unparseable"

// DomainUnparseable returns the §4.5.1 warning for the DOMAIN.md of the
// domain at path whose bytes are raw, and false when the file parses. Ingest
// reports it among a cycle's advisories and `podium lint` among its
// diagnostics, so an author learns that the registry hides the folder rather
// than finding the subtree missing from enumeration. The warning blocks no
// artifact.
//
// Spec: §4.5.1 (A DOMAIN.md that does not parse), §7.3.1
func DomainUnparseable(path string, raw []byte) (Diagnostic, bool) {
	_, err := manifest.ParseDomain(raw)
	if err == nil {
		return Diagnostic{}, false
	}
	return Diagnostic{
		ArtifactID: path,
		Code:       DomainUnparseableCode,
		Severity:   SeverityWarning,
		Message: fmt.Sprintf("DOMAIN.md of %q does not parse (%v); the registry hides the folder and its subtree "+
			"from load_domain and search_domains as if it set unlisted: true until the file parses", path, err),
	}, true
}

// DomainUnknownFieldCode is the code of the warning on a DOMAIN.md that
// parses and carries a frontmatter key §4.5.1 does not define.
//
// Spec: §4.5.1 (A DOMAIN.md that does not parse)
const DomainUnknownFieldCode = "lint.domain_unknown_field"

// DomainUnknownFields returns the §4.5.1 warning for a DOMAIN.md that parses
// and carries keys the section does not define, and false otherwise. A
// misspelled key such as Unlisted parses and sets nothing, so a folder its
// author meant to hide stays listed; the warning names the key so the author
// finds the typo.
//
// Spec: §4.5.1 (A DOMAIN.md that does not parse), §7.3.1
func DomainUnknownFields(path string, raw []byte) (Diagnostic, bool) {
	keys := manifest.DomainUnknownFields(raw)
	if len(keys) == 0 {
		return Diagnostic{}, false
	}
	return Diagnostic{
		ArtifactID: path,
		Code:       DomainUnknownFieldCode,
		Severity:   SeverityWarning,
		Message: fmt.Sprintf("DOMAIN.md of %q sets %s, which DOMAIN.md does not define; the key sets nothing, "+
			"so check its spelling", path, strings.Join(keys, ", ")),
	}, true
}

// ruleDomainUnknownFields reports DomainUnknownFields for each DOMAIN.md of a
// filesystem registry that ingest would store, as ruleDomainUnparseable does.
//
// Spec: §4.5.1 (A DOMAIN.md that does not parse), §7.3.1 (podium lint output)
type ruleDomainUnknownFields struct{}

func (ruleDomainUnknownFields) Code() string { return DomainUnknownFieldCode }

func (ruleDomainUnknownFields) Check(ctx context.Context, reg *filesystem.Registry, _ []filesystem.ArtifactRecord) []Diagnostic {
	return domainDiagnostics(ctx, reg, DomainUnknownFields)
}

// ruleDomainUnparseable reports DomainUnparseable for each DOMAIN.md of a
// filesystem registry that ingest would store: one below the layer root and
// under no directory whose name begins with a dot. Ingest lints with a nil
// registry and reports the warning from its own domain walk instead.
//
// Spec: §4.5.1 (A DOMAIN.md that does not parse), §7.3.1 (podium lint output)
type ruleDomainUnparseable struct{}

func (ruleDomainUnparseable) Code() string { return DomainUnparseableCode }

func (ruleDomainUnparseable) Check(ctx context.Context, reg *filesystem.Registry, _ []filesystem.ArtifactRecord) []Diagnostic {
	return domainDiagnostics(ctx, reg, DomainUnparseable)
}

// domainCheck is a per-file DOMAIN.md check: the diagnostic for the domain at
// path whose bytes are raw, and whether there is one.
type domainCheck func(path string, raw []byte) (Diagnostic, bool)

// domainDiagnostics runs check over every DOMAIN.md of every layer of reg
// that ingest would store, and returns nothing for a nil registry, which is
// how ingest lints; ingest runs the checks from its own domain walk.
func domainDiagnostics(ctx context.Context, reg *filesystem.Registry, check domainCheck) []Diagnostic {
	if reg == nil {
		return nil
	}
	var out []Diagnostic
	for _, layer := range reg.Layers {
		if ctx.Err() != nil {
			break
		}
		out = append(out, domainDiagnosticsInLayer(layer.Path, check)...)
	}
	return out
}

// domainDiagnosticsInLayer walks the layer rooted at root, through a
// symbolic link when root is one, and returns check's diagnostic for each
// DOMAIN.md below the root and under no dot-prefixed directory.
func domainDiagnosticsInLayer(root string, check domainCheck) []Diagnostic {
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	var out []Diagnostic
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if p != root && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		dir := filepath.Dir(p)
		if d.Name() != "DOMAIN.md" || dir == root {
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(root, dir)
		if err != nil {
			return nil
		}
		if diag, bad := check(filepath.ToSlash(rel), raw); bad {
			out = append(out, diag)
		}
		return nil
	})
	return out
}
