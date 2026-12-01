package server_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/store/storetest"
)

// writeTree writes each file of files, by slash-separated path, under root.
func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for p, body := range files {
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// domainRegistry returns a registry over st that reads the stored layer rows.
func domainRegistry(t *testing.T, st store.Store) *core.Registry {
	t.Helper()
	reg, err := core.New(st, "t", nil).WithLayerRows(context.Background(), "t")
	if err != nil {
		t.Fatalf("WithLayerRows: %v", err)
	}
	return reg
}

// domainDescription returns what load_domain serves id at path, or the
// error's text.
func domainDescription(reg *core.Registry, id layer.Identity, path string) string {
	res, err := reg.LoadDomain(context.Background(), id, path, core.LoadDomainOptions{})
	if errors.Is(err, core.ErrDomainNotFound) {
		return "not-found"
	}
	if err != nil {
		return "error: " + err.Error()
	}
	return res.Description
}

const secretPlansDomain = "---\ndescription: alice private plans\n---\n\nALICE-DOMAIN-SECRET acquisition target is Globex.\n"

// TestDomain_RecordsGoWithAnUnregisteredLayer pins the DOMAIN.md lifecycle
// across an unregister: the layer's records are hidden from the unregister on,
// a restore serves them again, the purge deletes them, and a principal who
// registers the ID afterwards is served none of them. It runs over memory
// and SQLite.
//
// Spec: §8.4, §7.3.1 (Removed artifacts), §4.5
func TestDomain_RecordsGoWithAnUnregisteredLayer(t *testing.T) {
	for name, st := range lifecycleStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			base := lifecycleEndpoint(t, st)
			registerGitLayer(t, base, "alice", "notes")
			dir := t.TempDir()
			writeTree(t, dir, map[string]string{"private/plans/DOMAIN.md": secretPlansDomain})
			writeSkills(t, dir, "private/plans/acquire")
			if _, err := ingestClaimed(t, st, "notes", dir, nil); err != nil {
				t.Fatalf("ingest: %v", err)
			}
			reg := domainRegistry(t, st)
			alice := layer.Identity{Sub: "alice", IsAuthenticated: true}
			bob := layer.Identity{Sub: "bob", IsAuthenticated: true}
			var got []string
			note := func(step string) {
				doms, err := st.ListDomains(ctx, "t")
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, fmt.Sprintf("%s records=%d alice=%q bob=%q public=%q", step, len(doms),
					domainDescription(reg, alice, "private/plans"), domainDescription(reg, bob, "private/plans"),
					domainDescription(reg, layer.Identity{IsPublic: true}, "private/plans")))
			}
			note("ingested")
			if code, body := lifecycleCall(t, http.MethodDelete, base+"/v1/layers?id=notes", "alice", false, nil); code != http.StatusOK {
				t.Fatalf("unregister: %d %s", code, body)
			}
			note("unregistered")
			if err := st.RestoreLayerConfig(ctx, "t", "notes"); err != nil {
				t.Fatal(err)
			}
			note("restored")
			if code, body := lifecycleCall(t, http.MethodDelete, base+"/v1/layers?id=notes", "alice", false, nil); code != http.StatusOK {
				t.Fatalf("unregister: %d %s", code, body)
			}
			if _, err := storetest.PurgeExpired(ctx, st, time.Now().Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
			registerGitLayer(t, base, "bob", "notes")
			note("re-registered")
			want := strings.Join([]string{
				`ingested records=1 alice="ALICE-DOMAIN-SECRET acquisition target is Globex." bob="not-found" public="ALICE-DOMAIN-SECRET acquisition target is Globex."`,
				`unregistered records=0 alice="not-found" bob="not-found" public="not-found"`,
				`restored records=1 alice="ALICE-DOMAIN-SECRET acquisition target is Globex." bob="not-found" public="ALICE-DOMAIN-SECRET acquisition target is Globex."`,
				`re-registered records=0 alice="not-found" bob="not-found" public="not-found"`,
			}, "\n")
			if s := strings.Join(got, "\n"); s != want {
				t.Errorf("DOMAIN.md across unregister, restore, and purge:\n%s\nwant:\n%s", s, want)
			}
		})
	}
}

