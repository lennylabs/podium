package main

import (
	"fmt"
	"io"
	"net/http"
	"os"

	"github.com/lennylabs/podium/pkg/clientfloor"
)

// installClientFloor routes every request the client commands send to the
// registry through the §7.2.3 refusal check, so a refusal reached from any
// call site ends the command the same way: the rendered message alone on
// standard error and exit status 1. The check is installed on
// http.DefaultClient, which the read commands use and whose transport
// pkg/sync gives the clients it builds, and on doJSONClient, which the
// layer, admin, and quota commands use.
//
// http.DefaultTransport is left as it is: code in this module and in its
// dependencies clones it as an *http.Transport.
//
// The exit is immediate, so a deferred cleanup does not run. The one piece
// of state that outlives the process is the §6.6.2 output-record lock of a
// sync, and its staleness rule hands it to the next consumer, as it does
// after any crash.
//
// Spec: §7.2.3
func installClientFloor(stderr io.Writer, exit func(int)) {
	t := &clientfloor.Transport{
		Base: http.DefaultTransport,
		OnRefusal: func(r clientfloor.ClientRefusal) {
			_, _ = fmt.Fprintln(stderr, r.Message)
			exit(1)
		},
	}
	http.DefaultClient.Transport = t
	doJSONClient.Transport = t
}

// installClientFloorFor installs the check for every command except serve.
// The registry process makes outbound calls (Git, the identity provider,
// webhooks), and no response to one of them may end the process.
func installClientFloorFor(command string) {
	if command == "serve" {
		return
	}
	installClientFloor(os.Stderr, os.Exit)
}
