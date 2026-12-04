package server

import "testing"

// Spec: §13.12 (Filesystem backend), §4.7.2 — the admin override is added to
// the manifest-body link and to each large-resource link of an as_admin load,
// beside any query the link already holds, and never to a SigV4 presigned
// URL, which S3 authorizes by its signature.
func TestMarkAdminObjectLinks(t *testing.T) {
	t.Parallel()
	sigv4 := "https://bucket.s3.amazonaws.com/k?X-Amz-Signature=abc"
	resp := &LoadArtifactResponse{
		LargeResources: map[string]LargeResourceLink{
			"a": {URL: "http://reg/objects/aa"},
			"b": {URL: sigv4},
			"c": {URL: "http://reg/objects/cc?x=1"},
		},
		ManifestBodyURL: &LargeResourceLink{URL: "http://reg/objects/mm"},
	}
	markAdminObjectLinks(resp)
	want := map[string]string{"a": "http://reg/objects/aa?as_admin=1", "b": sigv4, "c": "http://reg/objects/cc?as_admin=1&x=1"}
	for k, w := range want {
		if got := resp.LargeResources[k].URL; got != w {
			t.Errorf("link %s = %s, want %s", k, got, w)
		}
	}
	if got := resp.ManifestBodyURL.URL; got != "http://reg/objects/mm?as_admin=1" {
		t.Errorf("manifest body link = %s", got)
	}
	if got := withAdminOverride("http://[::1"); got != "http://[::1" {
		t.Errorf("unparsable URL = %s, want it unchanged", got)
	}
	markAdminObjectLinks(&LoadArtifactResponse{})
}
