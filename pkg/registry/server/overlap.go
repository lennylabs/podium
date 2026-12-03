package server

import (
	"errors"
	"net/http"

	"github.com/lennylabs/podium/pkg/lint"
	"github.com/lennylabs/podium/pkg/registry/core"
)

// handleOverlap serves the §7.3.1 catalog overlap report, GET /v1/overlap.
// Any caller that can search can call it: the request passes through the same
// identity verification, tenant routing, and browser-session cookie handling
// as /v1/search_artifacts, and the report covers only what the caller's
// identity can see (§4.6). The optional threshold parameter must be a number
// from 0.5 to 1.0, the optional artifact parameter restricts the response to
// one artifact's diagnostics, and the optional layer parameter, accepted only
// with artifact, makes the response describe that layer's copy of the
// artifact. It reads stored records and issues no index
// query, and it is a read endpoint, so a read-only registry (§13.2.1) serves
// it.
//
// Spec: §7.3.1
func (s *Server) handleOverlap(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "registry.invalid_argument",
			"method not allowed: "+r.Method)
		return
	}
	q := r.URL.Query()
	query := core.OverlapQuery{ArtifactID: q.Get("artifact"), Layer: q.Get("layer")}
	if q.Has("threshold") {
		raw := q.Get("threshold")
		t, ok := lint.ParseSimilarity(raw)
		if !ok {
			writeError(w, http.StatusBadRequest, "registry.invalid_argument",
				"threshold must be a number from 0.5 to 1.0: "+raw)
			return
		}
		query.Threshold = &t
	}
	report, err := s.core.CatalogOverlap(r.Context(), s.identity(r), query)
	if err != nil {
		s.writeCoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}

// handleOverlapRebuild serves POST /v1/admin/overlap/rebuild, which computes
// the §7.3.1 overlap records of every served artifact of the caller's tenant
// and answers {computed, failed}. It is authorized as the re-embed endpoint
// is (§4.7): the per-tenant admin role, except on a deployment that
// authenticates no caller, where WithUnauthenticatedReembed admits the
// request. It is a write endpoint, so a read-only registry (§13.2.1) rejects
// it with registry.read_only.
//
// Spec: §7.3.1, §4.7
func (s *Server) handleOverlapRebuild(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "registry.invalid_argument",
			"method not allowed: "+r.Method)
		return
	}
	// Authorized as the re-embed endpoint is, including the operator token a
	// public-mode registry requires; an authorization the registry cannot
	// evaluate denies rather than admits.
	if err := s.authorizeOperatorPass(r); err != nil {
		writeError(w, http.StatusForbidden, "auth.forbidden", err.Error())
		return
	}
	if rejectIfReadOnly(w, s.mode) {
		return
	}
	res, err := s.core.RebuildOverlap(r.Context())
	if errors.Is(err, core.ErrOverlapUnavailable) {
		// Spec: §7.3.1, §6.10 — the check is off or no search index is
		// configured, so the same request fails until the operator changes
		// the configuration.
		writeError(w, http.StatusNotFound, "registry.overlap_rebuild_unavailable", err.Error())
		return
	}
	if err != nil {
		writeUnavailable(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
