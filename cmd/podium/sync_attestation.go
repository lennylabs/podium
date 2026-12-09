package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	stdsync "sync"
	"time"

	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/sync"
)

// The §13.12 settings of the consumer trust policy of podium sync and
// podium verify (§7.5 Author attestation).
const (
	attestPolicyEnv     = "PODIUM_ATTESTATION_POLICY"
	attestPolicyFileEnv = "PODIUM_ATTESTATION_POLICY_FILE"
)

// syncConfigLoadExit reports a failed load of the sync.yaml scopes for
// podium sync and returns its exit status. A file that does not parse,
// decode, or pass the anchor refusal is a file that loads for no consumer of
// its defaults.attestation block, so it refuses the invocation with
// config.attestation_policy_unavailable and status 2. Any other load failure,
// such as a listing_budgets value of the wrong YAML type, exits 1.
//
// Spec: §7.5.2 (defaults.attestation, YAML anchors and aliases, listing_budgets)
func syncConfigLoadExit(err error) int {
	var pe *sync.ConfigFileError
	if errors.As(err, &pe) {
		fmt.Fprintf(os.Stderr, "error: %s: %v\n", attest.CodePolicyUnavailable, err)
		return 2
	}
	fmt.Fprintf(os.Stderr, "error: %v\n", err)
	return 1
}

// syncAttestationInputs are the settings and paths a podium sync or podium
// verify invocation builds its consumer trust policy from.
type syncAttestationInputs struct {
	ctx    context.Context
	getenv func(string) string
	// cwd resolves a relative PODIUM_ATTESTATION_POLICY_FILE, and startDir
	// is where the workspace sync.yaml files are discovered.
	cwd, startDir string
	// home locates ~/.podium/sync.yaml and the root copy; empty skips both.
	home string
	// machine selects the machine file and the owners its check trusts.
	// The zero value is the platform file under the production check.
	machine sync.MachineFileOptions
	stderr  io.Writer
	now     time.Time
}

// newSyncAttestation builds the memoized §4.7.11 consumer trust policy
// loader of one podium sync invocation, the attestation counterpart of
// newSyncDeliveryCheck. Building it reads nothing; pkg/sync calls it at the
// start of a load, so it loads once however many targets, watch cycles, or
// override steps the invocation runs.
//
// Spec: §7.5 (Author attestation)
func newSyncAttestation(startDir string) sync.AttestationFunc {
	home, _ := os.UserHomeDir()
	in := syncAttestationInputs{ctx: context.Background(), getenv: os.Getenv, cwd: workingDir(),
		startDir: startDir, home: home, stderr: os.Stderr}
	var (
		once stdsync.Once
		att  *sync.Attestation
		err  error
	)
	return func() (*sync.Attestation, error) {
		once.Do(func() {
			in.now = time.Now()
			att, err = loadSyncAttestation(in)
		})
		return att, err
	}
}

// reportAttestationConfigError prints err as prefix + "error: <message>" and
// returns true when err is a failure to load the consumer trust policy.
func reportAttestationConfigError(err error, prefix string) bool {
	var cfgErr *sync.AttestationConfigError
	if !errors.As(err, &cfgErr) {
		return false
	}
	fmt.Fprintf(os.Stderr, "%serror: %v\n", prefix, cfgErr)
	return true
}

// policyUnavailable is a config.attestation_policy_unavailable error.
func policyUnavailable(format string, args ...any) error {
	return fmt.Errorf("%s: %s", attest.CodePolicyUnavailable, fmt.Sprintf(format, args...))
}

// syncPolicyBuilder accumulates the sources of the policy and the
// public-good roots their files verify under.
type syncPolicyBuilder struct {
	in       syncAttestationInputs
	settings rootSettings
	// maxAgeSet reports that the environment sets the maximum age, which
	// then applies to every rule.
	maxAgeSet bool
	// refreshed is the public-good root the invocation refreshes through
	// TUF, built when a file first needs it.
	refreshed *sign.TUFAttestationRoot
	envRoot   *sign.AttestationInstance
	sources   []attest.Source
}

