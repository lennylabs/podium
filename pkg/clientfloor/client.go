package clientfloor

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/outbound"
)

// MaxRenderedCodePoints is the number of code points a client keeps of a
// rendered message.
//
// Spec: §7.2.3
const MaxRenderedCodePoints = 1024

// maxRefusalBody bounds how much of a 400 response body the client
// transport reads to look for a refusal. A refusal envelope is far smaller.
const maxRefusalBody = 64 << 10

// RenderMessage prepares a refusal message for display, whatever the
// registry sent: it replaces invalid UTF-8 with U+FFFD, removes every
// control character, and keeps the first 1024 code points, so the message
// cannot write a terminal escape sequence to a terminal or a host. An empty
// result is replaced by the code.
//
// Spec: §7.2.3
func RenderMessage(message string) string {
	if out := Render(message); out != "" {
		return out
	}
	return Code
}

// Render applies the §7.2.3 client rendering to any text a client shows: it
// replaces invalid UTF-8 with U+FFFD, removes every control character, and
// keeps the first 1024 code points. Unlike RenderMessage it returns an empty
// result as it is, so the caller chooses the fallback.
//
// Spec: §6.1.1 (Resource requests), §7.2.3
func Render(text string) string {
	text = strings.ToValidUTF8(text, "\uFFFD")
	var b strings.Builder
	n := 0
	for _, r := range text {
		if isControl(r) {
			continue
		}
		if n == MaxRenderedCodePoints {
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// ClientRefusal is a refusal as a client decodes it from a response body:
// the rendered message and the details the registry sent.
type ClientRefusal struct {
	Message         string
	Details         map[string]any
	SuggestedAction string
}

// ParseRefusal decodes body as a §6.10 envelope and reports whether it is a
// floor refusal. A client identifies the refusal by the code alone. The
// returned message is already rendered.
//
// Spec: §7.2.3
func ParseRefusal(body []byte) (ClientRefusal, bool) {
	var env struct {
		Code            string         `json:"code"`
		Message         string         `json:"message"`
		Details         map[string]any `json:"details"`
		SuggestedAction string         `json:"suggested_action"`
	}
	if json.Unmarshal(body, &env) != nil || env.Code != Code {
		return ClientRefusal{}, false
	}
	return ClientRefusal{
		Message:         RenderMessage(env.Message),
		Details:         env.Details,
		SuggestedAction: RenderMessage(env.SuggestedAction),
	}, true
}

// Transport is an http.RoundTripper that reports a floor refusal to
// OnRefusal. The podium CLI installs it so every command, whatever its
// call site, reacts to a refusal the same way. Only the answer to a request
// that carried X-Podium-Client is examined: a Podium client sends the header
// on every request to the registry's control plane and on no other request
// (§7.2.2), so a 400 from object storage, an identity provider, or any
// other host, whatever its body, never ends a command. A hop of a redirect
// to another host is not examined either. Only a 400 response
// is read, because the registry answers every refusal with 400; the
// response is returned with its body intact when OnRefusal returns.
//
// Spec: §7.2.3
type Transport struct {
	// Base performs the request; nil uses http.DefaultTransport as it was
	// when the Transport was built.
	Base http.RoundTripper
	// OnRefusal is called with each refusal before the response returns.
	OnRefusal func(ClientRefusal)
}

// RoundTrip implements http.RoundTripper.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.Base
	if base == nil {
		base = outbound.Default().Transport(cryptoprofile.RegistryClient)
	}
	resp, err := base.RoundTrip(req)
	if err != nil || resp.StatusCode != http.StatusBadRequest || t.OnRefusal == nil || req.Header.Get(audit.ClientHeader) == "" {
		return resp, err
	}
	// http.Client forwards X-Podium-Client when it follows a redirect, and it
	// calls RoundTrip once per hop, so the request of a hop on another host
	// still carries the header. Only a hop on the host the client first sent
	// the request to answers for the registry.
	if originalRequest(req).URL.Host != req.URL.Host {
		return resp, nil
	}
	head, readErr := io.ReadAll(io.LimitReader(resp.Body, maxRefusalBody))
	resp.Body = readCloser{Reader: io.MultiReader(bytes.NewReader(head), resp.Body), closer: resp.Body}
	if readErr != nil {
		return resp, nil
	}
	if ref, ok := ParseRefusal(head); ok {
		t.OnRefusal(ref)
	}
	return resp, nil
}

// originalRequest follows the redirect chain that http.Client records in
// Request.Response back to the request the client first sent.
func originalRequest(req *http.Request) *http.Request {
	for req.Response != nil && req.Response.Request != nil {
		req = req.Response.Request
	}
	return req
}

// readCloser re-attaches the original body's Close to a reader that replays
// the bytes RoundTrip already read.
type readCloser struct {
	io.Reader
	closer io.Closer
}

func (r readCloser) Close() error { return r.closer.Close() }

// RefusalError is a refusal that a client met on a request whose answer it
// otherwise maps to its own errors, such as an attestation bundle fetch. The
// code that receives it passes it on unchanged, so the refusal reaches the
// user as the refusal rather than as the failure the status would map to.
//
// Spec: §7.2.3
type RefusalError struct {
	ClientRefusal
}

// Error returns the code and the rendered message.
func (e *RefusalError) Error() string {
	return Code + ": " + e.Message
}

// RefusalFromResponse reads the body of a 400 response and returns the
// refusal it carries, or nil. A response with another status, or a body
// that is no refusal, returns nil. The body is consumed.
//
// Spec: §7.2.3
func RefusalFromResponse(resp *http.Response) *RefusalError {
	if resp == nil || resp.StatusCode != http.StatusBadRequest {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRefusalBody))
	if err != nil {
		return nil
	}
	ref, ok := ParseRefusal(body)
	if !ok {
		return nil
	}
	return &RefusalError{ClientRefusal: ref}
}
