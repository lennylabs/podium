package main

import (
	"context"
	"fmt"
	"os"

	"github.com/lennylabs/podium/internal/serverboot"
)

// adminSCIMCmd dispatches the §6.3.1 SCIM directory commands that work on
// the registry's metadata store: `import`, which imports a directory file of
// an earlier release into a tenant, and `users --delete`, which resolves a
// fold collision hold.
func adminSCIMCmd(args []string) int {
	if len(args) < 1 || isHelpArg(args[0]) {
		printGroupHelp("admin scim", "Work on the SCIM directories in the registry's metadata store.", [][2]string{
			{"import", "Import a directory file into the tenant --org names."},
			{"users", "Delete a user of the tenant --org names, resolving a fold collision."},
		})
		if len(args) < 1 {
			return 2
		}
		return 0
	}
	switch args[0] {
	case "import":
		err := serverboot.RunSCIMImport(context.Background(), args[1:], os.Stdout)
		return serverboot.SCIMImportExitCode(os.Stderr, err)
	case "users":
		err := serverboot.RunSCIMUsers(context.Background(), args[1:], os.Stdout)
		return serverboot.SCIMUsersExitCode(os.Stderr, err)
	default:
		fmt.Fprintf(os.Stderr, "unknown scim subcommand: %s\n", args[0])
		return 2
	}
}
