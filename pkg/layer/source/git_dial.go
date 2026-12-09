package source

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/go-git/go-git/v5/plumbing/transport"
	"golang.org/x/net/proxy"
)

// deadlineDialScheme is the proxy URL scheme that routes the TCP dial of an
// ssh clone through deadlineDialer. It names no real proxy, and no other
// caller of golang.org/x/net/proxy uses it.
const deadlineDialScheme = "podium-git-deadline"

// The ssh transport of go-git dials under context.Background() and then runs
// the SSH handshake with no deadline, before it consults the clone's context,
// so a remote that accepts the connection and never sends its banner, or that
// stalls in key exchange or authentication, would hold the snapshot past
// FetchTimeout. The transport's one per-clone hook into that dial is the
// proxy URL, which it resolves through golang.org/x/net/proxy. The scheme is
// registered here, at package initialization, because that registry is a
// plain map with no lock: registering it later could race a concurrent
// lookup.
//
// Spec: §7.3.1, §13.12
func init() {
	proxy.RegisterDialerType(deadlineDialScheme, newDeadlineDialer)
}

// deadlineDials maps the token in a deadline proxy URL to the context of the
// snapshot that issued it. A snapshot removes its token when it returns.
var (
	deadlineDials     sync.Map // token string -> context.Context
	deadlineDialToken atomic.Uint64
)

// snapshotProxyOptions returns the clone's proxy options for repo. For an
// ssh remote, ssh:// or scp-like, it registers ctx under a fresh token and
// returns a deadline proxy URL naming it, with a release function that
// unregisters the token. For every other remote it returns empty options:
// the http transport honours the clone context on every request, and an
// empty value leaves go-git's own proxy handling in place.
func snapshotProxyOptions(ctx context.Context, repo string) (transport.ProxyOptions, func()) {
	if _, ok := sshEndpoint(repo); !ok {
		return transport.ProxyOptions{}, func() {}
	}
	token := strconv.FormatUint(deadlineDialToken.Add(1), 10)
	deadlineDials.Store(token, ctx)
	return transport.ProxyOptions{URL: deadlineDialScheme + "://" + token},
		func() { deadlineDials.Delete(token) }
}

// UsesSSH reports whether a Git repository URL is fetched over SSH: an
// ssh:// URL or an scp-like remote, as go-git parses it. The cryptography
// profile reads it, because a Git fetch over SSH needs a bare git-transport
// exception under cnsa2.
//
// Spec: §13.12 (Git over SSH)
func UsesSSH(repo string) bool {
	_, ok := sshEndpoint(repo)
	return ok
}

// sshEndpoint parses repo as go-git does and reports whether go-git clones it
// over its ssh transport, which covers ssh:// URLs and scp-like remotes.
func sshEndpoint(repo string) (*transport.Endpoint, bool) {
	ep, err := transport.NewEndpoint(repo)
	if err != nil || ep.Protocol != "ssh" {
		return nil, false
	}
	return ep, true
}

// newDeadlineDialer is the golang.org/x/net/proxy constructor for the
// deadline scheme. A token that is no longer registered belongs to a snapshot
// that already returned, so the dial is refused.
func newDeadlineDialer(u *url.URL, _ proxy.Dialer) (proxy.Dialer, error) {
	v, ok := deadlineDials.Load(u.Host)
	if !ok {
		return nil, fmt.Errorf("git fetch deadline: no snapshot is waiting on this dial")
	}
	return deadlineDialer{ctx: v.(context.Context)}, nil
}

// deadlineDialer dials an ssh remote and ties the connection to the snapshot
// context: the connection is closed when the context ends, at the snapshot's
// deadline or when the snapshot returns, so the handshake and every later
// read or write on it end then.
// It dials through golang.org/x/net/proxy.Dial, which go-git's ssh transport
// itself uses when no proxy is set, so ALL_PROXY and NO_PROXY apply as
// before.
type deadlineDialer struct {
	ctx context.Context
}

// Dial implements proxy.Dialer.
func (d deadlineDialer) Dial(network, addr string) (net.Conn, error) {
	return d.DialContext(context.Background(), network, addr)
}

// DialContext implements proxy.ContextDialer. go-git passes a context with no
// deadline, so the dial runs under the snapshot context instead.
func (d deadlineDialer) DialContext(_ context.Context, network, addr string) (net.Conn, error) {
	conn, err := proxy.Dial(d.ctx, network, addr)
	if err != nil {
		return nil, err
	}
	// Closing the connection when the snapshot context ends interrupts a
	// handshake or transfer blocked on it, and the snapshot cancels its
	// context when it returns, so the connection never outlives the snapshot.
	// The close is the only bound: an I/O deadline on the connection set to
	// the context's deadline could fire before the context records its
	// expiry, and the snapshot would then fail without the deadline error
	// that names the setting. AfterFunc runs only after the context's Err is
	// set.
	context.AfterFunc(d.ctx, func() { _ = conn.Close() })
	return conn, nil
}
