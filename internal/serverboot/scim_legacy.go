package serverboot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"time"

	"github.com/lennylabs/podium/internal/clock"

	"github.com/lennylabs/podium/pkg/scim"
	"github.com/lennylabs/podium/pkg/store"
)

// dataMigrationSCIMFilePrefix prefixes the data-migration marker of one
// imported directory file; the SHA-256 digest of the file's bytes follows,
// so every replica's file is imported once whatever its path.
//
// Spec: §6.3.1, §13.4
const dataMigrationSCIMFilePrefix = "scim-directory-file:"

// setAsideStamp is the layout of the start time in a set-aside file's name.
const setAsideStamp = "20060102T150405Z"

// migrateLegacySCIMFile handles the directory file that a release before
// 0.8.0 kept at PODIUM_SCIM_STORE_PATH, now that the directory lives in the
// metadata store. Every registry checks that the path holds a regular file
// it can parse. A single-tenant start imports the file into the sole tenant
// under the merge rule, once per file content, and sets it aside as
// imported. A multi-tenant start cannot tell which tenant's identity
// provider pushed a record, so it sets the file aside as unimported and
// warns. A file the start cannot read, parse, import, or rename refuses the
// start with config.scim_store_unavailable and stays in place. No path, or
// nothing at the path, is nothing to do.
//
// Spec: §6.3.1, §13.4, §13.12
func migrateLegacySCIMFile(ctx context.Context, st store.Store, path string, multiTenant bool, soleTenant string) error {
	return migrateLegacySCIMFileAt(ctx, st, path, multiTenant, soleTenant, clock.Real{}.Now())
}

// migrateLegacySCIMFileAt is migrateLegacySCIMFile at the start time now,
// which names the set-aside file.
func migrateLegacySCIMFileAt(ctx context.Context, st store.Store, path string, multiTenant bool, soleTenant string, now time.Time) error {
	if path == "" {
		return nil
	}
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	refuse := func(err error) error {
		return fmt.Errorf("config.scim_store_unavailable: PODIUM_SCIM_STORE_PATH=%q names a SCIM directory file of an earlier release that the registry cannot import: %w; fix or move the file, or unset PODIUM_SCIM_STORE_PATH", path, err)
	}
	if err != nil {
		return refuse(err)
	}
	if !info.Mode().IsRegular() {
		return refuse(errors.New("the path is not a regular file"))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return refuse(err)
	}
	f, err := scim.ParseLegacyFile(data)
	if err != nil {
		return refuse(fmt.Errorf("parse: %w", err))
	}
	if multiTenant {
		aside, err := setAsideFile(path, "unimported", now)
		if err != nil {
			return refuse(err)
		}
		log.Printf("WARNING: the SCIM directory file %s of an earlier release holds the records of every tenant and names no tenant, so this multi-tenant registry did not import it and moved it to %s. Run a full provisioning cycle from each tenant's identity provider to repopulate that tenant's directory. `podium admin scim import --org <org> --all-records-into-this-tenant %s` imports every record of the file into one tenant", path, aside, aside)
		return nil
	}
	if err := importSoleTenantFile(ctx, st, path, data, f, soleTenant, now); err != nil {
		return refuse(err)
	}
	return nil
}

