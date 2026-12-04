package server

import (
	"net/http"
	"net/url"

	"github.com/lennylabs/podium/pkg/registry/core"
)

// handleArtifactVersions serves GET /v1/artifact_versions, the §7.3.6 version
// list: the versions of one copy of an artifact, newest first, a page at a
// time. Any caller that can search can call it: the request passes through the
// same identity verification, tenant routing, and browser-session handling as
// /v1/search_artifacts, and the list holds only what the caller's identity can
// see under its read scopes. It loads no artifact, so it counts no use and is
// charged to no quota, and it is a read, so a read-only registry serves it.
//
// Spec: §7.3.6 (Version list)
func (s *Server) handleArtifactVersions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "registry.invalid_argument",
			"method not allowed: "+r.Method)
		return
	}
	query, err := versionListQueryFromURL(r.URL.Query())
	if err != nil {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", err.Error())
		return
	}
	list, err := s.core.ArtifactVersions(r.Context(), s.identity(r), query)
	if err != nil {
		s.writeCoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// versionListQueryFromURL reads the GET parameters. A limit that is not a
// positive integer is reported here, because the core reads zero as unset;
// the core checks every other parameter before it resolves anything. An empty
// layer is the absent layer.
func versionListQueryFromURL(q url.Values) (core.VersionListQuery, error) {
	limit, err := positiveParam(q, "limit")
	if err != nil {
		return core.VersionListQuery{}, err
	}
	return core.VersionListQuery{
		ArtifactID: q.Get("id"),
		Layer:      q.Get("layer"),
		Query:      q.Get("query"),
		Limit:      limit,
		Cursor:     q.Get("cursor"),
	}, nil
}
