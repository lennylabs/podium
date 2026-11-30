package main

import (
	"context"
	"fmt"
	"os"

	"github.com/lennylabs/podium/internal/serverboot"
)

// adminSCIMCmd dispatches `podium admin scim import --org <org> <file>`,
// which imports a §6.3.1 SCIM directory file of an earlier release into a
// tenant's directory in the registry's metadata store.
func adminSCIMCmd(args []string) int {
	if len(args) < 1 || isHelpArg(args[0]) {
		printGroupHelp("admin scim", "Import a SCIM directory file of an earlier release into a tenant.", [][2]string{
			{"import", "Import a directory file into the tenant --org names."},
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
	default:
		fmt.Fprintf(os.Stderr, "unknown scim subcommand: %s\n", args[0])
		return 2
	}
}