// importSoleTenantFile imports a single-tenant registry's directory file
// into an empty directory, in one store transaction that records the
// file's marker. A file with the same content as one imported earlier is set
// aside as imported; a directory that holds records gets nothing, because
// the identity provider is the source of truth after the first import, and
// the file is set aside as unimported with a warning naming the command.
//
// Spec: §6.3.1
func importSoleTenantFile(ctx context.Context, st store.Store, path string, data []byte, f scim.LegacyFile, tenant string, now time.Time) error {
	sum := sha256.Sum256(data)
	marker := dataMigrationSCIMFilePrefix + hex.EncodeToString(sum[:])
	done, err := st.DataMigrationApplied(ctx, marker)
	if err != nil {
		return err
	}
	if !done {
		rep, err := scim.ImportLegacy(ctx, st, tenant, f, scim.ImportOptions{OnlyIntoEmpty: true, Marker: marker})
		switch {
		case errors.Is(err, scim.ErrImportDone):
		case errors.Is(err, scim.ErrDirectoryNotEmpty):
			return setAsidePopulated(path, tenant, now)
		case err != nil:
			logImportNotes(path, rep)
			return importError(err, rep)
		default:
			logImportNotes(path, rep)
			aside, err := setAsideFile(path, "imported", now)
			if err != nil {
				return err
			}
			log.Printf("SCIM directory file %s imported into the metadata store: %s; the file moved to %s", path, importCounts(rep), aside)
			return nil
		}
	}
	aside, err := setAsideFile(path, "imported", now)
	if err != nil {
		return err
	}
	log.Printf("SCIM directory file %s has the same content as a file an earlier start imported, so nothing was imported; the file moved to %s", path, aside)
	return nil
}

// setAsidePopulated sets aside a file the start does not import because the
// tenant's directory already holds records, and says how to import it.
func setAsidePopulated(path, tenant string, now time.Time) error {
	aside, err := setAsideFile(path, "unimported", now)
	if err != nil {
		return err
	}
	log.Printf("WARNING: the SCIM directory already holds users or groups, so the start did not import the directory file %s of an earlier release and moved it to %s. The identity provider is the source of truth for a populated directory. To add the file's records anyway, run `podium admin scim import --org %s --merge %s`, which only adds records and memberships", path, aside, tenant, aside)
	return nil
}

// setAsideFile renames path to <path>.<kind>.<time>, adding -2, -3, and so
// on when that name is taken, so a start never replaces a file an earlier
// start set aside.
//
// Spec: §6.3.1
func setAsideFile(path, kind string, now time.Time) (string, error) {
	base := fmt.Sprintf("%s.%s.%s", path, kind, now.UTC().Format(setAsideStamp))
	for n := 1; n <= 1000; n++ {
		name := base
		if n > 1 {
			name = fmt.Sprintf("%s-%d", base, n)
		}
		_, err := os.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			return name, os.Rename(path, name)
		}
		if err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("every name for setting %s aside at %s is taken", path, base)
}

// logImportNotes logs every merge, mapping, and record an import of path did
// not import.
func logImportNotes(path string, rep scim.ImportReport) {
	for _, n := range rep.Notes {
		log.Printf("SCIM directory file %s: %s", path, n)
	}
}

// importCounts is the summary line of an import.
func importCounts(rep scim.ImportReport) string {
	return fmt.Sprintf("created %d users and %d groups, merged %d users and %d groups, did not import %d users, %d groups, and %d members",
		rep.CreatedUsers, rep.CreatedGroups, rep.MergedUsers, rep.MergedGroups, rep.NotImportedUsers, rep.NotImportedGroups, rep.NotImportedMembers)
}

// importError names every conflict of a refused import, one per line.
func importError(err error, rep scim.ImportReport) error {
	if len(rep.Conflicts) == 0 {
		return err
	}
	return fmt.Errorf("%w:\n  %s", err, strings.Join(rep.Conflicts, "\n  "))
}

// SCIMImportUsage is the usage text of `podium admin scim import`.
const SCIMImportUsage = `usage: podium admin scim import --org <org> [--merge] [--all-records-into-this-tenant] <file>

Import a SCIM directory file of an earlier release into the named tenant's
directory in the registry's metadata store. <org> is an org ID or an org
name. The command reads the registry's configuration, as a registry start
does, and opens its metadata store directly, so it runs where the registry's
store credentials are. Records whose id, userName, or displayName the tenant
already holds are conflicts: the command then writes nothing, prints every
conflict, and fails. With --merge, a file user whose userName the tenant
holds is the stored user, a file group whose displayName the tenant holds
adds its members to the stored group, and the command prints every such
mapping and every membership it adds. The merge only adds: it removes no
member and deactivates no user. An id the tenant holds under another name is
a conflict either way. The import is one transaction of the metadata store.

On a multi-tenant registry the command needs --all-records-into-this-tenant:
a file of an earlier release holds the records of every tenant and names no
tenant, so the import gives the named tenant every record of the file.
`

