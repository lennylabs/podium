package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/lennylabs/podium/internal/clock"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/attest/ghactions"
	"github.com/lennylabs/podium/pkg/layer/source"
	"github.com/lennylabs/podium/pkg/lint"
	"github.com/lennylabs/podium/pkg/registry/filesystem"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/sign"
)

// attestCmd writes the §7.3.5 subjects of one layer for a signing tool, and
// dispatches the init, import, and check subcommands. A first argument of
// init, import, or check names the subcommand, so a <dir> of such a name is
// written ./init, ./import, or ./check.
//
//	podium attest [<dir>] [--root <subpath>] [--commit <rev>] [--out <dir>]
//	              [--max-subjects <n>] [--format checksums|statement] [--signed-time] [--public-key <file>]
//	podium attest init [<dir>] [--root <subpath>]... [--shared-workflow <owner>/<repo>] [--reusable] [--force]
//	podium attest import [<bundle-file>...] [--statement <file> --signature <file>]... [--dir <dir>]
//	              [--root <subpath>] [--commit <rev>] [--no-prune] [--public-key <file>]
//	podium attest check [<dir>] [--root <subpath>] [--commit <rev>] [--requirements <file>]
func attestCmd(args []string) int {
	ctx := context.Background()
	if len(args) > 0 {
		switch args[0] {
		case "init":
			return runAttestInit(ctx, args[1:], attestInitEnv{getenv: os.Getenv, apiBase: ghactions.APIBase, stdout: os.Stdout, stderr: os.Stderr})
		case "import":
			return runAttestImport(ctx, args[1:], os.Stdout, os.Stderr)
		case "check":
			return runAttestCheck(ctx, args[1:], os.Getenv, os.Stdout, os.Stderr)
		}
	}
	return runAttest(ctx, args, os.Stdout, os.Stderr)
}

// attestOptions are the parsed flags and operand of `podium attest`.
type attestOptions struct {
	dir         string
	root        string
	commit      string
	out         string
	maxSubjects int
	output      attest.Output
	// layerName is the layer subject name built from root.
	layerName string
	// signedTime adds the §4.7.11 signed-time subject of signedAt to each
	// file, and signedAt is the clock reading of the run.
	signedTime bool
	signedAt   time.Time
	// keyFile is --public-key, the key of a signer that signs outside
	// Podium, and key is the key read from it. Each statement file then
	// gains the files that signer signs.
	keyFile string
	key     *sign.AttestationPublicKey
}

// runAttest is attestCmd with its streams and context injected, under the
// real clock.
func runAttest(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return runAttestAt(ctx, clock.Real{}, args, stdout, stderr)
}

// runAttestAt is runAttest with the clock that --signed-time reads injected.
// It exits 2 on a usage error, 1 on a refusal or a failed write, and 0 once
// it wrote the files. Every refusal comes before the first file is removed
// or written, so a refused layer leaves --out as it was. The clock is read
// once, so every file of a run carries one signed time.
//
// Spec: §7.3.5, §4.7.11 (Key-based signers)
func runAttestAt(ctx context.Context, clk clock.Clock, args []string, stdout, stderr io.Writer) int {
	opts, code := parseAttestArgs(args, stderr)
	if code >= 0 {
		return code
	}
	if err := opts.readKey(); err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %s\n", oneLine(err.Error()))
		return 1
	}
	if opts.signedTime {
		opts.signedAt = clk.Now()
	}
	records, files, err := readAttestLayer(ctx, opts, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %s\n", oneLine(err.Error()))
		return 1
	}
	rendered, err := renderAttestFiles(ctx, opts, records, files, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %s\n", oneLine(err.Error()))
		return 1
	}
	if err := writeAttestFiles(opts, rendered, stdout); err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %s\n", oneLine(err.Error()))
		return 1
	}
	return 0
}