// loadSyncAttestation builds the consumer trust policy of podium sync from
// its sources (§7.5 Author attestation): the environment and the user's
// ~/.podium/sync.yaml, which are user sources, and the workspace sync.yaml
// and sync.local.yaml, which are repository sources. Every failure is a
// config.attestation_policy_unavailable error.
//
// Spec: §7.5 (Author attestation), §4.7.11 (Policy sources, Trusted roots of
// a consumer, Policy load)
func loadSyncAttestation(in syncAttestationInputs) (*sync.Attestation, error) {
	limits, err := attest.ReadLimits(in.getenv)
	if err != nil {
		return nil, policyUnavailable("%v", err)
	}
	settings, err := readRootSettings(in.getenv)
	if err != nil {
		return nil, policyUnavailable("%v", err)
	}
	b := &syncPolicyBuilder{in: in, settings: settings, maxAgeSet: strings.TrimSpace(in.getenv(attestRootMaxAgeEnv)) != ""}
	att := &sync.Attestation{Limits: limits, LayerRoots: map[string]string{}}
	if err := b.environment(); err != nil {
		return nil, err
	}
	blocks, err := b.files(att)
	if err != nil {
		return nil, err
	}
	for _, blk := range blocks {
		att.PinSigners = att.PinSigners || blk.PinSigners
	}
	if att.Policy, err = attest.NewPolicy(b.sources...); err != nil {
		return nil, err
	}
	// Spec: §4.7.11 (Cryptography profile) — under cnsa2 a signer that a
	// policy file names and the profile refuses refuses the invocation.
	if err := att.Policy.ProfileViolations(cliCryptoSettings()).Err(); err != nil {
		return nil, err
	}
	if att.Policy.AboveNone() && settings.rootFile != "" {
		// A root file the environment names refuses the invocation when it
		// cannot be read, whether or not a rule names public-good.
		if _, err := b.environmentRoot(); err != nil {
			return nil, policyUnavailable("%s: %v", attestRootFileEnv, err)
		}
	}
	return att, nil
}

// environment adds the environment of the process, a user source.
func (b *syncPolicyBuilder) environment() error {
	mode, err := attest.ParseMode(strings.TrimSpace(b.in.getenv(attestPolicyEnv)))
	if err != nil {
		return policyUnavailable("%s: %v", attestPolicyEnv, err)
	}
	src := attest.Source{Class: attest.UserSource, Name: "the environment", DefaultMode: mode}
	if file := strings.TrimSpace(b.in.getenv(attestPolicyFileEnv)); file != "" {
		if !filepath.IsAbs(file) {
			file = filepath.Join(b.in.cwd, file)
		}
		f, err := b.loadFile(file, b.environmentRoot)
		if err != nil {
			return err
		}
		src.Files = append(src.Files, f)
	}
	b.sources = append(b.sources, src)
	return nil
}

// files adds the defaults.attestation blocks of the user's sync.yaml, of the
// machine file, and of the workspace files, and returns the blocks in
// precedence order, low to high. The two user files supply the overlay
// setting and the layer roots.
func (b *syncPolicyBuilder) files(att *sync.Attestation) ([]*sync.AttestationBlock, error) {
	var blocks []*sync.AttestationBlock
	if b.in.home != "" {
		blk, err := readUserBlock(filepath.Join(b.in.home, ".podium", "sync.yaml"))
		if err != nil {
			return nil, err
		}
		if blk != nil {
			if err := b.addUserBlock(att, blk, b.userRoot(blk)); err != nil {
				return nil, err
			}
			blocks = append(blocks, blk)
		}
	}
	blk, err := b.machineBlock()
	if err != nil {
		return nil, err
	}
	if blk != nil {
		if err := b.addUserBlock(att, blk, b.machineRoot(blk)); err != nil {
			return nil, err
		}
		blocks = append(blocks, blk)
	}
	ws, ok := sync.DiscoverWorkspace(b.in.startDir)
	if !ok || b.in.startDir == "" {
		return blocks, nil
	}
	// Spec: §7.5 (Author attestation) — a workspace that is the home
	// directory is the user's own file, read once above as a user source,
	// and its sync.local.yaml is not read, as the MCP server does.
	if b.in.home != "" && sameFile(filepath.Join(ws, ".podium"), filepath.Join(b.in.home, ".podium")) {
		return blocks, nil
	}
	for _, name := range []string{"sync.yaml", "sync.local.yaml"} {
		path := filepath.Join(ws, ".podium", name)
		blk, err := sync.ReadAttestationBlock(path)
		if err != nil {
			return nil, err
		}
		if blk == nil {
			continue
		}
		b.ignoreUserOnlyKeys(blk)
		if err := b.addBlock(blk, attest.RepositorySource, b.environmentRoot); err != nil {
			return nil, err
		}
		blocks = append(blocks, blk)
	}
	return blocks, nil
}

