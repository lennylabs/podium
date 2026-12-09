package identity

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// FilePersistedRuntimeKeyRegistry is a RuntimeKeyRegistry that
// persists registrations to a JSON file. Loaded keys are
// deserialized via x509.ParsePKIXPublicKey at construction time,
// then handed to the embedded in-memory registry. Mutations write
// the file back atomically.
//
// Suitable for §6.3.2 deployments where runtime trust keys are
// rare (~10s) and infrequently rotated. Heavier deployments
// should use a SQL-backed store.
type FilePersistedRuntimeKeyRegistry struct {
	*RuntimeKeyRegistry
	path string
	mu   sync.Mutex
}

// LoadOption adjusts LoadFilePersistedRuntimeKeyRegistry.
type LoadOption func(*loadOptions)

// loadOptions are the settings a LoadOption adjusts.
type loadOptions struct {
	// replacedIssuer names the issuer whose records that break the runtime
	// key rule are dropped at load rather than refused.
	replacedIssuer string
}

// ReplacingIssuer drops each record of issuer whose key breaks the runtime
// key rule, an algorithm outside the list or a key below the identity key
// minimum, instead of refusing the file. podium admin runtime register
// passes it for the issuer it registers, so the record it writes replaces
// one that refuses the registry's start, which is the remedy that refusal
// names. A record of another issuer that breaks the rule, and a record of
// any issuer that does not parse, still refuse the load.
//
// Spec: §6.3.2 (Runtime key algorithms)
func ReplacingIssuer(issuer string) LoadOption {
	return func(o *loadOptions) { o.replacedIssuer = issuer }
}

// LoadFilePersistedRuntimeKeyRegistry reads path (when present)
// and returns a registry pre-populated with every record. Missing
// path yields an empty registry that will create the file on the
// first Register.
func LoadFilePersistedRuntimeKeyRegistry(path string, opts ...LoadOption) (*FilePersistedRuntimeKeyRegistry, error) {
	if path == "" {
		return nil, errors.New("runtime: path required")
	}
	var o loadOptions
	for _, opt := range opts {
		opt(&o)
	}
	out := &FilePersistedRuntimeKeyRegistry{
		RuntimeKeyRegistry: NewRuntimeKeyRegistry(),
		path:               path,
	}
	if err := out.load(o); err != nil {
		return nil, err
	}
	return out, nil
}

// runtimeKeyJSON is the on-disk shape: the public key is encoded
// as a PKIX PEM block so the file is human-readable and the
// algorithm field guides type assertion at load time.
type runtimeKeyJSON struct {
	Issuer       string `json:"issuer"`
	Algorithm    string `json:"algorithm"`
	PublicKeyPEM string `json:"public_key_pem"`
}

func (r *FilePersistedRuntimeKeyRegistry) load(o loadOptions) error {
	data, err := os.ReadFile(r.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("runtime: read %s: %w", r.path, err)
	}
	if len(data) == 0 {
		return nil
	}
	var raw []runtimeKeyJSON
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("runtime: parse %s: %w", r.path, err)
	}
	for _, k := range raw {
		pub, err := ParsePublicKeyPEM(k.PublicKeyPEM, k.Algorithm)
		if err != nil && o.replacedIssuer != "" && k.Issuer == o.replacedIssuer && breaksKeyRule(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("runtime: load %q: %w", k.Issuer, err)
		}
		if err := r.RuntimeKeyRegistry.Register(RuntimeKey{
			Issuer:    k.Issuer,
			Algorithm: k.Algorithm,
			Key:       pub,
		}); err != nil {
			return fmt.Errorf("runtime: register %q: %w", k.Issuer, err)
		}
	}
	return nil
}

// breaksKeyRule reports whether err is a refusal of the §6.3.2 runtime key
// rule rather than a failure to parse the record.
func breaksKeyRule(err error) bool {
	return errors.Is(err, ErrKeyBelowMinimum) || errors.Is(err, ErrUnsupportedKey)
}

// Register adds rk and persists the file atomically.
func (r *FilePersistedRuntimeKeyRegistry) Register(rk RuntimeKey) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.RuntimeKeyRegistry.Register(rk); err != nil {
		return err
	}
	return r.save()
}

func (r *FilePersistedRuntimeKeyRegistry) save() error {
	all := r.All()
	out := make([]runtimeKeyJSON, 0, len(all))
	for _, k := range all {
		pemBytes, err := encodePublicKey(k.Key)
		if err != nil {
			return fmt.Errorf("runtime: encode %q: %w", k.Issuer, err)
		}
		out = append(out, runtimeKeyJSON{
			Issuer:       k.Issuer,
			Algorithm:    k.Algorithm,
			PublicKeyPEM: string(pemBytes),
		})
	}
	body, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(r.path), 0o700); err != nil {
		return err
	}
	tmp := r.path + ".tmp"
	if err := os.WriteFile(tmp, body, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, r.path)
}

// encodePublicKey returns a PEM-encoded PKIX public key for any
// type ParsePublicKeyPEM accepts.
func encodePublicKey(key any) ([]byte, error) {
	switch key.(type) {
	case *rsa.PublicKey, *ecdsa.PublicKey, ed25519.PublicKey, *mldsa.PublicKey:
	default:
		return nil, fmt.Errorf("unsupported key type %T", key)
	}
	der, err := x509.MarshalPKIXPublicKey(key)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), nil
}
