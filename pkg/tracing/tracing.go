// Package tracing wires the §13.8 OpenTelemetry trace export and W3C Trace
// Context propagation for the registry and the MCP bridge. It installs the
// global propagator unconditionally (so inbound and outbound W3C context flows
// even with no exporter) and a batch span exporter only when one is configured.
//
// Tracing is off by default. It activates when PODIUM_TRACING names an exporter
// ("stdout" or "otlp") or when the standard OTEL_EXPORTER_OTLP_ENDPOINT /
// OTEL_EXPORTER_OTLP_TRACES_ENDPOINT is set. When off, spans created through
// Tracer() use the global no-op provider and are non-recording, so the
// instrumentation adds negligible overhead.
//
// spec: §13.8 Observability (OpenTelemetry trace export, W3C Trace Context).
package tracing

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/exporters/stdout/stdouttrace"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/outbound"
)

// scopeName is the instrumentation scope every Podium span is created under.
const scopeName = "github.com/lennylabs/podium"

// Tracer returns the process tracer Podium spans are created from. It resolves
// against the global provider, so it is a no-op tracer until Init installs an
// exporter-backed provider.
func Tracer() trace.Tracer { return otel.Tracer(scopeName) }

// Init installs the global W3C TraceContext + Baggage propagator and, when an
// exporter is configured, a batch span processor exporting to it for the named
// service. Every exported span passes through the §13.8 URL query scrub. The returned shutdown func flushes and stops the exporter; it is a
// no-op when tracing is off. A misconfigured PODIUM_TRACING value is an error.
func Init(ctx context.Context, service string) (func(context.Context) error, error) {
	// Always install the propagator so inbound traceparent extraction and
	// outbound injection work regardless of whether spans are exported.
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{}, propagation.Baggage{},
	))

	exp, err := newExporter(ctx)
	if err != nil {
		return nil, err
	}
	if exp == nil {
		return func(context.Context) error { return nil }, nil
	}
	tp := newProvider(exp, service)
	otel.SetTracerProvider(tp)
	return tp.Shutdown, nil
}

// newProvider returns the tracer provider Init installs: a batch processor
// over exp, wrapped so exported spans carry no URL query (§13.8), under the
// named service.
func newProvider(exp sdktrace.SpanExporter, service string) *sdktrace.TracerProvider {
	return sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(scrubExporter{exp}),
		sdktrace.WithResource(resource.NewSchemaless(
			attribute.String("service.name", service),
		)),
	)
}

// exporterKind is the span exporter the environment selects.
type exporterKind int

const (
	exporterNone exporterKind = iota
	exporterStdout
	exporterOTLP
)

// selectExporter reads the exporter the environment selects.
//
//   - PODIUM_TRACING=stdout writes spans to stdout (debugging and tests).
//   - PODIUM_TRACING=otlp, or a set OTEL_EXPORTER_OTLP[_TRACES]_ENDPOINT, uses
//     the OTLP/HTTP exporter, which honors the standard OTEL_ environment.
//   - unset / off / none / false leaves tracing disabled. A value of white
//     space alone counts as unset, as it does for every server variable
//     (§13.12).
func selectExporter() (exporterKind, error) {
	mode := os.Getenv("PODIUM_TRACING")
	if strings.TrimSpace(mode) == "" {
		mode = ""
	}
	otlpSet := os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" ||
		os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") != ""
	switch {
	case mode == "stdout":
		return exporterStdout, nil
	case mode == "otlp" || (otlpSet && mode == ""):
		return exporterOTLP, nil
	case mode == "" || mode == "off" || mode == "none" || mode == "false":
		return exporterNone, nil
	default:
		return exporterNone, fmt.Errorf("unknown PODIUM_TRACING value %q (want stdout, otlp, or off)", mode)
	}
}

// CheckConfig returns the error Init returns for a PODIUM_TRACING value it
// does not recognize, without building an exporter or installing anything,
// so the registry refuses such a value before any side effect of its start.
//
// Spec: §13.12
func CheckConfig() error {
	_, err := selectExporter()
	return err
}