// readUserBlock reads the defaults.attestation block of the user's own
// sync.yaml after the Known keys check of §4.7.11, so a protective block
// written as a top-level attestation:, as defaults.attestations:, or under
// a merge key that the check refuses is refused rather than dropped, as the
// MCP server refuses it.
//
// Spec: §7.5 (Author attestation), §7.5.2, §4.7.11 (Known keys)
func readUserBlock(path string) (*sync.AttestationBlock, error) {
	raw, err := os.ReadFile(path)
	if err == nil {
		if kerr := sync.CheckKnownKeys(raw); kerr != nil {
			return nil, policyUnavailable("%s: %v", path, kerr)
		}
	}
	return sync.ReadAttestationBlock(path)
}

// machineBlock reads the defaults.attestation block of the machine file
// through its ownership check. A file that exists and fails the check is
// ignored and reported on standard error with the machine_file warning
// text, because the standard error is where podium sync reports; a file
// that passes and does not parse refuses the invocation.
//
// Spec: §7.5 (Author attestation), §4.7.11 (Machine file)
func (b *syncPolicyBuilder) machineBlock() (*sync.AttestationBlock, error) {
	mf, err := sync.ReadMachineConfig(b.in.machine)
	switch {
	case errors.Is(err, sync.ErrMachineFileUnsafe):
		_, _ = fmt.Fprintf(b.in.stderr, "warning: %s (constraint machine_file): ignoring the machine sync.yaml: %v\n", attest.CodePolicyUnavailable, err)
		return nil, nil
	case err != nil:
		return nil, policyUnavailable("the machine sync.yaml: %v", err)
	case mf == nil:
		return nil, nil
	}
	return mf.Config.Defaults.AttestationBlock(mf.Path)
}

// addUserBlock adds the block of a user file, ~/.podium/sync.yaml or the
// machine file, and folds its user-only keys into att: the stricter
// overlay of the two files, and the layer roots of both, where a layer
// that the two files map to different roots refuses the invocation
// because neither root can be chosen over the other.
//
// Spec: §7.5 (Author attestation)
func (b *syncPolicyBuilder) addUserBlock(att *sync.Attestation, blk *sync.AttestationBlock, root func() (sign.AttestationInstance, error)) error {
	if err := b.addBlock(blk, attest.UserSource, root); err != nil {
		return err
	}
	if blk.Overlay == sync.OverlayDeny || att.Overlay == "" {
		att.Overlay = blk.Overlay
	}
	for id, r := range blk.LayerRoots {
		if prev, ok := att.LayerRoots[id]; ok && prev != r {
			return policyUnavailable("%s: defaults.attestation.layer_roots maps layer %q to %q, and another user file maps it to %q", blk.Path, id, r, prev)
		}
		att.LayerRoots[id] = r
	}
	att.UserLayerRoots = att.UserLayerRoots || len(blk.LayerRoots) > 0
	return nil
}

// ignoreUserOnlyKeys names on standard error the keys that take effect from
// a user source alone, which a workspace file sets (UserOnlyKeys).
func (b *syncPolicyBuilder) ignoreUserOnlyKeys(blk *sync.AttestationBlock) {
	for _, k := range blk.UserOnlyKeys() {
		_, _ = fmt.Fprintf(b.in.stderr, "warning: %s: defaults.attestation.%s takes effect from ~/.podium/sync.yaml alone and is ignored here\n", blk.Path, k)
	}
}

// addBlock adds one sync.yaml block as a source of class.
func (b *syncPolicyBuilder) addBlock(blk *sync.AttestationBlock, class attest.SourceClass, root func() (sign.AttestationInstance, error)) error {
	src := attest.Source{Class: class, Name: blk.Path, DefaultMode: blk.Policy}
	if blk.PolicyFile != "" {
		f, err := b.loadFile(blk.PolicyFile, root)
		if err != nil {
			return err
		}
		src.Files = append(src.Files, f)
	}
	b.sources = append(b.sources, src)
	return nil
}

