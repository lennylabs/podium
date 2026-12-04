package server

import (
	"errors"
	"net/http"
	"net/url"

	"github.com/lennylabs/podium/pkg/registry/core"
)

// handleDomainListing serves GET /v1/domain_artifacts: every artifact of a
// domain that the caller can see, as the domain's direct set or its subtree
// set, filtered, ordered, and paged with a cursor. Any caller that can search
// can call it: the request passes through the same identity verification,
// tenant routing, and browser-session handling as /v1/search_artifacts. It is
// a read that loads nothing, so a read-only registry serves it, and it counts
// no use, takes no quota, and reads or records no session pin.
//
// Spec: §7.3.6 (Domain listing)
func (s *Server) handleDomainListing(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "registry.invalid_argument",
			"method not allowed: "+r.Method)
		return
	}
	query, err := domainListingQueryFromURL(r.URL.Query())
	if err != nil {
		writeError(w, http.StatusBadRequest, "registry.invalid_argument", err.Error())
		return
	}
	query.Retention = s.usageRetentionDays
	if query.Retention <= 0 {
		query.Retention = DefaultUsageRetentionDays
	}
	listing, err := s.core.DomainListing(r.Context(), s.identity(r), query)
	if err != nil {
		s.writeCoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, listing)
}

// domainListingQueryFromURL reads the GET parameters. An include_subdomains
// other than true or false and a limit that is not a positive integer are
// reported here, because the core reads false and zero as unset; the other
// checks run in the core. Every check runs before the listing resolves
// anything. An empty value counts as absent.
//
// Spec: §7.3.6 (Domain listing)
func domainListingQueryFromURL(q url.Values) (core.DomainListingQuery, error) {
	query := core.DomainListingQuery{Path: q.Get("path"), Query: q.Get("query"),
		Sort: q.Get("sort"), Order: q.Get("order"), Cursor: q.Get("cursor")}
	switch q.Get("include_subdomains") {
	case "", "false":
	case "true":
		query.IncludeSubdomains = true
	default:
		return core.DomainListingQuery{}, errors.New("include_subdomains must be true or false: " + q.Get("include_subdomains"))
	}
	var err error
	if q.Get("limit") != "" {
		if query.Limit, err = positiveParam(q, "limit"); err != nil {
			return core.DomainListingQuery{}, err
		}
	}
	return query, nil
}
