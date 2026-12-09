package source

import (
	"fmt"
	"log"
	"net/http"
	"sync"

	"github.com/go-git/go-git/v5/plumbing/transport/client"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"golang.org/x/crypto/ssh"

	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/outbound"
)

// InstallHTTPClient makes go-git fetch http and https remotes with c, the
// git-transport surface's client of the outbound policy, so the §13.12
// profile's TLS checks apply to Git over HTTPS. The registry installs it
// under cnsa2; under default go-git keeps its own client.
//
// Spec: §13.12 (TLS under cnsa2)
func InstallHTTPClient(c *http.Client) {
	client.InstallProtocol("https", githttp.NewClient(c))
	client.InstallProtocol("http", githttp.NewClient(c))
}

// sshFetchRefusal refuses a fetch of an ssh remote, ssh:// or scp-like,
// before it connects when the process's outbound policy is cnsa2 without a
// bare git-transport entry. It applies to every fetch whatever the layer's
// origin, a layer registered through the API or stored before the profile
// changed included, because the startup evaluation checks the declared
// layers alone. The fetch fails as a fetch from an unreachable remote
// fails, and the error carries no profile refusal, so an ingest cycle
// reports ingest.source_unreachable rather than a request refusal.
//
// Spec: §13.12 (Git over SSH, Evaluation: at use)
func sshFetchRefusal(repo string) error {
	ep, ok := sshEndpoint(repo)
	if !ok {
		return nil
	}
	check, refused := outbound.Default().RefuseSSH(cryptoprofile.GitTransport, ep.Host)
	if !refused {
		return nil
	}
	return fmt.Errorf("%w: the cnsa2 profile refused the Git fetch over SSH from %s: %s", ErrSourceUnreachable, ep.Host, check)
}

// warnedAgentKeys holds the fingerprints of the agent keys warnAgentKeys has
// warned about, so each logs once for the life of the process.
var warnedAgentKeys sync.Map

// warnAgentKeys wraps an agent's signer list so the first use of each key on
// a 256-bit elliptic curve, Ed25519 or ECDSA P-256, logs a warning under
// every profile.
//
// Spec: §13.12 (Posture)
func warnAgentKeys(signers func() ([]ssh.Signer, error), logf func(string, ...any)) func() ([]ssh.Signer, error) {
	return func() ([]ssh.Signer, error) {
		list, err := signers()
		for _, s := range list {
			pub := s.PublicKey()
			switch pub.Type() {
			case ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256:
			default:
				continue
			}
			fp := ssh.FingerprintSHA256(pub)
			if _, seen := warnedAgentKeys.LoadOrStore(fp, true); !seen {
				logf("warning: posture: the SSH agent offers the %s key %s for a Git fetch, a 256-bit elliptic curve; use an RSA key or an ECDSA P-384 key", pub.Type(), fp)
			}
		}
		return list, err
	}
}

// agentKeyLog is the logger of warnAgentKeys. Tests substitute it.
var agentKeyLog = log.Printf