// loadFile loads a policy file, building the public-good instance through
// root only when a signer of the file names it, so a policy of file
// instances and keys makes no TUF request.
func (b *syncPolicyBuilder) loadFile(path string, root func() (sign.AttestationInstance, error)) (*attest.PolicyFile, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, policyUnavailable("policy file %s: cannot read the file: %v", path, err)
	}
	doc, err := attest.ParsePolicyDocument(raw)
	if err != nil {
		return nil, policyUnavailable("policy file %s: %v", path, err)
	}
	var pg sign.AttestationInstance
	if namesPublicGood(doc) {
		if pg, err = root(); err != nil {
			return nil, policyUnavailable("policy file %s: the public-good root: %v", path, err)
		}
	}
	f, err := attest.NewPolicyFile(path, doc, pg, func(file string) (*sign.AttestationRoot, error) {
		if !filepath.IsAbs(file) {
			file = filepath.Join(filepath.Dir(path), file)
		}
		return sign.LoadAttestationRootFile(file)
	}, b.in.now)
	if err != nil {
		return nil, policyUnavailable("policy file %s: %v", path, err)
	}
	return f, nil
}

// namesPublicGood reports whether a signer of doc names public-good.
func namesPublicGood(doc *attest.PolicyDocument) bool {
	for _, r := range doc.Rules {
		for _, req := range r.Requirements {
			for _, s := range req.Signers {
				if s.Instance == sign.PublicGoodInstance {
					return true
				}
			}
		}
	}
	return false
}

// environmentRoot returns the public-good instance of the environment's
// root settings, which every rule verifies under unless the user's
// sync.yaml sets a root for its own rules: the file of
// PODIUM_ATTESTATION_TRUSTED_ROOT_FILE, or the root the invocation
// refreshes under PODIUM_SIGSTORE_ROOT_MAX_AGE.
func (b *syncPolicyBuilder) environmentRoot() (sign.AttestationInstance, error) {
	if b.envRoot != nil {
		return *b.envRoot, nil
	}
	var inst sign.AttestationInstance
	var err error
	if b.settings.rootFile != "" {
		inst, err = publicGoodFromFile(b.settings.rootFile, b.in.now)
	} else {
		inst, err = b.refreshedRoot(b.settings.maxAge)
	}
	if err != nil {
		return sign.AttestationInstance{}, err
	}
	b.envRoot = &inst
	return inst, nil
}

// userRoot returns the public-good root of the rules of the policy file of
// the user's sync.yaml: the environment's settings where they are set, and
// otherwise the trusted_root_file and the root_max_age of that file.
func (b *syncPolicyBuilder) userRoot(blk *sync.AttestationBlock) func() (sign.AttestationInstance, error) {
	return func() (sign.AttestationInstance, error) {
		switch {
		case b.settings.rootFile != "":
			return b.environmentRoot()
		case blk.TrustedRootFile != "":
			return publicGoodFromFile(blk.TrustedRootFile, b.in.now)
		case blk.RootMaxAgeSet && !b.maxAgeSet:
			return b.refreshedRoot(blk.RootMaxAge)
		}
		return b.environmentRoot()
	}
}

// machineRoot returns the public-good root of the rules of the policy file
// of the machine file: its trusted_root_file, or the refreshed root under
// its root_max_age and the default age when it sets none. The root
// settings of the environment do not apply, so neither a user nor a CI job
// changes the root under which a rule of the machine file is checked.
//
// Spec: §7.5 (Author attestation), §4.7.11 (Machine file)
func (b *syncPolicyBuilder) machineRoot(blk *sync.AttestationBlock) func() (sign.AttestationInstance, error) {
	return func() (sign.AttestationInstance, error) {
		if blk.TrustedRootFile != "" {
			return publicGoodFromFile(blk.TrustedRootFile, b.in.now)
		}
		maxAge := sign.DefaultRootMaxAge
		if blk.RootMaxAgeSet {
			maxAge = blk.RootMaxAge
		}
		return b.refreshedRoot(maxAge)
	}
}

