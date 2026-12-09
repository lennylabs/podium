package outbound

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/lennylabs/podium/pkg/cryptoprofile"
)

// Transport returns the transport of surface. Under default, and on a
// surface with a bare exception, it is http.DefaultTransport, the transport
// every surface used before the profile existed. Under cnsa2 it is the one
// transport of the surface: a clone of http.DefaultTransport, which keeps its
// handshake timeout and HTTP/2 negotiation, with the strict TLS
// configuration, which applies to a direct session and to a session through
// a proxy alike.
//
// Spec: §13.12 (TLS under default, TLS under cnsa2)
func (p *Policy) Transport(surface cryptoprofile.Surface) http.RoundTripper {
	if !p.strict(surface) {
		if p.proxy != nil {
			return p.cachedTransport(surface, nil)
		}
		return http.DefaultTransport
	}
	return p.cachedTransport(surface, p.TLSConfig(surface))
}

// cachedTransport returns the transport of surface, building it on first
// use with cfg as its TLS configuration.
func (p *Policy) cachedTransport(surface cryptoprofile.Surface, cfg *tls.Config) *http.Transport {
	p.mu.Lock()
	defer p.mu.Unlock()
	if t, ok := p.transports[surface]; ok {
		return t
	}
	t := p.baseTransport()
	t.TLSClientConfig = cfg
	p.transports[surface] = t
	return t
}

// baseTransport clones http.DefaultTransport and applies the proxy option.
func (p *Policy) baseTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	if p.proxy != nil {
		t.Proxy = p.proxy
	}
	return t
}

// TLSMaterial is the trust and identity a surface's TLS sessions carry
// beyond the defaults: a CA pool that replaces the system roots and a
// client certificate.
type TLSMaterial struct {
	RootCAs      *x509.CertPool
	Certificates []tls.Certificate
}

// TransportWith returns a new transport of surface whose TLS sessions carry
// material, such as the audit destinations' CA file and client
// certificate. The caller builds it once and keeps it, so the surface still
// has one transport. Under default it is a clone of http.DefaultTransport
// with the material alone.
//
// Spec: §13.12 (TLS under cnsa2, Client certificates)
func (p *Policy) TransportWith(surface cryptoprofile.Surface, m TLSMaterial) *http.Transport {
	cfg := p.TLSConfig(surface)
	if cfg == nil {
		cfg = &tls.Config{}
	}
	cfg.RootCAs = m.RootCAs
	cfg.Certificates = m.Certificates
	t := p.baseTransport()
	t.TLSClientConfig = cfg
	return t
}

// ClientOption configures a client Client or ConsumerClient builds.
type ClientOption func(*clientOptions)

type clientOptions struct {
	timeout       time.Duration
	checkRedirect func(*http.Request, []*http.Request) error
	wrap          func(http.RoundTripper) http.RoundTripper
	transport     http.RoundTripper
	other         cryptoprofile.Surface
	set           bool
}

// WithTimeout sets the client's overall timeout.
func WithTimeout(d time.Duration) ClientOption {
	return func(o *clientOptions) { o.timeout, o.set = d, true }
}

// WithCheckRedirect sets the client's redirect policy.
func WithCheckRedirect(f func(*http.Request, []*http.Request) error) ClientOption {
	return func(o *clientOptions) { o.checkRedirect, o.set = f, true }
}

// WithWrap wraps the client's transport, such as with tracing.
func WithWrap(wrap func(http.RoundTripper) http.RoundTripper) ClientOption {
	return func(o *clientOptions) { o.wrap, o.set = wrap, true }
}

// WithTransport sets the transport a caller injected, such as a test's,
// in place of the surface's. The policy applies to the transports it builds,
// and an injected transport carries its caller's choice.
func WithTransport(t http.RoundTripper) ClientOption {
	return func(o *clientOptions) {
		if t != nil {
			o.transport, o.set = t, true
		}
	}
}

// WithOtherSurface sets the surface of a consumer client's requests to
// origins other than the registry's, objectstore by default, such as
// identity for a sign-in that reaches the identity provider.
func WithOtherSurface(surface cryptoprofile.Surface) ClientOption {
	return func(o *clientOptions) { o.other = surface }
}

// Client returns an HTTP client of surface. With no option under default it
// returns http.DefaultClient, the client the surfaces that took no client
// used before, so a hook a process installed on it still applies.
//
// Spec: §13.12 (TLS under default, TLS under cnsa2)
func (p *Policy) Client(surface cryptoprofile.Surface, opts ...ClientOption) *http.Client {
	o := clientOptions{}
	for _, f := range opts {
		f(&o)
	}
	if !o.set && !p.strict(surface) && p.proxy == nil {
		return http.DefaultClient
	}
	rt := o.transport
	if rt == nil {
		rt = p.Transport(surface)
	}
	return p.build(rt, o)
}

// build assembles a client over rt.
func (p *Policy) build(rt http.RoundTripper, o clientOptions) *http.Client {
	if o.wrap != nil {
		rt = o.wrap(rt)
	}
	return &http.Client{Transport: rt, Timeout: o.timeout, CheckRedirect: o.checkRedirect}
}

// ConsumerClient returns the client of a consumer of the registry at
// registry: a request to the registry's origin belongs to registry-client,
// and any other request, such as a presigned fetch, to objectstore or the
// surface WithOtherSurface names. An empty registry sends every request on
// registry-client, for a client whose requests all go to the registry. The
// policy's consumer wrap applies to the transport the policy builds; a
// transport the caller injects carries its own.
//
// Spec: §13.12 (TLS under cnsa2, Surfaces)
func (p *Policy) ConsumerClient(registry string, opts ...ClientOption) *http.Client {
	o := clientOptions{}
	for _, f := range opts {
		f(&o)
	}
	if o.transport != nil {
		return p.build(o.transport, o)
	}
	if o.other == "" {
		o.other = cryptoprofile.ObjectStore
	}
	rt := p.consumerTransport(registry, o.other)
	if p.consumerWrap != nil {
		rt = p.consumerWrap(rt)
	}
	return p.build(rt, o)
}

// consumerTransport routes a consumer's requests by origin.
func (p *Policy) consumerTransport(registry string, otherSurface cryptoprofile.Surface) http.RoundTripper {
	reg := p.Transport(cryptoprofile.RegistryClient)
	other := p.Transport(otherSurface)
	if registry == "" || reg == other {
		return reg
	}
	return &originRouter{origin: originOf(registry), registry: reg, other: other}
}

// originRouter sends a request to the registry's origin on one transport
// and every other request on another.
type originRouter struct {
	origin          string
	registry, other http.RoundTripper
}

// RoundTrip implements http.RoundTripper.
func (r *originRouter) RoundTrip(req *http.Request) (*http.Response, error) {
	if originOf(req.URL.String()) == r.origin {
		return r.registry.RoundTrip(req)
	}
	return r.other.RoundTrip(req)
}

// originOf returns the lower-cased scheme and host of a URL, with the
// scheme's default port made explicit, or "" when it does not parse.
func originOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		port = map[string]string{"https": "443", "http": "80"}[scheme]
	}
	return scheme + "://" + host + ":" + port
}
