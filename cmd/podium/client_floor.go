package main

import (
	"fmt"
	"io"
	"net/http"
	"os"

	"github.com/lennylabs/podium/pkg/clientfloor"
	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/outbound"
)

// installClientFloor installs the process's outbound policy (§13.12) with
// the §7.2.3 refusal check on every consumer client, so a refusal reached
// from any call site ends the command the same way: the rendered message
// alone on standard error and exit status 1. Every registry request of the
// client commands goes through a consumer client of the policy: the read
// commands' clients, the clients pkg/sync builds, and jsonClient, which the
// layer, admin, and quota commands use.
//
// The exit is immediate, so a deferred cleanup does not run. The one piece
// of state that outlives the process is the §6.6.2 output-record lock of a
// sync, and its staleness rule hands it to the next consumer, as it does
// after any crash.
//
// Spec: §7.2.3
func installClientFloor(stderr io.Writer, exit func(int)) {
	floor := func(base http.RoundTripper) http.RoundTripper {
		return &clientfloor.Transport{
			Base: base,
			OnRefusal: func(r clientfloor.ClientRefusal) {
				_, _ = fmt.Fprintln(stderr, r.Message)
				exit(1)
			},
		}
	}
	outbound.SetDefault(outbound.New(cliCryptoSettings(), outbound.WithConsumerWrap(floor)))
}

// cliCryptoSettings returns the cryptography settings of the environment, or
// the default profile's when they do not parse. The fallback admits no
// request under a profile the operator did not choose: main installs the
// outbound policy before checkCryptoProfile, which refuses an invalid value
// and exits for every command but version and help, before any of them
// sends a request; version and help send none; and every other caller runs
// inside a command, after that check passed on the same environment.
//
// Spec: §13.12 (Cryptography profile)
func cliCryptoSettings() cryptoprofile.Settings {
	s, err := cryptoprofile.FromEnv(os.LookupEnv)
	if err != nil {
		return cryptoprofile.Settings{}
	}
	return s
}

// installClientFloorFor installs the policy with the check for every command
// except serve, and without it for serve. The registry process makes
// outbound calls (Git, the identity provider, webhooks), and no response to
// one of them may end the process; the registry installs its own policy.
func installClientFloorFor(command string) {
	if command == "serve" {
		outbound.SetDefault(outbound.New(cliCryptoSettings()))
		return
	}
	installClientFloor(os.Stderr, os.Exit)
}

// consumerClient returns the client of a request to the registry at
// registry and of the presigned fetches its responses name, under the
// process's policy and with the refusal check.
//
// Spec: §7.2.3, §13.12 (TLS under cnsa2)
func consumerClient(registry string, opts ...outbound.ClientOption) *http.Client {
	return outbound.Default().ConsumerClient(registry, opts...)
}
