package vector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
)

// pineconeStatusError is a non-2xx Pinecone response. It wraps
// ErrUnreachable so callers that branch on it keep working, and it carries the
// status so DeleteLayer can tell an index that does not list by prefix.
type pineconeStatusError struct {
	status int
	body   string
}

func (e *pineconeStatusError) Error() string {
	return fmt.Sprintf("%v: HTTP %d: %s", ErrUnreachable, e.status, e.body)
}

func (e *pineconeStatusError) Unwrap() error { return ErrUnreachable }

// pineconeLayerPrefix returns the ID prefix of every vector of a layer in a
// tenant's namespace. Pinecone serverless indexes refuse a delete by metadata
// filter, so the §8.4 purge lists a layer's vectors by this prefix and deletes
// them by ID. Both parts are path-escaped, so "/" ends each part and one
// layer's prefix is never a prefix of another's.
//
// Spec: §8.4, §13.12
func pineconeLayerPrefix(tenantID, layerID string) string {
	return url.PathEscape(tenantID) + "/" + url.PathEscape(layerID) + "/"
}

// pineconeID returns the vector ID of the (tenant, layer, id, version) row: the
// layer prefix followed by "<artifactID>@<version>" (§4.7 Vector keys). It is
// also the string whose SHA-256 digest gives the Qdrant and Weaviate IDs.
//
// Spec: §4.7
func pineconeID(tenantID, layerID, artifactID, version string) string {
	return pineconeLayerPrefix(tenantID, layerID) + artifactID + "@" + version
}

// oldPineconeID returns the vector ID that a release before the layer prefix
// gave the (id, version) row: "<artifactID>@<version>". The vector-keys-1
// drain reads and deletes the vectors under those IDs (§13.4).
func oldPineconeID(artifactID, version string) string {
	return artifactID + "@" + version
}

// pineconeDeleteBatch is the most IDs one Pinecone delete request takes.
const pineconeDeleteBatch = 1000

// Delete removes the (tenant, layer, id, version) vector by its ID.
func (p *Pinecone) Delete(ctx context.Context, tenantID, layerID, artifactID, version string) error {
	return p.deleteIDs(ctx, tenantID, []string{pineconeID(tenantID, layerID, artifactID, version)})
}

// deleteIDs deletes the IDs in batches of pineconeDeleteBatch.
func (p *Pinecone) deleteIDs(ctx context.Context, tenantID string, ids []string) error {
	for start := 0; start < len(ids); start += pineconeDeleteBatch {
		batch := ids[start:min(start+pineconeDeleteBatch, len(ids))]
		body := map[string]any{"namespace": p.namespaceFor(tenantID), "ids": batch}
		if _, err := p.doJSON(ctx, http.MethodPost, "/vectors/delete", body); err != nil {
			return err
		}
	}
	return nil
}

// DeleteLayer removes every vector of the layer in the tenant's namespace. It
// lists the layer's vector IDs by their prefix and deletes them by ID, which a
// serverless index accepts. An index that does not list by prefix (a
// pod-based index answers the list call with a client error) is purged with a
// delete by metadata filter instead.
//
// Spec: §8.4
func (p *Pinecone) DeleteLayer(ctx context.Context, tenantID, layerID string) error {
	if tenantID == "" || layerID == "" {
		return ErrInvalidArgument
	}
	ids, err := p.listIDs(ctx, tenantID, pineconeLayerPrefix(tenantID, layerID))
	var se *pineconeStatusError
	if errors.As(err, &se) && se.status >= 400 && se.status < 500 {
		body := map[string]any{
			"namespace": p.namespaceFor(tenantID),
			"filter":    map[string]any{"layer": map[string]any{"$eq": layerID}},
		}
		_, err := p.doJSON(ctx, http.MethodPost, "/vectors/delete", body)
		return err
	}
	if err != nil {
		return err
	}
	return p.deleteIDs(ctx, tenantID, ids)
}

// listIDs returns every vector ID in the tenant's namespace that starts with
// prefix, following the list pagination.
func (p *Pinecone) listIDs(ctx context.Context, tenantID, prefix string) ([]string, error) {
	var ids []string
	token := ""
	for {
		q := url.Values{}
		q.Set("namespace", p.namespaceFor(tenantID))
		q.Set("prefix", prefix)
		q.Set("limit", "100")
		if token != "" {
			q.Set("paginationToken", token)
		}
		raw, err := p.doRaw(ctx, http.MethodGet, "/vectors/list?"+q.Encode(), "", nil)
		if err != nil {
			return nil, err
		}
		var page struct {
			Vectors []struct {
				ID string `json:"id"`
			} `json:"vectors"`
			Pagination struct {
				Next string `json:"next"`
			} `json:"pagination"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return nil, fmt.Errorf("pinecone: decode list: %w", err)
		}
		for _, v := range page.Vectors {
			ids = append(ids, v.ID)
		}
		if page.Pagination.Next == "" || page.Pagination.Next == token {
			return ids, nil
		}
		token = page.Pagination.Next
	}
}
