package source

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5/plumbing/transport/client"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"golang.org/x/crypto/ssh"
)

// Spec: §13.12 (Posture) — the first use of each Ed25519 or ECDSA P-256 key
// an SSH agent offers logs one warning, and an RSA or P-384 key logs none.
func TestWarnAgentKeys(t *testing.T) {
	_, ed, _ := ed25519.GenerateKey(rand.Reader)
	p256, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	rk, _ := rsa.GenerateKey(rand.Reader, 2048)
	var signers []ssh.Signer
	for _, k := range []any{ed, p256, p384, rk} {
		s, err := ssh.NewSignerFromKey(k)
		if err != nil {
			t.Fatal(err)
		}
		signers = append(signers, s)
	}
	var logged []string
	logf := func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }
	wrapped := warnAgentKeys(func() ([]ssh.Signer, error) { return signers, errors.New("agent says") }, logf)
	for range 2 {
		got, err := wrapped()
		if len(got) != 4 || err == nil {
			t.Fatalf("the wrapper changed the signer list: %d %v", len(got), err)
		}
	}
	if len(logged) != 2 || !strings.Contains(logged[0], "ssh-ed25519") || !strings.Contains(logged[1], "ecdsa-sha2-nistp256") {
		t.Fatalf("warnings = %q", logged)
	}
}

// Spec: §13.12 (TLS under cnsa2) — InstallHTTPClient makes go-git fetch
// http and https remotes with the given client.
func TestInstallHTTPClient(t *testing.T) {
	t.Cleanup(func() {
		client.InstallProtocol("https", githttp.DefaultClient)
		client.InstallProtocol("http", githttp.DefaultClient)
	})
	InstallHTTPClient(&http.Client{})
	if client.Protocols["https"] == githttp.DefaultClient || client.Protocols["http"] == githttp.DefaultClient {
		t.Fatal("the protocols were not replaced")
	}
}
