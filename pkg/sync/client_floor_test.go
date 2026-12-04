package sync

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// recordingTransport answers every request with a refusal and records the
// path of each request it carried.
type recordingTransport struct {
	paths chan string
}

func (r recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.paths <- req.URL.Path
	return &http.Response{
		StatusCode: http.StatusBadRequest,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"code":"registry.client_version_unsupported","message":"update"}`)),
		Request:    req,
	}, nil
}

// Spec: §7.2.3 — the watch stream, like the one-shot fetches, is built on
// http.DefaultClient's transport when the caller passes no client, so the
// podium CLI's refusal check installed there reaches the /v1/events
// subscription of podium sync --watch.
func TestStreamServerEvents_UsesTheDefaultClientTransport(t *testing.T) {
	prev := http.DefaultClient.Transport
	rec := recordingTransport{paths: make(chan string, 4)}
	http.DefaultClient.Transport = rec
	t.Cleanup(func() { http.DefaultClient.Transport = prev })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	trigger := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		streamServerEvents(ctx, "http://registry.invalid", nil, "", "name=cli&version=0.7.0", trigger)
	}()
	select {
	case path := <-rec.paths:
		if path != "/v1/events" {
			t.Errorf("the stream requested %s, want /v1/events", path)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the watch stream did not go through http.DefaultClient's transport")
	}
	cancel()
	<-done
}

// Spec: §7.2.3 — a one-shot fetch with no client passed uses the same
// transport.
func TestDefaultClient_CarriesTheDefaultClientTransport(t *testing.T) {
	prev := http.DefaultClient.Transport
	rec := recordingTransport{paths: make(chan string, 1)}
	http.DefaultClient.Transport = rec
	t.Cleanup(func() { http.DefaultClient.Transport = prev })
	if c := defaultClient(time.Second); c.Transport != http.RoundTripper(rec) || c.Timeout != time.Second {
		t.Errorf("defaultClient = %+v, want the default client's transport and the timeout", c)
	}
}
