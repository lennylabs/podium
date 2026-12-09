// Command releasesig computes and checks the release signature files that
// the release workflow publishes: the SHA384SUMS file over a release's
// assets, the external mu that a key management service signs for the
// ML-DSA-87 signature, and the two detached signatures. The signing itself
// happens in the key management service; scripts/release-sign.sh drives it
// and calls this command for the steps that need Go's crypto packages.
//
//	releasesig sums <dir>
//	releasesig mu -key <ml-dsa-87.pem> -in <file> -out <file>
//	releasesig check-key -key <pem> -alg ml-dsa-87|p384 -der <file>
//	releasesig verify -dir <dir> -ml-dsa-87-key <pem> -p384-key <pem>
//
// Spec: §7.3.5 (Writing the signing workflow)
package main

import (
	"fmt"
	"io"
	"os"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// usage is printed for a missing or unknown subcommand.
const usage = `usage:
  releasesig sums <dir>
  releasesig mu -key <ml-dsa-87.pem> -in <file> -out <file>
  releasesig check-key -key <pem> -alg ml-dsa-87|p384 -der <file>
  releasesig verify -dir <dir> -ml-dsa-87-key <pem> -p384-key <pem>
`

// run dispatches one subcommand and returns the exit status: 0 on success,
// 1 when a check or an operation fails, and 2 on a usage error.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, usage)
		return 2
	}
	commands := map[string]func([]string, io.Writer) error{
		"sums":      runSums,
		"mu":        runMu,
		"check-key": runCheckKey,
		"verify":    runVerify,
	}
	cmd, ok := commands[args[0]]
	if !ok {
		_, _ = fmt.Fprint(stderr, usage)
		return 2
	}
	if err := cmd(args[1:], stdout); err != nil {
		_, _ = fmt.Fprintf(stderr, "releasesig %s: %v\n", args[0], err)
		if _, usageErr := err.(usageError); usageErr {
			return 2
		}
		return 1
	}
	return 0
}

// usageError marks an error in the command line rather than in the inputs.
type usageError string

func (e usageError) Error() string { return string(e) }
