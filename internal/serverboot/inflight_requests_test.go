package serverboot

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// Spec: §13.12 (PODIUM_SHUTDOWN_TIMEOUT) — a drain that stops at the deadline
// logs the method and path of each request still running, without its query
// string, and serveUntilShutdown returns an error that wraps the deadline.
func TestServeUntilShutdown_DeadlineLogsRequestsInFlight(t *testing.T) {
	logs := &syncBuffer{}
	prev := log.Writer()
	log.SetOutput(logs)
	defer log.SetOutput(prev)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	// The handlers and the clients end before the test returns, so a later
	// goroutine-leak check in the package does not attribute them to itself.
	var clients sync.WaitGroup
	defer func() {
		close(release)
		clients.Wait()
	}()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/events", func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-release
	})
	srv := &http.Server{Handler: mux}
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- serveUntilShutdown(ctx, func() {}, srv, ln, 300*time.Millisecond, nil) }()

	client := &http.Client{Timeout: 10 * time.Second}
	for i := 0; i < 2; i++ {
		clients.Add(1)
		go func() {
			defer clients.Done()
			if resp, err := client.Get("http://" + ln.Addr().String() + "/v1/events?token=secret-value"); err == nil {
				_ = resp.Body.Close()
			}
		}()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("the request did not reach its handler")
		}
	}
	cancel()
	select {
	case err := <-errc:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("serveUntilShutdown = %v, want an error wrapping context.DeadlineExceeded", err)
		}
		if err != nil && !strings.Contains(err.Error(), "drain the requests in flight") {
			t.Errorf("serveUntilShutdown = %v, want it to name the drain", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serveUntilShutdown did not return at the deadline")
	}
	out := logs.String()
	want := "shutdown: stopped waiting at the PODIUM_SHUTDOWN_TIMEOUT deadline for requests still in flight: GET /v1/events (2)"
	if !strings.Contains(out, want) {
		t.Errorf("log does not name the requests in flight\nwant %q\nlog:\n%s", want, out)
	}
	if strings.Contains(out, "secret-value") {
		t.Errorf("log holds the query string:\n%s", out)
	}
}

// Spec: §13.12 (PODIUM_SHUTDOWN_TIMEOUT) — the drain line is written only for
// a drain that stopped at the deadline, and names open connections when no
// handler is running.
func TestLogStoppedDrain(t *testing.T) {
	logs := &syncBuffer{}
	prev := log.Writer()
	log.SetOutput(logs)
	defer log.SetOutput(prev)

	logStoppedDrain(errors.New("listener closed"), []string{"GET /x"})
	if out := logs.String(); out != "" {
		t.Errorf("a drain that did not reach the deadline logged %q", out)
	}
	logStoppedDrain(context.DeadlineExceeded, nil)
	if out := logs.String(); !strings.Contains(out, "for connections still open with no request being handled") {
		t.Errorf("log = %q, want the open-connection line", out)
	}
}

// Spec: §13.12 (PODIUM_SHUTDOWN_TIMEOUT) — the list of requests in flight is
// bounded: a long path is cut, and the entries past the limit are counted.
func TestInflightRequests_StillIsBounded(t *testing.T) {
	f := &inflightRequests{}
	for i := 0; i < maxInflightListed+3; i++ {
		f.add(fmt.Sprintf("GET /p%02d", i), 1)
	}
	got := f.still()
	if len(got) != maxInflightListed+1 || got[len(got)-1] != "and 3 more" {
		t.Errorf("still() = %v, want %d entries and \"and 3 more\"", got, maxInflightListed)
	}
	for i := 0; i < maxInflightListed+3; i++ {
		f.add(fmt.Sprintf("GET /p%02d", i), -1)
	}
	if got := f.still(); len(got) != 0 {
		t.Errorf("still() after every request returned = %v, want none", got)
	}

	r := httptest.NewRequest(http.MethodGet, "/"+strings.Repeat("a", 2*maxInflightPathBytes)+"%0A", nil)
	key := inflightKey(r)
	if len(key) != len("GET ")+maxInflightPathBytes+len("...") {
		t.Errorf("inflightKey length = %d, want the path cut to %d bytes", len(key), maxInflightPathBytes)
	}
	if got := inflightKey(httptest.NewRequest(http.MethodGet, "/a%0Ab", nil)); got != "GET /a%0Ab" {
		t.Errorf("inflightKey = %q, want the escaped path", got)
	}
}
