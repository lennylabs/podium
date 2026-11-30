package serverboot

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"time"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/metrics"
	"github.com/lennylabs/podium/pkg/registry/server"
)

// mountMetrics decides whether the main listener serves /metrics and mounts
// it there, behind the bearer-token gate when PODIUM_METRICS_TOKEN is set. A
// separate PODIUM_METRICS_ADDR listener takes the endpoint off the main
// listener. With neither setting, the endpoint stays on the main listener only
// when that listener binds a loopback address, because on a reachable address
// it would hand tenant-wide activity, including the activity of layers a
// caller cannot see, to every caller of the API. A withheld endpoint is logged
// so an operator whose scrape starts failing finds the reason in the start log.
//
// Spec: §13.8 (Protecting /metrics)
func mountMetrics(mux *http.ServeMux, h http.Handler, cfg *Config) {
	switch {
	case cfg.metricsAddr != "":
		log.Printf("metrics: Prometheus endpoint served on the PODIUM_METRICS_ADDR listener, not on %s", cfg.bind)
		return
	case cfg.metricsToken != "":
		mux.Handle("/metrics", server.MetricsTokenGate(cfg.metricsToken, h))
		log.Printf("metrics: Prometheus endpoint mounted at /metrics (bearer token required)")
	case server.IsLoopbackBind(cfg.bind) && !cfg.declaresFrontingProxy():
		mux.Handle("/metrics", h)
		log.Printf("metrics: Prometheus endpoint mounted at /metrics")
	case server.IsLoopbackBind(cfg.bind):
		log.Printf("metrics: /metrics withheld on %s, because the configuration declares a proxy in front of the registry (trusted-headers, external, or PODIUM_TRUSTED_PROXY_SECRET) that would forward it to every client it admits; set PODIUM_METRICS_TOKEN to require a bearer token, or PODIUM_METRICS_ADDR to serve it on a separate listener", cfg.bind)
	default:
		log.Printf("metrics: /metrics withheld on the non-loopback bind %s; set PODIUM_METRICS_TOKEN to require a bearer token, or PODIUM_METRICS_ADDR to serve it on a separate listener", cfg.bind)
	}
}

// declaresFrontingProxy reports whether the configuration names a proxy in
// front of the registry: the trusted-headers and external identity providers
// exist for one, and a proxy secret authenticates one. Such a proxy reaches a
// loopback bind and forwards /metrics to every client it admits, so a loopback
// bind alone does not keep the endpoint from callers of the API.
//
// Spec: §13.8 (Protecting /metrics)
func (c *Config) declaresFrontingProxy() bool {
	return c.identityProvider == "trusted-headers" || c.identityProvider == server.ExternalIdentityProvider ||
		c.trustedProxySecret != ""
}

// startMetricsListener binds the PODIUM_METRICS_ADDR listener and serves
// /metrics on it alone, behind the token gate when a token is set. It returns
// a stop function that shuts the listener down; the serving goroutine exits
// when the listener closes. A bind failure is returned so the start is
// refused rather than running with an endpoint the operator asked for and
// cannot reach. With no address, it starts nothing.
//
// Spec: §13.8 (Protecting /metrics)
func startMetricsListener(cfg *Config, h http.Handler) (stop func(), err error) {
	if cfg.metricsAddr == "" || h == nil {
		return func() {}, nil
	}
	ln, err := net.Listen("tcp", cfg.metricsAddr)
	if err != nil {
		return nil, fmt.Errorf("serve: bind PODIUM_METRICS_ADDR %s: %w", cfg.metricsAddr, err)
	}
	mux := http.NewServeMux()
	mux.Handle("/metrics", server.MetricsTokenGate(cfg.metricsToken, h))
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if serr := srv.Serve(ln); serr != nil && !errors.Is(serr, http.ErrServerClosed) {
			log.Printf("metrics: listener on %s stopped: %v", ln.Addr(), serr)
		}
	}()
	log.Printf("metrics: Prometheus endpoint mounted at http://%s/metrics", ln.Addr())
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}, nil
}

// metricsSettingsError validates PODIUM_METRICS_TOKEN by the rules that apply
// to the operator token, and PODIUM_METRICS_ADDR as a host:port address. Both
// are ignored while metrics are off.
//
// Spec: §13.8 (Protecting /metrics)
func metricsSettingsError(token, addr string) error {
	if err := sharedTokenError("PODIUM_METRICS_TOKEN", token); err != nil {
		return err
	}
	if addr == "" {
		return nil
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return fmt.Errorf("config.invalid: PODIUM_METRICS_ADDR %q is not a host:port address: %w", addr, err)
	}
	// Every host that reaches a non-loopback address, such as every pod of a
	// cluster, would read the metrics, so the separate listener needs the
	// token there.
	if token == "" && !server.IsLoopbackBind(addr) {
		return fmt.Errorf("config.invalid: PODIUM_METRICS_ADDR %q is not a loopback address, so PODIUM_METRICS_TOKEN is required", addr)
	}
	return nil
}

// metricsEnabled reports whether the §13.8 Prometheus /metrics endpoint and
// its instrumentation are on. It defaults to enabled so the shipped Grafana
// dashboard resolves against a fresh deployment; PODIUM_METRICS=false (or
// 0/off/no) removes the endpoint and the per-request recording overhead.
func metricsEnabled() bool {
	if v := envBoolPtr("PODIUM_METRICS"); v != nil {
		return *v
	}
	return true
}

// auditObserver returns m as the §8.3 audit stream's observer, or a nil
// interface for a nil m. A typed-nil *metrics.Registry in the interface
// would be non-nil to the stream and panic on its first count, so
// PODIUM_METRICS=false must reach audit.Open as a nil interface.
//
// Spec: §8.3, §13.8
func auditObserver(m *metrics.Registry) audit.Observer {
	if m == nil {
		return nil
	}
	return m
}

// metricsLatencyObserver returns a server.LatencyObserver that records the
// §13.8 podium_request_total and podium_request_duration_seconds series, keyed
// by the operation endpoint name the server already derives.
func metricsLatencyObserver(m *metrics.Registry) server.LatencyObserver {
	return func(op string, status int, elapsed time.Duration) {
		m.ObserveRequest(op, status, elapsed)
	}
}

// combineObservers returns a LatencyObserver that fans each observation out to
// both sinks. Either may be nil. It lets the metrics recorder and the §7.1
// access log share the single WithLatencyObserver seam.
func combineObservers(a, b server.LatencyObserver) server.LatencyObserver {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	}
	return func(op string, status int, elapsed time.Duration) {
		a(op, status, elapsed)
		b(op, status, elapsed)
	}
}
