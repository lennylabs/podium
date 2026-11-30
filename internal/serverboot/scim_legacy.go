package serverboot

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"

	"github.com/lennylabs/podium/pkg/scim"
	"github.com/lennylabs/podium/pkg/store"
)

// DataMigrationSCIMDirectoryFile names the one-time import of a single-tenant
// registry's legacy SCIM directory file into the metadata store.
//
// Spec: §6.3.1, §13.4
const DataMigrationSCIMDirectoryFile = "scim-directory-file"

// migrateLegacySCIMFile handles the directory file that a release before
// 0.8.0 kept at PODIUM_SCIM_STORE_PATH, now that the directory lives in the
// metadata store. A single-tenant start imports the file into the sole
// tenant once, records the data migration, and renames the file to
// <path>.imported. A multi-tenant start cannot tell which tenant's identity
// provider pushed a record, so it renames the file to <path>.unimported,
// imports nothing, and warns. A file that cannot be read, parsed, imported,
// or renamed refuses the start with config.scim_store_unavailable and stays
// in place. No path, or no file at the path, is nothing to do.
//
// Spec: §6.3.1, §13.4, §13.12
func migrateLegacySCIMFile(ctx context.Context, st store.Store, path string, multiTenant bool, soleTenant string) error {
	if path == "" {
		return nil
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	refuse := func(err error) error {
		return fmt.Errorf("config.scim_store_unavailable: PODIUM_SCIM_STORE_PATH=%q names a SCIM directory file of an earlier release that the registry cannot import: %w; fix or move the file, or unset PODIUM_SCIM_STORE_PATH", path, err)
	}
	if multiTenant {
		aside := path + ".unimported"
		if err := os.Rename(path, aside); err != nil {
			return refuse(err)
		}
		log.Printf("WARNING: the SCIM directory file %s of an earlier release names no tenant, so this multi-tenant registry did not import it and moved it to %s. Import it into a tenant with `podium admin scim import --org <org> %s`, or run a full provisioning cycle from each tenant's identity provider", path, aside, aside)
		return nil
	}
	done, err := st.DataMigrationApplied(ctx, DataMigrationSCIMDirectoryFile)
	if err != nil {
		return refuse(err)
	}
	if done {
		log.Printf("warning: PODIUM_SCIM_STORE_PATH names %s, but its SCIM directory was imported by an earlier start; the file is left in place and not read", path)
		return nil
	}
	f, err := scim.ReadLegacyFile(path)
	if err != nil {
		return refuse(err)
	}
	res, err := scim.ImportLegacy(ctx, st, soleTenant, f)
	if err != nil {
		return refuse(err)
	}
	if err := os.Rename(path, path+".imported"); err != nil {
		return refuse(err)
	}
	if err := st.SetDataMigrationApplied(ctx, DataMigrationSCIMDirectoryFile, true); err != nil {
		return refuse(err)
	}
	log.Printf("SCIM directory file %s imported into the metadata store: %d users and %d groups, %d users and %d groups skipped; the file moved to %s.imported",
		path, res.Users, res.Groups, res.SkippedUsers, res.SkippedGroups, path)
	return nil
}

// SCIMImportUsage is the usage text of `podium admin scim import`.
const SCIMImportUsage = `usage: podium admin scim import --org <org> <file>

Import a SCIM directory file of an earlier release into the named tenant's
directory in the registry's metadata store. <org> is an org ID or an org
name. The command reads the registry's configuration, as a registry start
does, and opens its metadata store directly, so it runs where the registry's
store credentials are. Records whose id, userName, or displayName the tenant
already holds are skipped.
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
	st, err := openStore(cfg)
	if err != nil {
		return fmt.Errorf("open the metadata store: %w", err)
	}
	if c, ok := st.(io.Closer); ok {
		defer func() { _ = c.Close() }()
	}
	return importSCIMFile(ctx, st, *org, fs.Arg(0), stdout)
}

// importSCIMFile imports path into the tenant org resolves to.
func importSCIMFile(ctx context.Context, st store.Store, org, path string, stdout io.Writer) error {
	tenant, ok := tenantResolver(st)(ctx, org)
	if !ok {
		return fmt.Errorf("organization %q names no active tenant", org)
	}
	f, err := scim.ReadLegacyFile(path)
	if err != nil {
		return err
	}
	res, err := scim.ImportLegacy(ctx, st, tenant.ID, f)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "imported %d users and %d groups into tenant %s (%s); skipped %d users and %d groups already present\n",
		res.Users, res.Groups, tenant.Name, tenant.ID, res.SkippedUsers, res.SkippedGroups)
	return err
}

// SCIMImportExitCode writes err to stderr and returns the command's exit
// status: 0 on success or a help request, 2 on a usage error, 1 otherwise.
func SCIMImportExitCode(stderr io.Writer, err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, flag.ErrHelp):
		_, _ = fmt.Fprint(stderr, SCIMImportUsage)
		return 0
	case errors.Is(err, errSCIMImportUsage):
		_, _ = fmt.Fprintln(stderr, err)
		_, _ = fmt.Fprint(stderr, SCIMImportUsage)
		return 2
	}
	_, _ = fmt.Fprintln(stderr, err)
	return 1
}
