package webhook

import (
	"hash"
	"testing"
)

// Spec: §7.3.1 (Inbound webhook refusals) — each built-in provider's check
// hashes the whole body exactly once, whatever the signature header and the
// secret hold, and each declares it through ConstantWork. A provider the
// registry has not registered, and one that does not declare it, report no
// constant work. The test swaps the body-hash constructor, so it does not run
// in parallel.
func TestBuiltInProviders_HashTheBodyExactlyOnce(t *testing.T) {
	var calls, bytes, notSHA256 int
	orig := newBodyMAC
	newBodyMAC = func(h func() hash.Hash, key []byte) hash.Hash {
		calls++
		if h().Size() != 32 {
			notSHA256++
		}
		return countingHash{Hash: orig(h, key), n: &bytes}
	}
	t.Cleanup(func() { newBodyMAC = orig })
	body := make([]byte, 4096)
	sig256, _ := Sign("github", body, "s")
	for _, p := range []Provider{GitHub{}, GitLab{}, Bitbucket{}} {
		for _, c := range []struct{ sig, secret string }{
			{"", ""}, {"", "s"}, {"garbage", "s"}, {"md5=00", "s"}, {"sha1=00", "s"},
			{sig256, "s"}, {sig256, ""}, {"s", "s"}, {"zz", "s"},
		} {
			calls, bytes, notSHA256 = 0, 0, 0
			_ = p.Verify(body, c.sig, c.secret)
			if calls != 1 || bytes != len(body) || notSHA256 != 0 {
				t.Errorf("%s Verify(sig %q, secret %q): %d body hashes over %d bytes, %d not SHA-256; want 1 SHA-256 over %d",
					p.ID(), c.sig, c.secret, calls, bytes, notSHA256, len(body))
			}
		}
		if _, ok := p.(ConstantWork); !ok {
			t.Errorf("%s does not declare ConstantWork", p.ID())
		}
	}
	r := newDefault()
	if !r.ConstantWork("github") || !r.ConstantWork("gitlab") || !r.ConstantWork("bitbucket") || r.ConstantWork("no-such-forge") {
		t.Error("ConstantWork does not report the built-in providers alone")
	}
	if err := r.Register(plainProvider{}); err != nil {
		t.Fatal(err)
	}
	if r.ConstantWork("plain") {
		t.Error("a provider that does not declare ConstantWork reported it")
	}
}

// countingHash counts the bytes written to a body hash.
type countingHash struct {
	hash.Hash
	n *int
}

func (c countingHash) Write(p []byte) (int, error) {
	*c.n += len(p)
	return c.Hash.Write(p)
}

// plainProvider declares no ConstantWork.
type plainProvider struct{}

func (plainProvider) ID() string                         { return "plain" }
func (plainProvider) Verify(_ []byte, _, _ string) error { return ErrInvalidSignature }
