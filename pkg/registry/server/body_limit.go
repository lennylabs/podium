package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// DefaultMaxRequestBodyBytes is the §13.12 default of
// PODIUM_REQUEST_MAX_BODY_BYTES. A body of this size holds a full §7.6.2
// batch request of IDs at the §4.2 length limit, each also named in
// version_pins and layer_pins.
//
// Spec: §7.2.1 (Request body limit), §13.12
const DefaultMaxRequestBodyBytes int64 = 4 << 20

// requestTooLargeCode is the §6.10 code of a request whose body is larger
// than the registry's limit.
//
// Spec: §6.10, §7.2.1 (Request body limit)
const requestTooLargeCode = "registry.request_too_large"

// bodyLimit is a configured request body limit in bytes. The zero value, and
// any value that is not positive, is DefaultMaxRequestBodyBytes, so a Server
// or LayerEndpoint built without the option still bounds every body it reads.
type bodyLimit int64

// bytes returns the limit in force.
func (l bodyLimit) bytes() int64 {
	if l > 0 {
		return int64(l)
	}
	return DefaultMaxRequestBodyBytes
}

// readBody reads the whole body of r under limit and reports whether the
// handler may go on. A body larger than the limit is answered with 413
// registry.request_too_large, whether its Content-Length declares the size,
// which refuses it before any byte is read, or it exceeds the limit as it is
// read. A body that cannot be read for another reason is answered with 400
// registry.invalid_argument. Either refusal comes before the handler acts, so
// the refused request has no effect.
//
// A handler calls it after every refusal that does not need the body, such as
// a failed authentication, a read-only refusal, or a missing operator token,
// so those refusals win over the size. The body is read whole rather than
// decoded from the stream, so bytes after a JSON value count against the
// limit as well.
//
// Spec: §7.2.1 (Request body limit)
func readBody(w http.ResponseWriter, r *http.Request, limit bodyLimit) ([]byte, bool) {
	n := limit.bytes()
	if r.ContentLength > n {
		writeRequestTooLarge(w, n)
		return nil, false
	}
	if r.Body == nil {
		return nil, true
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, n))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeRequestTooLarge(w, n)
		return nil, false
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", "read request body: "+err.Error())
		return nil, false
	}
	return raw, true
}

// decodeBody reads the body of r under limit, as readBody does, and decodes
// its first JSON value into v. A value that does not decode is answered with
// 400 registry.invalid_argument carrying the decoder's error, which is what
// each caller answered before the limit existed.
//
// Spec: §7.2.1 (Request body limit)
func decodeBody(w http.ResponseWriter, r *http.Request, limit bodyLimit, v any) bool {
	raw, ok := readBody(w, r, limit)
	if !ok {
		return false
	}
	if err := json.NewDecoder(bytes.NewReader(raw)).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", err.Error())
		return false
	}
	return true
}

// writeRequestTooLarge writes the §6.10 registry.request_too_large envelope
// for a body larger than limit bytes. The retryable flag and the suggested
// action come from errorCodeRegistry.
//
// Spec: §6.10, §7.2.1 (Request body limit)
func writeRequestTooLarge(w http.ResponseWriter, limit int64) {
	writeErrorDetails(w, http.StatusRequestEntityTooLarge, requestTooLargeCode,
		fmt.Sprintf("The request body is larger than the registry's limit of %d bytes.", limit),
		map[string]any{"limit_bytes": limit})
}