// TestDomain_ReRegistrationServesNoEarlierRecord re-registers a restricted
// layer's ID inside the recovery window as an organization-wide layer: the
// earlier registration's DOMAIN.md is served to no caller of the new one.
//
// Spec: §8.4, §7.3.1, §4.6
func TestDomain_ReRegistrationServesNoEarlierRecord(t *testing.T) {
	for name, st := range lifecycleStores(t) {
		t.Run(name, func(t *testing.T) {
			base := lifecycleEndpoint(t, st)
			if code, body := lifecycleCall(t, http.MethodPost, base+"/v1/layers", "root", true, map[string]any{
				"id": "team", "source_type": "git", "repo": "https://example.invalid/acme/finance.git", "ref": "main",
				"groups": []string{"finance"},
			}); code != http.StatusCreated {
				t.Fatalf("register: %d %s", code, body)
			}
			dir := t.TempDir()
			writeTree(t, dir, map[string]string{"finance/mna/DOMAIN.md": "---\ndescription: FINANCE-ONLY acquisition target is Globex\n---\n"})
			writeSkills(t, dir, "finance/mna/target")
			if _, err := ingestClaimed(t, st, "team", dir, nil); err != nil {
				t.Fatalf("ingest: %v", err)
			}
			if code, body := lifecycleCall(t, http.MethodDelete, base+"/v1/layers?id=team", "root", true, nil); code != http.StatusOK {
				t.Fatalf("unregister: %d %s", code, body)
			}
			if code, body := lifecycleCall(t, http.MethodPost, base+"/v1/layers", "root", true, map[string]any{
				"id": "team", "source_type": "git", "repo": "https://example.invalid/acme/handbook.git", "ref": "main",
				"organization": true,
			}); code != http.StatusCreated {
				t.Fatalf("re-register: %d %s", code, body)
			}
			carol := layer.Identity{Sub: "carol", IsAuthenticated: true}
			if got := domainDescription(domainRegistry(t, st), carol, "finance/mna"); got != "not-found" {
				t.Errorf("carol load_domain(finance/mna) after the re-registration = %q, want not-found", got)
			}
		})
	}
}

// TestDomain_RecordRemovedFromSourceIsRemoved ingests a layer, deletes a
// DOMAIN.md from its source, and ingests again: the record is no longer
// served, and putting the file back serves it again.
//
// Spec: §7.3.1 (Removed artifacts), §4.5
func TestDomain_RecordRemovedFromSourceIsRemoved(t *testing.T) {
	for name, st := range lifecycleStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "L", Order: 1, Organization: true, SourceType: "local"}); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			hr := "---\ndescription: REDACT-ME salary bands\n---\n"
			writeTree(t, dir, map[string]string{"hr/DOMAIN.md": hr})
			writeSkills(t, dir, "hr/onboard")
			dave := layer.Identity{Sub: "dave", IsAuthenticated: true}
			var got []string
			cycle := func(step string) {
				if _, err := ingestClaimed(t, st, "L", dir, nil); err != nil {
					t.Fatalf("%s: %v", step, err)
				}
				got = append(got, step+"="+domainDescription(domainRegistry(t, st), dave, "hr"))
			}
			cycle("present")
			if err := os.Remove(filepath.Join(dir, "hr", "DOMAIN.md")); err != nil {
				t.Fatal(err)
			}
			cycle("removed")
			writeTree(t, dir, map[string]string{"hr/DOMAIN.md": hr})
			cycle("returned")
			if s, want := strings.Join(got, " "), "present=REDACT-ME salary bands removed=Hr returned=REDACT-ME salary bands"; s != want {
				t.Errorf("DOMAIN.md removed from the source:\n got %s\nwant %s", s, want)
			}
		})
	}
}

// domainRemovalFault answers SoftDeleteDomains with err.
type domainRemovalFault struct {
	store.Store
	err error
}

func (s domainRemovalFault) SoftDeleteDomains(context.Context, string, string, []string, time.Time, string) error {
	return s.err
}

// TestDomain_RemovalSupersededOrFailed pins the two outcomes of a refused
// DOMAIN.md removal: a removal a later claim superseded reports the cycle
// superseded, and a store failure fails the cycle.
//
// Spec: §7.3.1 (Removed artifacts)
func TestDomain_RemovalSupersededOrFailed(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"superseded", store.ErrIngestSuperseded, "superseded=true err=false"},
		{"failed", errors.New("store down"), "superseded=false err=true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inner := store.NewMemory()
			ctx := context.Background()
			if err := inner.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
				t.Fatal(err)
			}
			if err := inner.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "L", SourceType: "local", Organization: true}); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			writeTree(t, dir, map[string]string{"hr/DOMAIN.md": "---\ndescription: HR\n---\n"})
			writeSkills(t, dir, "hr/onboard")
			if _, err := ingestClaimed(t, inner, "L", dir, nil); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(dir, "hr", "DOMAIN.md")); err != nil {
				t.Fatal(err)
			}
			res, err := ingestClaimed(t, domainRemovalFault{Store: inner, err: tc.err}, "L", dir, nil)
			if got := fmt.Sprintf("superseded=%v err=%v", res != nil && res.Superseded, err != nil); got != tc.want {
				t.Errorf("got %s, want %s", got, tc.want)
			}
		})
	}
}
