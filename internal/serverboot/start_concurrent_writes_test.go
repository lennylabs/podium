package serverboot

import (
	"context"
	"fmt"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/store"
)

// writeAfterRead runs another writer's write after each of the first
// len(hooks) layer reads of the start, between the start's read and its
// write; with repeat the last hook runs after every later read.
type writeAfterRead struct {
	store.Store
	hooks  []func()
	repeat bool
	reads  int
}

func (s *writeAfterRead) GetLayerConfig(ctx context.Context, tenantID, id string) (store.LayerConfig, error) {
	cfg, err := s.Store.GetLayerConfig(ctx, tenantID, id)
	i := s.reads
	s.reads++
	switch {
	case i < len(s.hooks):
		s.hooks[i]()
	case s.repeat && len(s.hooks) > 0:
		s.hooks[len(s.hooks)-1]()
	}
	return cfg, err
}

// updateOf is an update of the layer id on another replica that sets its
// required types to types, a guarded write.
func updateOf(t *testing.T, st store.Store, id string, types ...string) func() {
	return func() {
		ctx := context.Background()
		cur, err := st.GetLayerConfig(ctx, "default", id)
		if err != nil {
			t.Error(err)
			return
		}
		cur.TrustRequireTypes = types
		if err := st.PutLayerConfigKeepingVisibility(ctx, cur); err != nil {
			t.Error(err)
		}
	}
}

// Spec: §7.3.1 (Concurrent writes of a layer, Declared layers) — a start
// whose write of a declared layer meets an update another replica made after
// the start read the layer reads the layer again and writes the declaration
// over the fresh row; a start that meets such a write at each of its five
// attempts fails with an error that names the layer.
func TestBootstrapDeclaredLayers_StartMeetsAConcurrentWrite(t *testing.T) {
	ctx := context.Background()
	cfg := &Config{declaredLayers: []yamlLayerEntry{{
		ID:         "team-finance",
		Source:     yamlLayerSource{Git: &yamlGitSource{Repo: "git@github.com:acme/x.git", Ref: "release"}},
		Visibility: yamlLayerVisibility{Groups: []string{"acme-finance"}},
	}}}
	var got []string
	for _, repeat := range []bool{false, true} {
		mem := newMemoryStoreWithTenant(t)
		if err := mem.PutLayerConfig(ctx, store.LayerConfig{TenantID: "default", ID: "team-finance", SourceType: "git",
			Repo: "git@github.com:acme/x.git", Ref: "main", Order: 10, Declared: true}); err != nil {
			t.Fatal(err)
		}
		st := &writeAfterRead{Store: mem, hooks: []func(){updateOf(t, mem, "team-finance", "hook")}, repeat: repeat}
		_, err := bootstrapDeclaredLayers(st, "default", cfg, nil, nil, false, collocatedVectorIngest{})
		lc, gerr := mem.GetLayerConfig(ctx, "default", "team-finance")
		if gerr != nil {
			t.Fatal(gerr)
		}
		got = append(got, fmt.Sprintf("repeat=%v reads=%d err=%v ref=%s types=%v", repeat, st.reads, err, lc.Ref, lc.TrustRequireTypes))
	}
	want := "repeat=false reads=2 err=<nil> ref=release types=[]\n" +
		"repeat=true reads=5 err=persist layer config team-finance: the stored layer changed during each of 5 attempts ref=main types=[hook]"
	if s := fmt.Sprint(got[0] + "\n" + got[1]); s != want {
		t.Errorf("declared start across a concurrent write:\n%s\nwant:\n%s", s, want)
	}
}

// Spec: §7.3.1 (Concurrent writes of a layer), §4.7.11 (Local layers and the
// standalone bootstrap) — a --layer-path start keeps the trust policy the
// layer stores. When an update lands between the start's read and its write,
// the start reads the layer again and writes the policy the fresh row holds,
// so the update's required types stay; a start that meets such a write at
// each of its five attempts fails with an error that names the layer.
func TestWriteStartRow_MeetsAConcurrentWrite(t *testing.T) {
	ctx := context.Background()
	var got []string
	for _, repeat := range []bool{false, true} {
		mem := newMemoryStoreWithTenant(t)
		if err := mem.PutLayerConfig(ctx, store.LayerConfig{TenantID: "default", ID: "one", SourceType: "local", LocalPath: "/one",
			Public: true, TrustMode: "none"}); err != nil {
			t.Fatal(err)
		}
		st := &writeAfterRead{Store: mem, hooks: []func(){updateOf(t, mem, "one", "hook")}, repeat: repeat}
		trust := bootstrapTrust{}
		derive := func(c store.LayerConfig, prev *store.LayerConfig) (store.LayerConfig, string, error) {
			c, err := trust.applyTo(c, prev)
			return c, trust.mode(c), err
		}
		base := store.LayerConfig{TenantID: "default", ID: "one", SourceType: "local", LocalPath: "/one2"}
		_, _, _, err := writeStartRowDerived(ctx, st, base, derive, directoryVisibility{vis: layer.Visibility{Public: true}}, layer.Visibility{Public: true})
		lc, gerr := mem.GetLayerConfig(ctx, "default", "one")
		if gerr != nil {
			t.Fatal(gerr)
		}
		got = append(got, fmt.Sprintf("repeat=%v reads=%d err=%v path=%s mode=%s types=%v", repeat, st.reads, err, lc.LocalPath, lc.TrustMode, lc.TrustRequireTypes))
	}
	want := "repeat=false reads=2 err=<nil> path=/one2 mode=none types=[hook]\n" +
		"repeat=true reads=5 err=persist layer config one: the stored layer changed during each of 5 attempts path=/one mode=none types=[hook]"
	if s := got[0] + "\n" + got[1]; s != want {
		t.Errorf("--layer-path start across a concurrent write:\n%s\nwant:\n%s", s, want)
	}
}
