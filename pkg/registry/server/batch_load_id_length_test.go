package server_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/pkg/layer"
)

// Spec: §4.2 (Length of canonical IDs), §7.6.2 (Wire format) — a batch that
// lists an ID longer than 1024 characters is refused as a whole with
// registry.invalid_argument and the id_length constraint, and the message
// gives the limit and holds no part of the ID. An ID of 1024 characters,
// counted in code points, is not refused by the rule.
func TestBatchLoad_IDLengthRefusesWholeBatch(t *testing.T) {
	t.Parallel()
	url := bodyLimitServer(t) + "/v1/artifacts:batchLoad"
	batch := func(ids ...string) io.Reader {
		b, _ := json.Marshal(map[string]any{"ids": ids})
		return strings.NewReader(string(b))
	}
	long := testharness.LongID("q", 1025)
	status, body := sendBody(t, http.MethodPost, url, batch("team/x", long))
	var env struct {
		Code    string         `json:"code"`
		Message string         `json:"message"`
		Details map[string]any `json:"details"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	if status != http.StatusBadRequest || env.Code != "registry.invalid_argument" ||
		len(env.Details) != 1 || env.Details["constraint"] != layer.IDLengthConstraint {
		t.Fatalf("batch with a 1025-character ID: %d %s, want 400 registry.invalid_argument with id_length", status, body)
	}
	if !strings.Contains(env.Message, "1024") || strings.Contains(string(body), "qqqq") {
		t.Errorf("message %q omits the limit or holds part of the ID", env.Message)
	}
	for _, id := range []string{testharness.LongID("q", 1024), testharness.LongID("é", 1024)} {
		status, body = sendBody(t, http.MethodPost, url, batch("team/x", id))
		if status != http.StatusOK || strings.Contains(string(body), layer.IDLengthConstraint) {
			t.Errorf("batch with a 1024-character ID: %d %.200s, want 200", status, body)
		}
	}
}