// parseAttestArgs parses args. It returns code -1 with the options when the
// command proceeds, and the exit code otherwise, having written the reason.
func parseAttestArgs(args []string, stderr io.Writer) (attestOptions, int) {
	flags := flag.NewFlagSet("attest", flag.ContinueOnError)
	setUsage(flags, "Write the subjects an author attestation of a layer signs.")
	flags.SetOutput(stderr)
	root := flags.String("root", "", "the layer's registered root below <dir>")
	commit := flags.String("commit", "", "read the layer from this commit's tree, as registry ingest reads a git layer")
	out := flags.String("out", ".", "directory the subject files are written to")
	maxSubjects := flags.Int("max-subjects", attest.DefaultMaxSubjects, "most subjects in one file, the layer subject included")
	format := flags.String("format", string(attest.FormatChecksums), "checksums|statement")
	predicateType := flags.String("predicate-type", "", "predicateType of the statement format (default "+attest.DefaultPredicateType+")")
	signedTime := flags.Bool("signed-time", false, "list the signed-time subject of this run in each file, for a signer that signs with a key")
	publicKey := flags.String("public-key", "", "file holding the PEM public key of a signer that signs outside Podium; writes the .pae and .mu files it signs")
	ops, err := parseOperands(flags, args)
	if err != nil {
		return attestOptions{}, parseExit(err)
	}
	// Spec: §7.3.5 (External signing) — --public-key adds the signed-time
	// subject, as --signed-time does.
	opts := attestOptions{dir: ".", commit: *commit, out: *out, maxSubjects: *maxSubjects,
		signedTime: *signedTime || *publicKey != "", keyFile: *publicKey}
	if len(ops) > 1 {
		_, _ = fmt.Fprintf(stderr, "error: podium attest takes at most one <dir>, got %d\n", len(ops))
		return opts, 2
	}
	if len(ops) == 1 {
		opts.dir = ops[0]
	}
	if opts.output.Format, err = attest.ParseFormat(*format); err != nil {
		_, _ = fmt.Fprintf(stderr, "error: --format: %s\n", oneLine(err.Error()))
		return opts, 2
	}
	if opts.maxSubjects < 2 {
		_, _ = fmt.Fprintf(stderr, "error: --max-subjects %d: %v\n", opts.maxSubjects, attest.ErrMaxSubjects)
		return opts, 2
	}
	if opts.keyFile != "" && opts.output.Format != attest.FormatStatement {
		_, _ = fmt.Fprintln(stderr, "error: --public-key applies to --format statement; a signer that signs outside Podium signs the statement's pre-authentication encoding")
		return opts, 2
	}
	if opts.signedTime && opts.maxSubjects < 3 {
		_, _ = fmt.Fprintf(stderr, "error: --max-subjects %d: %v\n", opts.maxSubjects, attest.ErrMaxSubjectsSignedTime)
		return opts, 2
	}
	if opts.root, opts.layerName, err = parseLayerRoot(*root); err != nil {
		_, _ = fmt.Fprintf(stderr, "error: --root: %s\n", oneLine(err.Error()))
		return opts, 2
	}
	if code := parsePredicateType(&opts, *predicateType, stderr); code >= 0 {
		return opts, code
	}
	return opts, -1
}

// readKey reads the --public-key file under the §4.7.11 public_key rules.
// A file that cannot be read or that the rules refuse fails the run before
// the layer is read, so --out stays as it was.
//
// Spec: §7.3.5 (External signing), §4.7.11 (Key-based signers)
func (opts *attestOptions) readKey() error {
	if opts.keyFile == "" {
		return nil
	}
	key, err := readAttestationKeyFile(opts.keyFile)
	if err != nil {
		return err
	}
	opts.key = &key
	return nil
}

// readAttestationKeyFile reads a --public-key file and parses it under the
// §4.7.11 public_key rules.
func readAttestationKeyFile(path string) (sign.AttestationPublicKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return sign.AttestationPublicKey{}, fmt.Errorf("read the --public-key file: %w", err)
	}
	key, err := sign.ParseAttestationPublicKey(string(raw))
	if err != nil {
		return sign.AttestationPublicKey{}, fmt.Errorf("--public-key %s: %w", path, err)
	}
	return key, nil
}

// parseLayerRoot applies the §7.3.5 --root rule and returns the root with
// its slashes trimmed and the layer subject name built from it.
//
// Spec: §4.7.6, §7.3.5
func parseLayerRoot(root string) (trimmed, layerName string, err error) {
	if trimmed, err = attest.CheckLayerRoot(root); err != nil {
		return "", "", err
	}
	layerName, err = attest.LayerSubjectName(trimmed)
	return trimmed, layerName, err
}

// errRootSegmentEntry reports a --root segment that is a symbolic link or
// an entry other than a directory.
var errRootSegmentEntry = errors.New("is a symbolic link or no directory; each segment of --root must be a directory below <dir>")

