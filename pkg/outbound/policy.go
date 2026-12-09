// Package outbound builds every outbound client of Podium's own code: the
// HTTP clients and transports, the TLS client configurations, the Postgres
// connections, the dialer and SMTP client of notification email, and the
// clients that third-party libraries take. It applies the §13.12
// cryptography profile.
//
// Under default it returns the client each surface used before the profile
// existed, so no behavior changes. Under cnsa2 each surface without a bare
// exception gets its own transport, with its own connection pool and TLS
// session cache, whose TLS configuration offers TLS 1.3 alone with the CNSA
// 2.0 groups and whose VerifyConnection refuses a session the profile does
// not admit. No transport serves two surfaces, because VerifyConnection runs
// once per handshake and a reused connection carries the decision of the
// surface that opened it.
//
// A static test fails when code outside this package constructs an outbound
// client, so every outbound connection of the module passes through here.
//
// Spec: §13.12 (Cryptography profile)
package outbound

import (
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"

	"github.com/lennylabs/podium/pkg/cryptoprofile"
)

// Policy builds the outbound clients of one process under its cryptography
// settings.
type Policy struct {
	s cryptoprofile.Settings
	// proxy selects the proxy of a request; nil uses the environment, as
	// http.DefaultTransport does. Tests substitute it, because
	// http.ProxyFromEnvironment reads the environment once.
	proxy func(*http.Request) (*url.URL, error)
	// consumerWrap wraps the transport of every consumer client, such as
	// the client version floor of the podium CLI. Nil wraps nothing.
	consumerWrap func(http.RoundTripper) http.RoundTripper
	// refusalLog receives one line for each TLS session the profile refuses
	// on a surface, on the registry, where the refusal takes the surface's
	// own failure path. Nil logs nothing; a consumer reports the refusal
	// through the error it returns.
	refusalLog func(format string, args ...any)

	// mu guards transports, which holds the one transport of each surface
	// that has no bare exception under cnsa2, built on first use and reused
	// for the life of the policy.
	mu         sync.Mutex
	transports map[cryptoprofile.Surface]*http.Transport
}

// Option configures a Policy.
type Option func(*Policy)

// WithConsumerWrap wraps the transport of every client ConsumerClient
// returns.
func WithConsumerWrap(wrap func(http.RoundTripper) http.RoundTripper) Option {
	return func(p *Policy) { p.consumerWrap = wrap }
}

// WithRefusalLog logs each TLS session the profile refuses, naming the
// surface, the peer's host, and the check that failed.
func WithRefusalLog(logf func(format string, args ...any)) Option {
	return func(p *Policy) { p.refusalLog = logf }
}

// WithProxy sets the proxy function of every transport the policy builds.
func WithProxy(proxy func(*http.Request) (*url.URL, error)) Option {
	return func(p *Policy) { p.proxy = proxy }
}

// New returns the policy of settings s.
func New(s cryptoprofile.Settings, opts ...Option) *Policy {
	p := &Policy{s: s, transports: map[cryptoprofile.Surface]*http.Transport{}}
	for _, o := range opts {
		o(p)
	}
	return p
}

// Settings returns the cryptography settings of the policy.
func (p *Policy) Settings() cryptoprofile.Settings { return p.s }

// strict reports whether the profile constrains surface: cnsa2 with no bare
// exception. A bare exception admits what the surface does under default.
func (p *Policy) strict(surface cryptoprofile.Surface) bool {
	return p.s.CNSA2() && p.s.Level(surface) != cryptoprofile.BareEntry
}

// processPolicy is the policy of the process. Each binary installs the one
// its settings select at start, before it builds a client, and nothing
// changes it afterwards, so the value is read without a lock. A library
// caller that installs none gets the default profile, which returns the
// clients of default.
var processPolicy atomic.Pointer[Policy]

// SetDefault installs the policy of the process.
func SetDefault(p *Policy) { processPolicy.Store(p) }

// Default returns the policy of the process, or the default profile's when
// none is installed.
func Default() *Policy {
	if p := processPolicy.Load(); p != nil {
		return p
	}
	return defaultPolicy
}

// defaultPolicy is the policy of the default profile with no option.
var defaultPolicy = New(cryptoprofile.Settings{})
