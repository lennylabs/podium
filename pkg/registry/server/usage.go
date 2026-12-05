package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"

	"github.com/lennylabs/podium/pkg/registry/core"
)

// usageRequest is the POST /v1/usage body: the GET parameters as JSON.
type usageRequest struct {
	From        string   `json:"from"`
	To          string   `json:"to"`
	Days        *int     `json:"days"`
	Granularity string   `json:"granularity"`
	Layers      []string `json:"layers"`
	Artifacts   []string `json:"artifacts"`
	CopyLayer   string   `json:"copy_layer"`
	Types       []string `json:"types"`
	Query       string   `json:"query"`
	Sort        string   `json:"sort"`
	Order       string   `json:"order"`
	Limit       *int     `json:"limit"`
	Cursor      string   `json:"cursor"`
}

// handleUsage serves the §8.7 usage report. GET /v1/usage takes from, to,
// days, granularity, copy_layer, query, sort, order, limit, cursor, and
// repeated layer, artifact, and type query parameters, and POST /v1/usage
// takes the same parameters as a JSON body for a list too long for a query
// string. Any caller that can search can call it: the request passes through
// the same identity verification, tenant routing, and browser-session
// handling as /v1/search_artifacts, and every total covers only the layers
// the caller's identity can see (§4.6). Both methods are reads, so a
// read-only registry (§13.2.1) serves them.
//
// Spec: §8.7
func (s *Server) handleUsage(w http.ResponseWriter, r *http.Request) {
	var (
		query core.UsageQuery
		err   error
	)
	switch r.Method {
	case http.MethodGet:
		query, err = usageQueryFromURL(r.URL.Query())
	case http.MethodPost:
		// Spec: §7.2.1 (Request body limit) — a body over the limit is
		// refused with 413 before the report runs.
		raw, ok := readBody(w, r, s.maxBody)
		if !ok {
			return
		}
		query, err = usageQueryFromBody(bytes.NewReader(raw))
	default:
		writeError(w, http.StatusMethodNotAllowed, "registry.invalid_argument",
			"method not allowed: "+r.Method)
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", err.Error())
		return
	}
	query.Retention = s.usageRetentionDays
	if query.Retention <= 0 {
		query.Retention = DefaultUsageRetentionDays
	}
	report, err := s.core.UsageReport(r.Context(), s.identity(r), query)
	if err != nil {
		s.writeCoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}

// usageQueryFromURL reads the GET parameters. A days or limit that is not a
// positive integer is reported here, because the core reads zero as unset;
// the range checks run in the core for both methods.
func usageQueryFromURL(q url.Values) (core.UsageQuery, error) {
	query := core.UsageQuery{From: q.Get("from"), To: q.Get("to"), Granularity: q.Get("granularity"),
		LayerIDs: q["layer"], ArtifactIDs: q["artifact"], Types: q["type"], Query: q.Get("query"),
		Sort: q.Get("sort"), Order: q.Get("order"), Cursor: q.Get("cursor")}
	var err error
	if query.CopyLayer, err = copyLayerParam(q); err != nil {
		return core.UsageQuery{}, err
	}
	if query.Days, err = positiveParam(q, "days"); err != nil {
		return core.UsageQuery{}, err
	}
	if query.Limit, err = positiveParam(q, "limit"); err != nil {
		return core.UsageQuery{}, err
	}
	return query, nil
}

// copyLayerParam returns the copy_layer parameter, or "" when it is absent.
// An empty value counts as absent, so only a second non-empty value is a
// repeat, which the core cannot see once the query is parsed.
//
// Spec: §8.7
func copyLayerParam(q url.Values) (string, error) {
	var named []string
	for _, v := range q["copy_layer"] {
		if v != "" {
			named = append(named, v)
		}
	}
	if len(named) > 1 {
		return "", errors.New("copy_layer must not repeat")
	}
	if len(named) == 0 {
		return "", nil
	}
	return named[0], nil
}

// positiveParam returns the named parameter as a positive integer, or 0 when
// it is absent.
func positiveParam(q url.Values, name string) (int, error) {
	if !q.Has(name) {
		return 0, nil
	}
	n, err := strconv.Atoi(q.Get(name))
	if err != nil || n < 1 {
		return 0, errors.New(name + " must be a positive integer: " + q.Get(name))
	}
	return n, nil
}

// usageQueryFromBody reads the POST body.
func usageQueryFromBody(body io.Reader) (core.UsageQuery, error) {
	var req usageRequest
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return core.UsageQuery{}, errors.New("usage request body: " + err.Error())
	}
	query := core.UsageQuery{From: req.From, To: req.To, Granularity: req.Granularity,
		LayerIDs: req.Layers, ArtifactIDs: req.Artifacts, CopyLayer: req.CopyLayer, Types: req.Types, Query: req.Query,
		Sort: req.Sort, Order: req.Order, Cursor: req.Cursor}
	var err error
	if query.Days, err = positiveField(req.Days, "days"); err != nil {
		return core.UsageQuery{}, err
	}
	if query.Limit, err = positiveField(req.Limit, "limit"); err != nil {
		return core.UsageQuery{}, err
	}
	return query, nil
}

// positiveField returns a body member as a positive integer, or 0 when it is
// absent.
func positiveField(v *int, name string) (int, error) {
	if v == nil {
		return 0, nil
	}
	if *v < 1 {
		return 0, errors.New(name + " must be a positive integer: " + strconv.Itoa(*v))
	}
	return *v, nil
}