// checkRootSegments refuses a segment of root below dir that is a symbolic
// link or an entry other than a directory. A git layer's tree holds such a
// link as a link entry, so following it would read or write another layer.
// dir and its ancestors are not checked: a checkout can lie below a linked
// directory, such as /tmp on macOS. A missing segment is left to the
// caller, which reports a missing layer root.
//
// Spec: §7.3.5
func checkRootSegments(dir, root string) error {
	if root == "" {
		return nil
	}
	p := dir
	for _, seg := range strings.Split(root, "/") {
		p = filepath.Join(p, seg)
		info, err := os.Lstat(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil
		case err != nil:
			return fmt.Errorf("read %s: %w", p, err)
		case !info.IsDir():
			return fmt.Errorf("%s %w", p, errRootSegmentEntry)
		}
	}
	return nil
}

// parsePredicateType sets the predicate type of the statement format. It
// returns -1 when the value is usable, and 2, having written the reason, for a
// value that is not an absolute URI or one given with the checksums format,
// whose signing tool chooses the type.
//
// Spec: §7.3.5
func parsePredicateType(opts *attestOptions, value string, stderr io.Writer) int {
	if value == "" {
		return -1
	}
	if opts.output.Format != attest.FormatStatement {
		_, _ = fmt.Fprintln(stderr, "error: --predicate-type applies to --format statement; the tool that signs a checksums file chooses the predicate type")
		return 2
	}
	if err := attest.CheckPredicateType(value); err != nil {
		_, _ = fmt.Fprintf(stderr, "error: --predicate-type: %s\n", oneLine(err.Error()))
		return 2
	}
	opts.output.PredicateType = value
	return -1
}

// readAttestLayer walks the layer with the walk the registry applies to its
// source: the ingest walk of a git snapshot over the commit's tree with
// --commit, and the filesystem walk of a local layer over the directory
// without it. It returns every package discovery finds and the layer's tree.
//
// Spec: §4.7.6, §7.3.5
func readAttestLayer(ctx context.Context, opts attestOptions, stderr io.Writer) ([]filesystem.ArtifactRecord, fs.FS, error) {
	if opts.commit != "" {
		tree, err := source.OpenCommitTree(ctx, opts.dir, opts.commit, opts.root)
		if err != nil {
			return nil, nil, err
		}
		records, err := ingest.LayerRecords(tree.Files)
		if err != nil {
			return nil, nil, fmt.Errorf("walk commit %s: %w", tree.Commit, err)
		}
		return records, tree.Files, nil
	}
	if err := checkRootSegments(opts.dir, opts.root); err != nil {
		return nil, nil, err
	}
	layerPath, err := filepath.Abs(filepath.Join(opts.dir, filepath.FromSlash(opts.root)))
	if err != nil {
		return nil, nil, err
	}
	info, err := os.Stat(layerPath)
	if err != nil {
		return nil, nil, fmt.Errorf("layer root: %w", err)
	}
	if !info.IsDir() {
		return nil, nil, fmt.Errorf("layer root %s is not a directory", layerPath)
	}
	// Spec: §4.7.6 — a checkout can hold other bytes and paths than its
	// commit, and the registry digests a git layer from the commit.
	if source.IsGitWorkTree(layerPath) {
		_, _ = fmt.Fprintf(stderr, "warning: %s lies in a Git working tree; the subjects digest the files as checked out, and registry ingest of a git layer digests the commit's blobs, which line-ending and LFS filters, symbolic links, and case-insensitive paths can make differ; run with --commit HEAD to read the commit\n", oneLine(layerPath))
	}
	return filesystem.LayerRecords(filesystem.Layer{ID: filepath.Base(layerPath), Path: layerPath})
}

// renderAttestFiles writes the portable-name warnings, checks that every
// package has a subject name, and renders the subject files in memory. It
// returns an error, and renders nothing, for a package with no subject name,
// so no file of the run is written for a layer that cannot be attested. The
// warnings come first, so a run prints them whether or not it then refuses.
//
// Spec: §4.2, §4.7.6, §7.3.5
func renderAttestFiles(ctx context.Context, opts attestOptions, records []filesystem.ArtifactRecord, files fs.FS, stderr io.Writer) ([][]byte, error) {
	layer, content, err := attestLayerSubjects(ctx, opts.layerName, records, files, stderr)
	if err != nil {
		return nil, err
	}
	groups, err := subjectGroups(opts, layer, content.Subjects)
	if err != nil {
		return nil, err
	}
	rendered := make([][]byte, 0, len(groups))
	for _, g := range groups {
		var b bytes.Buffer
		if err := opts.output.Write(&b, g); err != nil {
			return nil, err
		}
		rendered = append(rendered, b.Bytes())
	}
	return rendered, nil
}