// UsesOTLP reports whether the environment selects the OTLP/HTTP exporter.
// The registry's cryptography profile reads it to decide whether the OTLP
// client certificate is in use.
//
// Spec: §13.12 (Client certificates)
func UsesOTLP() bool {
	kind, err := selectExporter()
	return err == nil && kind == exporterOTLP
}

// OTLPEndpoint returns the OTLP trace endpoint the environment names, the
// traces-specific variable first, or "" when neither is set.
func OTLPEndpoint() string {
	if v := os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"); v != "" {
		return v
	}
	return os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")
}

// newExporter builds the span exporter selectExporter names, or nil when
// tracing is off.
func newExporter(ctx context.Context) (sdktrace.SpanExporter, error) {
	kind, err := selectExporter()
	if err != nil {
		return nil, err
	}
	switch kind {
	case exporterStdout:
		return stdouttrace.New()
	case exporterOTLP:
		return newOTLPExporter(ctx)
	default:
		return nil, nil
	}
}

// newOTLPExporter builds the OTLP/HTTP exporter. Under default the exporter
// builds its own client from the OTEL_ environment. Under cnsa2 the tracing
// surface's client of the outbound policy carries the exporter's TLS, and
// because an exporter given a client ignores the TLS and timeout variables,
// the client reads them: the CA file, the client certificate and key, and
// the timeout, each in its traces-specific form first.
//
// Spec: §13.12 (TLS under cnsa2, Client certificates)
func newOTLPExporter(ctx context.Context) (sdktrace.SpanExporter, error) {
	p := outbound.Default()
	if p.TLSConfig(cryptoprofile.Tracing) == nil {
		return otlptracehttp.New(ctx)
	}
	material, err := otlpTLSMaterial()
	if err != nil {
		return nil, err
	}
	client := p.Client(cryptoprofile.Tracing,
		outbound.WithTransport(p.TransportWith(cryptoprofile.Tracing, material)),
		outbound.WithTimeout(otlpTimeout()))
	return otlptracehttp.New(ctx, otlptracehttp.WithHTTPClient(client))
}

// otlpEnv returns the traces-specific form of an OTEL_EXPORTER_OTLP_
// variable, or its general form.
func otlpEnv(suffix string) string {
	if v := os.Getenv("OTEL_EXPORTER_OTLP_TRACES_" + suffix); v != "" {
		return v
	}
	return os.Getenv("OTEL_EXPORTER_OTLP_" + suffix)
}

// otlpTLSMaterial reads the CA file and the client certificate pair the
// OTEL_ environment names.
func otlpTLSMaterial() (outbound.TLSMaterial, error) {
	var m outbound.TLSMaterial
	if path := otlpEnv("CERTIFICATE"); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return m, fmt.Errorf("tracing: read the OTLP CA file %s: %w", path, err)
		}
		m.RootCAs = x509.NewCertPool()
		if !m.RootCAs.AppendCertsFromPEM(data) {
			return m, fmt.Errorf("tracing: the OTLP CA file %s holds no certificate", path)
		}
	}
	cert, key := otlpEnv("CLIENT_CERTIFICATE"), otlpEnv("CLIENT_KEY")
	if cert != "" || key != "" {
		pair, err := tls.LoadX509KeyPair(cert, key)
		if err != nil {
			return m, fmt.Errorf("tracing: load the OTLP client certificate: %w", err)
		}
		m.Certificates = []tls.Certificate{pair}
	}
	return m, nil
}

// otlpTimeout is the exporter timeout the OTEL_ environment names, in
// milliseconds, or the exporter's 10-second default.
func otlpTimeout() time.Duration {
	if ms, err := strconv.Atoi(otlpEnv("TIMEOUT")); err == nil && ms > 0 {
		return time.Duration(ms) * time.Millisecond
	}
	return 10 * time.Second
}
