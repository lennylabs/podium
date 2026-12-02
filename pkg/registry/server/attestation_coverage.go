package server

import "net/http"

// handleAttestationCoverage serves GET /v1/attestation_coverage: the counts of
// the artifacts the caller can see by the attestation outcome the registry
// serves for their latest version, for the catalog, per layer, and per type.
// Any caller that can search can call it, on the terms of the usage report:
// the request passes through the same identity verification, tenant routing,
// and browser-session handling as /v1/search_artifacts, and the report counts
// only the caller's visible artifacts under its read scopes. It is a read, so
// a read-only registry serves it.
//
// Spec: §7.3.5 (Attestation coverage)
func (s *Server) handleAttestationCoverage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "registry.invalid_argument",
			"method not allowed: "+r.Method)
		return
	}
	report, err := s.core.AttestationCoverage(r.Context(), s.identity(r))
	if err != nil {
		s.writeCoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}