// subjectGroups divides the subjects into the files of the run, with the
// signed-time subject of the run after the layer subject of each file under
// --signed-time.
//
// Spec: §7.3.5, §4.7.11 (Key-based signers)
func subjectGroups(opts attestOptions, layer attest.Subject, artifacts []attest.Subject) ([][]attest.Subject, error) {
	if !opts.signedTime {
		return attest.SubjectFiles(layer, artifacts, opts.maxSubjects)
	}
	signedAt, err := attest.SignedTimeSubject(opts.signedAt, layer)
	if err != nil {
		return nil, err
	}
	return attest.SignedSubjectFiles(layer, signedAt, artifacts, opts.maxSubjects)
}

// attestLayerSubjects writes the portable-name warnings of records, checks
// that every package has a subject name, and returns the layer subject named
// layerName with the layer digest and the digest input, whose Subjects are
// the artifact subjects. The warnings come first, so a run prints them
// whether or not it then refuses. podium attest, attest import, and attest
// check read a layer through it.
//
// Spec: §4.2, §4.7.6, §7.3.5
func attestLayerSubjects(ctx context.Context, layerName string, records []filesystem.ArtifactRecord, files fs.FS, stderr io.Writer) (attest.Subject, attest.Layer, error) {
	for _, d := range (&lint.Linter{Rules: []lint.Rule{lint.NonPortableNameRule()}}).Lint(ctx, nil, records) {
		_, _ = fmt.Fprintf(stderr, "warning: %s: %s (%s)\n", oneLine(d.ArtifactID), oneLine(d.Message), d.Code)
	}
	for i := range records {
		if _, err := records[i].SubjectName(); err != nil {
			// The ID is the package's path relative to the layer root, and %q
			// writes every character the subject name rule excludes as an
			// escape.
			return attest.Subject{}, attest.Layer{}, fmt.Errorf("the package at %q has no subject name, so the layer cannot be attested: %w", records[i].ID, err)
		}
	}
	content, err := filesystem.LayerDigestInput(records, files)
	if err != nil {
		return attest.Subject{}, attest.Layer{}, err
	}
	return attest.Subject{Name: layerName, Digest: attest.LayerDigest(content), Digest2: attest.LayerDigest2(content)}, content, nil
}

// writeAttestFiles creates --out, removes the subject files an earlier run
// left there for the same layer subject, creates each rendered file under the
// lowest file number no entry holds, and prints each path it wrote.
//
// Spec: §7.3.5
func writeAttestFiles(opts attestOptions, rendered [][]byte, stdout io.Writer) error {
	if err := os.MkdirAll(opts.out, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", opts.out, err)
	}
	if err := removeEarlierAttestFiles(opts.out, opts.layerName); err != nil {
		return err
	}
	n := 0
	for _, b := range rendered {
		paths, err := createAttestFile(opts.out, opts.output.Format, &n, b, opts.key)
		if err != nil {
			return err
		}
		for _, p := range paths {
			_, _ = fmt.Fprintln(stdout, p)
		}
	}
	return nil
}

// createAttestFile writes b to a new file of format f in out, under the
// lowest number above *n whose name no entry holds, and advances *n to it. It
// creates the file exclusively, so a name that another run, a link, or any
// other entry holds is skipped rather than overwritten, and two runs that
// share out never write one file. With key, a statement file's number must
// also leave its .pae and .mu names free, and the files the external signer
// signs are written beside it. It returns the path of each file it wrote.
//
// Spec: §7.3.5
func createAttestFile(out string, f attest.Format, n *int, b []byte, key *sign.AttestationPublicKey) ([]string, error) {
	for {
		*n++
		names := []string{f.FileName(*n)}
		if f == attest.FormatStatement {
			pae, mu := attest.SigningFileNames(*n)
			if anyEntry(out, pae, mu) {
				continue
			}
			names = append(names, pae, mu)
		}
		contents := [][]byte{b}
		if key != nil {
			contents = append(contents, signingFiles(b, *key)...)
		}
		paths, err := createExclusive(out, names[:len(contents)], contents)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return paths, nil
	}
}