// errSCIMImportUsage marks a usage error of `podium admin scim import`.
var errSCIMImportUsage = errors.New("usage error")

// RunSCIMImport runs `podium admin scim import --org <org> <file>`, writing
// its summary to stdout. It opens the store the registry's configuration
// names, resolves <org> to an active tenant as request routing does, and
// imports the file into that tenant.
//
// Spec: §6.3.1, §13.12
func RunSCIMImport(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("admin scim import", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	org := fs.String("org", "", "org ID or org name of the tenant to import into")
	merge := fs.Bool("merge", false, "map records the tenant already holds onto the stored ones")
	allRecords := fs.Bool("all-records-into-this-tenant", false, "on a multi-tenant registry, import every record of the file into the one tenant --org names")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return fmt.Errorf("%w: %v", errSCIMImportUsage, err)
	}
	if *org == "" || fs.NArg() != 1 {
		return fmt.Errorf("%w: --org and one file are required", errSCIMImportUsage)
	}
	cfg, err := loadBootConfig()
	if err != nil {
		return err
	}
	if cfg.multiTenant && !*allRecords {
		return errors.New("a SCIM directory file of an earlier release holds the records of every tenant and names no tenant, so importing it gives the tenant --org names every record of the file; run a full provisioning cycle from each tenant's identity provider instead, or pass --all-records-into-this-tenant to import every record into this tenant")
	}
	st, err := openStore(cfg)
	if err != nil {
		return OpenStoreError(storeLabel(cfg), "open the metadata store", err)
	}
	if c, ok := st.(io.Closer); ok {
		defer func() { _ = c.Close() }()
	}
	return importSCIMFile(ctx, st, *org, fs.Arg(0), *merge, stdout)
}

// importSCIMFile imports path into the tenant org resolves to, printing every
// merge, mapping, and record not imported, and then the counts.
func importSCIMFile(ctx context.Context, st store.Store, org, path string, merge bool, stdout io.Writer) error {
	tenant, ok := tenantResolver(st)(ctx, org)
	if !ok {
		return fmt.Errorf("organization %q names no active tenant", org)
	}
	f, err := scim.ReadLegacyFile(path)
	if err != nil {
		return err
	}
	rep, err := scim.ImportLegacy(ctx, st, tenant.ID, f, scim.ImportOptions{Merge: merge})
	if err != nil {
		return importError(err, rep)
	}
	for _, n := range rep.Notes {
		if _, err := fmt.Fprintln(stdout, n); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(stdout, "imported %s into tenant %s (%s): %s\n", path, tenant.Name, tenant.ID, importCounts(rep))
	return err
}

// SCIMImportExitCode writes err to stderr and returns the exit status of
// `podium admin scim import`.
func SCIMImportExitCode(stderr io.Writer, err error) int {
	return scimExitCode(stderr, err, SCIMImportUsage)
}

// SCIMUsersExitCode writes err to stderr and returns the exit status of
// `podium admin scim users`.
func SCIMUsersExitCode(stderr io.Writer, err error) int {
	return scimExitCode(stderr, err, SCIMUsersUsage)
}

// scimExitCode writes err to stderr and returns a SCIM admin command's exit
// status: 0 on success or a help request, 2 on a usage error, 1 otherwise.
func scimExitCode(stderr io.Writer, err error, usage string) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, flag.ErrHelp):
		_, _ = fmt.Fprint(stderr, usage)
		return 0
	case errors.Is(err, errSCIMImportUsage):
		_, _ = fmt.Fprintln(stderr, err)
		_, _ = fmt.Fprint(stderr, usage)
		return 2
	}
	_, _ = fmt.Fprintln(stderr, err)
	return 1
}
