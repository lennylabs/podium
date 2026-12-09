package tracing

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/outbound"
)

// Init installs the W3C propagator even with tracing off, so the bridge and
// registry inject and extract trace context regardless of export. A trace
// context injected into a carrier round-trips back through extraction.
func TestInit_InstallsW3CPropagator(t *testing.T) {
	t.Setenv("PODIUM_TRACING", "")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")

	shutdown, err := Init(context.Background(), "test")
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = shutdown(context.Background()) })

	tid, _ := trace.TraceIDFromHex("0102030405060708090a0b0c0d0e0f10")
	sid, _ := trace.SpanIDFromHex("0102030405060708")
	sc := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: tid, SpanID: sid, TraceFlags: trace.FlagsSampled,
	})
	ctx := trace.ContextWithSpanContext(context.Background(), sc)

	carrier := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, carrier)
	if carrier.Get("traceparent") == "" {
		t.Fatal("propagator did not inject a traceparent header")
	}

	got := trace.SpanContextFromContext(
		otel.GetTextMapPropagator().Extract(context.Background(), carrier))
	if got.TraceID() != tid {
		t.Errorf("extracted trace id %s, want %s", got.TraceID(), tid)
	}
}

// PODIUM_TRACING=stdout configures an exporter and a working shutdown.
func TestInit_StdoutExporter(t *testing.T) {
	t.Setenv("PODIUM_TRACING", "stdout")
	shutdown, err := Init(context.Background(), "test")
	if err != nil {
		t.Fatalf("Init(stdout): %v", err)
	}
	if err := shutdown(context.Background()); err != nil {
		t.Errorf("shutdown: %v", err)
	}
}

// An unrecognized PODIUM_TRACING value is a configuration error.
func TestInit_RejectsUnknownMode(t *testing.T) {
	t.Setenv("PODIUM_TRACING", "jaeger")
	if _, err := Init(context.Background(), "test"); err == nil {
		t.Fatal("Init accepted an unknown PODIUM_TRACING value")
	}
}

// Spec: §13.12 — CheckConfig refuses the PODIUM_TRACING values Init refuses,
// with the same message, and accepts every value Init accepts.
func TestCheckConfig_MatchesInit(t *testing.T) {
	for _, mode := range []string{"", "  ", "off", "none", "false", "stdout", "otlp", "jaeger"} {
		t.Setenv("PODIUM_TRACING", mode)
		checkErr := CheckConfig()
		shutdown, initErr := Init(context.Background(), "test")
		if initErr == nil {
			_ = shutdown(context.Background())
		}
		if (checkErr == nil) != (initErr == nil) {
			t.Errorf("PODIUM_TRACING=%q: CheckConfig = %v, Init = %v", mode, checkErr, initErr)
			continue
		}
		if checkErr != nil && checkErr.Error() != initErr.Error() {
			t.Errorf("PODIUM_TRACING=%q: CheckConfig = %q, Init = %q", mode, checkErr, initErr)
		}
	}
}

// Spec: §13.12 (Client certificates, Posture) — the OTLP selection and the
// endpoint that the cryptography profile reads.
func TestUsesOTLPAndEndpoint(t *testing.T) {
	t.Setenv("PODIUM_TRACING", "")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	if UsesOTLP() || OTLPEndpoint() != "" {
		t.Fatal("tracing off reads as OTLP")
	}
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "https://otel.acme.com")
	if !UsesOTLP() || OTLPEndpoint() != "https://otel.acme.com" {
		t.Fatal("the general endpoint")
	}
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "http://traces.acme.com")
	if OTLPEndpoint() != "http://traces.acme.com" {
		t.Fatal("the traces endpoint does not come first")
	}
	t.Setenv("PODIUM_TRACING", "bogus")
	if UsesOTLP() {
		t.Fatal("an invalid PODIUM_TRACING reads as OTLP")
	}
}

// Spec: §13.12 (TLS under cnsa2, Client certificates) — under cnsa2 the
// OTLP exporter takes the tracing surface's client, which reads the OTEL_
// CA file, client certificate, and timeout.
func TestNewOTLPExporter_UnderCNSA2(t *testing.T) {
	s, err := cryptoprofile.Parse("cnsa2", true, "")
	if err != nil {
		t.Fatal(err)
	}
	prev := outbound.Default()
	outbound.SetDefault(outbound.New(s))
	t.Cleanup(func() { outbound.SetDefault(prev) })
	t.Setenv("PODIUM_TRACING", "otlp")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "https://otel.acme.com:4318")
	t.Setenv("OTEL_EXPORTER_OTLP_TIMEOUT", "2500")
	if otlpTimeout() != 2500*time.Millisecond {
		t.Fatalf("timeout = %v", otlpTimeout())
	}
	exp, err := newExporter(context.Background())
	if err != nil || exp == nil {
		t.Fatalf("exporter = %v, %v", exp, err)
	}
	_ = exp.Shutdown(context.Background())
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.pem")
	_ = os.WriteFile(bad, []byte("no certificate"), 0o600)
	for name, env := range map[string][2]string{
		"missing CA":     {"OTEL_EXPORTER_OTLP_CERTIFICATE", filepath.Join(dir, "absent.pem")},
		"CA without one": {"OTEL_EXPORTER_OTLP_CERTIFICATE", bad},
		"client cert":    {"OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE", bad},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(env[0], env[1])
			if _, err := newExporter(context.Background()); err == nil {
				t.Fatalf("%s was accepted", name)
			}
		})
	}
	t.Setenv("OTEL_EXPORTER_OTLP_TIMEOUT", "x")
	if otlpTimeout() != 10*time.Second {
		t.Fatal("the default timeout")
	}
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_TIMEOUT", "750")
	if otlpTimeout() != 750*time.Millisecond {
		t.Fatal("the traces-specific timeout does not come first")
	}
}