// signingFiles returns what a signer that signs outside Podium signs for a
// statement file of bytes b: its DSSE pre-authentication encoding and, for
// an ML-DSA-87 key, the FIPS 204 external mu of that encoding under the key.
//
// Spec: §7.3.5 (External signing)
func signingFiles(b []byte, key sign.AttestationPublicKey) [][]byte {
	pae := sign.StatementPAE(b)
	if pk := key.MLDSAPublicKey(); pk != nil {
		return [][]byte{pae, sign.ExternalMu(pk, pae)}
	}
	return [][]byte{pae}
}

// anyEntry reports whether out holds an entry of any of names.
func anyEntry(out string, names ...string) bool {
	for _, name := range names {
		if _, err := os.Lstat(filepath.Join(out, name)); !errors.Is(err, fs.ErrNotExist) {
			return true
		}
	}
	return false
}

// createExclusive creates each named file in out exclusively and writes its
// contents. When a name is taken, it removes the files it created in this
// call and returns an error wrapping fs.ErrExist, so the caller moves to the
// next number.
func createExclusive(out string, names []string, contents [][]byte) ([]string, error) {
	var paths []string
	for i, name := range names {
		p := filepath.Join(out, name)
		file, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			// A name taken after anyEntry looked, by another run, leaves
			// this number to that run.
			for _, done := range paths {
				_ = os.Remove(done)
			}
			if errors.Is(err, fs.ErrExist) {
				return nil, err
			}
			return nil, fmt.Errorf("create %s: %w", p, err)
		}
		_, werr := file.Write(contents[i])
		if cerr := file.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			return nil, fmt.Errorf("write %s: %w", p, werr)
		}
		paths = append(paths, p)
	}
	return paths, nil
}

// removeEarlierAttestFiles removes each regular subject file in out whose
// first subject is layerName, which an earlier run for the same layer wrote.
// A file for another layer subject, such as the files of another layer root
// that shares out, stays, and so does an entry it cannot read or attribute,
// because removing it could drop another run's subjects. An entry that is not
// a regular file stays unread: a named pipe would block the read, and a link
// to a device would feed it without end.
//
// Spec: §7.3.5
func removeEarlierAttestFiles(out, layerName string) error {
	entries, err := os.ReadDir(out)
	if err != nil {
		return fmt.Errorf("read %s: %w", out, err)
	}
	for _, e := range entries {
		f, ok := attest.OutputFileFormat(e.Name())
		if !ok {
			continue
		}
		p := filepath.Join(out, e.Name())
		if name, ok := readFirstSubject(p, f); !ok || name != layerName {
			continue
		}
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove an earlier subject file: %w", err)
		}
		if err := removeSigningFiles(out, e.Name()); err != nil {
			return err
		}
	}
	return nil
}

// removeSigningFiles removes the .pae and .mu files that belong to the
// statement file named name, when they are regular files. An entry of
// another kind stays, and keeps its number from a later statement file.
//
// Spec: §7.3.5 (External signing)
func removeSigningFiles(out, name string) error {
	n, ok := attest.StatementFileNumber(name)
	if !ok {
		return nil
	}
	pae, mu := attest.SigningFileNames(n)
	for _, companion := range []string{pae, mu} {
		p := filepath.Join(out, companion)
		info, err := os.Lstat(p)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove an earlier signing file: %w", err)
		}
	}
	return nil
}

// readFirstSubject returns the first subject name of the subject file at p,
// reading at most attest.FirstSubjectReadLimit bytes, and false when p is not
// a regular file or does not read as a subject file. It checks the entry with
// Lstat before it opens it, opens it without blocking, and checks that the
// open file is the same regular file, so an entry swapped for a pipe or a link
// between the two steps is not read either.
func readFirstSubject(p string, f attest.Format) (string, bool) {
	before, err := os.Lstat(p)
	if err != nil || !before.Mode().IsRegular() {
		return "", false
	}
	file, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", false
	}
	defer func() { _ = file.Close() }()
	after, err := file.Stat()
	// This branch runs only when the entry is replaced between Lstat and
	// open, a race no test arranges deterministically.
	if err != nil || !after.Mode().IsRegular() || !os.SameFile(before, after) {
		return "", false
	}
	return attest.FirstSubjectName(f, file)
}

// oneLine writes each control character and line or paragraph separator of s
// as a \u escape, so a message that quotes a path from the tree stays on one
// line of the output.
func oneLine(s string) string {
	if !strings.ContainsFunc(s, breaksLine) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if breaksLine(r) {
			_, _ = fmt.Fprintf(&b, `\u%04x`, r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// breaksLine reports whether r is a control character or a Unicode line or
// paragraph separator.
func breaksLine(r rune) bool {
	return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
}