// refreshedRoot returns the refreshed public-good root under maxAge. The
// invocation refreshes once through TUF into .podium/sigstore/public-good/
// under the platform home and falls back to the copy there or the embedded
// copy when the refresh fails; each maximum age is a view of that one root.
func (b *syncPolicyBuilder) refreshedRoot(maxAge time.Duration) (sign.AttestationInstance, error) {
	if b.refreshed == nil {
		// With no home directory, refreshedPublicGoodIn keeps the TUF state
		// in memory (§7.5 Author attestation).
		ci := &checkInstances{ctx: b.in.ctx, settings: rootSettings{timeout: b.settings.timeout, maxAge: 0}, stderr: b.in.stderr}
		inst, err := ci.refreshedPublicGoodIn(b.in.home)
		if err != nil {
			return sign.AttestationInstance{}, err
		}
		src, ok := inst.Root.(*sign.TUFAttestationRoot)
		if !ok {
			return sign.AttestationInstance{}, errors.New("the refreshed public-good root is not a TUF root")
		}
		b.refreshed = src
	}
	return sign.AttestationInstance{Name: sign.PublicGoodInstance, Root: maxAgeRoot{src: b.refreshed, maxAge: maxAge, now: time.Now},
		TransparencyLog: true, CertificateTransparency: true}, nil
}

// publicGoodFromFile loads a public-good root from a file, which must list
// both kinds of log, as the registry requires.
func publicGoodFromFile(file string, now time.Time) (sign.AttestationInstance, error) {
	r, err := sign.LoadAttestationRootFile(file)
	if err != nil {
		return sign.AttestationInstance{}, err
	}
	if err := sign.CheckPublicGoodRoot(r); err != nil {
		return sign.AttestationInstance{}, fmt.Errorf("%s: %w", file, err)
	}
	return sign.AttestationInstance{Name: sign.PublicGoodInstance, Root: sign.FileAttestationRoot{Root: r, ReadAt: now},
		TransparencyLog: true, CertificateTransparency: true}, nil
}

// maxAgeRoot is the refreshed public-good root under one maximum age, so the
// rules of the user's sync.yaml and every other rule share one refresh and
// each applies its own limit. 0 removes the limit.
type maxAgeRoot struct {
	src    *sign.TUFAttestationRoot
	maxAge time.Duration
	now    func() time.Time
}

// AttestationRoot returns the root in use, or sign.ErrAttestationRootStale
// when it is older than the maximum age. An unknown root time, which the
// embedded copy of a source build has, is older than every limit.
//
// Spec: §4.7.11 (Maximum age, Trusted roots of a consumer)
func (r maxAgeRoot) AttestationRoot(ctx context.Context) (*sign.AttestationRoot, error) {
	root, err := r.src.AttestationRoot(ctx)
	if err != nil {
		return nil, err
	}
	at := r.src.Status().Time
	if r.maxAge > 0 && (at.IsZero() || r.now().Sub(at) > r.maxAge) {
		return nil, fmt.Errorf("%w: the public-good root in use is older than its maximum age (%s)", sign.ErrAttestationRootStale, r.maxAge)
	}
	return root, nil
}

// Status reports the shared root in use.
func (r maxAgeRoot) Status() sign.AttestationRootStatus { return r.src.Status() }

// sameFile reports whether a and b name one existing file.
func sameFile(a, b string) bool {
	ia, err := os.Stat(a)
	if err != nil {
		return false
	}
	ib, err := os.Stat(b)
	return err == nil && os.SameFile(ia, ib)
}

// targetChecks are the memoized resolvers of one --config run that every
// kind: workspace target passes to pkg/sync: the §4.7.10 delivery check and
// the §4.7.11 consumer trust policy.
type targetChecks struct {
	delivery    sync.DeliveryCheckFunc
	attestation sync.AttestationFunc
}

// reportAttestationNotes writes the §4.7.11 warnings of a run and the
// signer changes of its lock (§7.5.3) on w.
//
// Spec: §7.5 (Author attestation), §7.5.3 (Signer changes)
func reportAttestationNotes(w io.Writer, warnings []string, changes []sync.SignerChange) {
	for _, s := range warnings {
		_, _ = fmt.Fprintf(w, "warning: %s\n", s)
	}
	for _, c := range changes {
		_, _ = fmt.Fprintf(w, "signer change: %s\n", c)
	}
}
