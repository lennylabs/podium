package testharness

import (
	"net/http"
	"strings"
	"testing"
)

// A CloseIdleConnections between the moment a 304's connection enters the
// idle pool and the moment the response reaches the caller breaks the
// request on a transport with keep-alives on, and leaves it untouched on one
// with keep-alives off, which is the transport DisableDefaultKeepAlives
// configures.
func TestCloseIdleDuringBodilessResponse(t *testing.T) {
	t.Parallel()
	err := CloseIdleDuringBodilessResponse(t, &http.Transport{})
	if err == nil || !strings.Contains(err.Error(), "CloseIdleConnections called") {
		t.Errorf("keep-alives on: err = %v, want the request broken by CloseIdleConnections", err)
	}
	if err := CloseIdleDuringBodilessResponse(t, &http.Transport{DisableKeepAlives: true}); err != nil {
		t.Errorf("keep-alives off: %v, want the 304", err)
	}
}
