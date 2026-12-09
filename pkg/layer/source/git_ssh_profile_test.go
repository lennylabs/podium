package source_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/layer/source"
	"github.com/lennylabs/podium/pkg/outbound"
)

// Spec: §13.12 (Git over SSH, Evaluation: at use) — under cnsa2 without a
// bare git-transport entry, a snapshot of an ssh remote, ssh:// or
// scp-like, fails as an unreachable remote fails before any connection
// reaches the remote, and the refusal is logged with the surface, the
// host, and the check. A bare entry and the default profile let the fetch
// connect. The test is not parallel, because it installs the process's
// outbound policy.
func TestSnapshot_SSHRefusedUnderCNSA2(t *testing.T) {
	sshClientEnv(t)
	conns := make(chan struct{}, 16)
	addr := stallingListener(t, func(c net.Conn) { conns <- struct{}{} })
	install := func(exceptions string) *[]string {
		s, err := cryptoprofile.Parse("cnsa2", true, exceptions)
		if err != nil {
			t.Fatal(err)
		}
		var logged []string
		outbound.SetDefault(outbound.New(s, outbound.WithRefusalLog(func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) })))
		return &logged
	}
	t.Cleanup(func() { outbound.SetDefault(nil) })
	g := source.Git{FetchTimeout: 300 * time.Millisecond}
	cfg := source.LayerConfig{Repo: "ssh://git@" + addr + "/acme/layer.git", Ref: "main"}

	logged := install("")
	_, err := g.Snapshot(context.Background(), cfg)
	if !errors.Is(err, source.ErrSourceUnreachable) || !strings.Contains(err.Error(), "git-transport") {
		t.Fatalf("snapshot under cnsa2 = %v, want ingest.source_unreachable naming git-transport", err)
	}
	if _, ok := cryptoprofile.UseSurface(err); ok {
		t.Fatalf("the fetch refusal carries a use refusal, which a request path would answer as 400: %v", err)
	}
	if _, err := g.Snapshot(context.Background(), source.LayerConfig{Repo: "git@127.0.0.1:acme/layer.git", Ref: "main"}); !errors.Is(err, source.ErrSourceUnreachable) || !strings.Contains(err.Error(), "git-transport") {
		t.Fatalf("scp-like snapshot under cnsa2 = %v", err)
	}
	if len(*logged) != 2 || !strings.Contains((*logged)[0], "refused the SSH connection to 127.0.0.1") || !strings.Contains((*logged)[0], "git-transport surface") {
		t.Fatalf("logged %q", *logged)
	}
	select {
	case <-conns:
		t.Fatal("a refused fetch connected to the remote")
	default:
	}

	for _, exceptions := range []string{"git-transport", ""} {
		if exceptions == "" {
			outbound.SetDefault(nil)
		} else {
			install(exceptions)
		}
		_, _ = g.Snapshot(context.Background(), cfg)
		select {
		case <-conns:
		case <-time.After(5 * time.Second):
			t.Fatalf("exceptions %q: the fetch never connected", exceptions)
		}
	}
}
