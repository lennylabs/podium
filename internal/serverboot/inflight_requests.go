package serverboot

import (
	"fmt"
	"net/http"
	"sort"
	"sync"
)

// maxInflightListed bounds the distinct requests the shutdown's drain line
// names. A client that holds many streams open with distinct paths would
// otherwise turn the one line into an unbounded write to the log.
const maxInflightListed = 20

// maxInflightPathBytes bounds the path written for one request, for the same
// reason: the request line admits a path far longer than a log line needs.
const maxInflightPathBytes = 256

// inflightRequests records the method and path of each request a handler is
// still serving, so a shutdown whose drain stops at the deadline names the
// requests that were still running. It records neither the query string nor a
// header nor the body, because those carry credentials and request content
// that a log line must not hold.
type inflightRequests struct {
	// mu guards running, the number of requests of each "METHOD path" key
	// that a handler has started and not returned.
	mu      sync.Mutex
	running map[string]int
}

// wrap returns next with each request counted while its handler runs.
func (f *inflightRequests) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := inflightKey(r)
		f.add(key, 1)
		defer f.add(key, -1)
		next.ServeHTTP(w, r)
	})
}

// add changes the count of key by delta and drops a key that reaches zero.
func (f *inflightRequests) add(key string, delta int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.running == nil {
		f.running = map[string]int{}
	}
	if f.running[key] += delta; f.running[key] <= 0 {
		delete(f.running, key)
	}
}

// still lists the requests a handler is still serving, sorted, with a count
// after a key that more than one request shares, and at most
// maxInflightListed entries followed by the number left out.
func (f *inflightRequests) still() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	keys := make([]string, 0, len(f.running))
	for key := range f.running {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]string, 0, min(len(keys), maxInflightListed+1))
	for i, key := range keys {
		if i == maxInflightListed {
			out = append(out, fmt.Sprintf("and %d more", len(keys)-i))
			break
		}
		if n := f.running[key]; n > 1 {
			key = fmt.Sprintf("%s (%d)", key, n)
		}
		out = append(out, key)
	}
	return out
}

// inflightKey is "METHOD path" for r. The path is the escaped form, so a
// percent-encoded control character stays encoded and cannot break the log
// line, and it is cut to maxInflightPathBytes. net/http admits only a token
// as the method.
func inflightKey(r *http.Request) string {
	path := r.URL.EscapedPath()
	if len(path) > maxInflightPathBytes {
		path = path[:maxInflightPathBytes] + "..."
	}
	return r.Method + " " + path
}
