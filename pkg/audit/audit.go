// Package audit implements the registry audit log per spec §8 and the
// hash-chained integrity check from §8.6. The package surfaces a small
// Sink SPI plus an in-memory backend used by tests.
package audit

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// SchemaVersion is the §8.1 record format version 1, whose hash and
// prev_hash are SHA-256 values. A Stream stamps it, or SchemaVersion2, on
// every event it chains. A record that carries 0 predates the member and
// hashes as it did before the member existed.
//
// Spec: §8.1
const SchemaVersion = 1

// Errors returned by Sink and Verifier functions.
var (
	// ErrChainBroken signals that a hash gap was detected during
	// verification. Maps to §8.6 alarms.
	ErrChainBroken = errors.New("audit: hash chain broken")
)

// EventType is the namespaced event identifier (§8.1).
type EventType string

// EventType values for the events listed in the §8.1 table. Additional
// types can be added as long as they remain stable across releases.
const (
	EventDomainLoaded          EventType = "domain.loaded"
	EventDomainsSearched       EventType = "domains.searched"
	EventArtifactsSearched     EventType = "artifacts.searched"
	EventArtifactLoaded        EventType = "artifact.loaded"
	EventArtifactPublished     EventType = "artifact.published"
	EventArtifactDeprecated    EventType = "artifact.deprecated"
	EventArtifactSigned        EventType = "artifact.signed"
	EventDomainPublished       EventType = "domain.published"
	EventLayerIngested         EventType = "layer.ingested"
	EventLayerHistoryRewritten EventType = "layer.history_rewritten"
	EventLayerConfigChanged    EventType = "layer.config_changed"
	EventLayerUserRegistered   EventType = "layer.user_registered"
	// EventLayerPurgeDeferred records a §8.4 sweep that deferred the purge of an
	// expired unregistered layer because its vectors could not be deleted.
	EventLayerPurgeDeferred EventType = "layer.purge_deferred"
	// The §4.7.11 attestation events of an ingest cycle and of a mark reset.
	EventLayerAttestationVerified  EventType = "layer.attestation_verified"
	EventLayerAttestationFailed    EventType = "layer.attestation_failed"
	EventLayerAttestationMarkReset EventType = "layer.attestation_mark_reset"
	// EventLayerAttestationLinksDowngraded records a §4.7.11 re-evaluation
	// that changed links of a layer to unverified.
	EventLayerAttestationLinksDowngraded EventType = "layer.attestation_links_downgraded"
	EventAdminGranted                    EventType = "admin.granted"
	// EventTenantManaged records a §7.3.3 tenant-management operation (create,
	// update, or deactivate) by an operator. The §8.1 table is non-exhaustive;
	// this makes runtime tenant provisioning auditable. Caller is the operator,
	// Target is the tenant's org ID, and the action is recorded in context.
	EventTenantManaged    EventType = "tenant.managed"
	EventVisibilityDenied EventType = "visibility.denied"
	// EventAdminVisibilityOverride records a §4.7.2 admin diagnostic read
	// that overrode per-layer visibility ("View any layer's contents for
	// diagnostic purposes (override visibility; the override is itself
	// audited)"). The §8.1 table is non-exhaustive (additional stable types
	// are permitted); this is the registry event that makes the override
	// auditable. Caller is the acting admin; Target is the artifact ID for a
	// load or the query for a search.
	EventAdminVisibilityOverride EventType = "admin.visibility_override"
	EventFreezeBreakGlass        EventType = "freeze.break_glass"
	EventUserErased              EventType = "user.erased"
	EventReadOnlyEntered         EventType = "registry.read_only_entered"
	EventReadOnlyExited          EventType = "registry.read_only_exited"
	EventAuditAnchored           EventType = "audit.anchored"
	// EventAuditAnchorFailed records a failed periodic §8.6 chain-head
	// anchor attempt (a chain-head read, signing, or sink write error) so
	// operators monitoring the audit log, and SIEM mirrors, see anchoring
	// failures rather than relying solely on process logs. spec: §8.6.
	EventAuditAnchorFailed EventType = "audit.anchor_failed"
	// EventAuditGapDetected records a hash-chain gap found by the periodic
	// verification pass (§8.6 "Detection of gaps is automated and alerted").
	// The verifier appends it best-effort so SIEM mirroring (the §8.6
	// operational backstop) surfaces the break even if the alerting seam is
	// unconfigured. spec: §8.6.
	EventAuditGapDetected EventType = "audit.gap_detected"
	// EventRetentionEnforced marks a §8.4 retention pass that rewrote the
	// hash chain. It records the superseded chain head so a verifier
	// holding an external anchor of the prior head can reconcile it with
	// the truncated log (§8.6). spec: §8.4, §8.6.
	EventRetentionEnforced EventType = "audit.retention_enforced"
	// EventAuditVersionRegressed records a v1 record whose prev_hash names a
	// v2 record, which a writer of a release before 0.9.0 appends to a file
	// it shares with a later release. The periodic verification appends one
	// per regressing record, with that record's hash as Target.
	//
	// Spec: §8.6 (Link lengths and version regressions)
	EventAuditVersionRegressed EventType = "audit.version_regressed"
)

// AllEventTypes returns every audit EventType this package defines. The
// §8.4 retention layer uses it to assert that each type is classified
// (operational vs. retained-indefinitely) so a newly added type cannot be
// silently omitted from the default policy. Keep it in sync with the const
// block above. spec: §8.1, §8.4.
func AllEventTypes() []EventType {
	return []EventType{
		EventDomainLoaded,
		EventDomainsSearched,
		EventArtifactsSearched,
		EventArtifactLoaded,
		EventArtifactPublished,
		EventArtifactDeprecated,
		EventArtifactSigned,
		EventDomainPublished,
		EventLayerIngested,
		EventLayerHistoryRewritten,
		EventLayerConfigChanged,
		EventLayerUserRegistered,
		EventLayerPurgeDeferred,
		EventLayerAttestationVerified,
		EventLayerAttestationFailed,
		EventLayerAttestationMarkReset,
		EventLayerAttestationLinksDowngraded,
		EventAdminGranted,
		EventTenantManaged,
		EventVisibilityDenied,
		EventAdminVisibilityOverride,
		EventFreezeBreakGlass,
		EventUserErased,
		EventReadOnlyEntered,
		EventReadOnlyExited,
		EventAuditAnchored,
		EventAuditAnchorFailed,
		EventAuditGapDetected,
		EventRetentionEnforced,
		EventAuditVersionRegressed,
	}
}

// CallerNetwork captures the source network attributes recorded for a
// public-mode caller per §8.1: the source IP address and any upstream
// X-Forwarded-User header. Filtered out (nil) for authenticated callers.
type CallerNetwork struct {
	SourceIP      string
	ForwardedUser string
}

// Event is one audit record. Caller / target / context fields can be
// empty depending on the event type; the renderer is responsible for
// rendering them appropriately for SIEM consumers.
type Event struct {
	Type      EventType
	Timestamp time.Time
	TraceID   string
	Caller    string
	// §8.1 structured caller identity. CallerEmail and CallerGroups are
	// attached for authenticated callers; CallerNetwork and PublicMode are
	// recorded for public-mode calls so SIEM consumers can filter them
	// without parsing the identity string. spec: §8.1.
	CallerEmail   string
	CallerGroups  []string
	CallerNetwork *CallerNetwork
	// CallerClient is the §8.1 caller.client attribute: the normalized
	// X-Podium-Client value (§7.2.2) of the request the event serves. Nil
	// when the request named no client and on events no request raised.
	CallerClient *CallerClient
	PublicMode   bool
	Target       string
	Context      map[string]string

	// Tenant is the §4.7.1 org ID whose audit stream the event belongs to;
	// empty for deployment-wide events and for records written before the
	// attribute existed.
	//
	// Spec: §8.1
	Tenant string

	// ResolvedLayers is the ordered layer composition of the caller's
	// effective view, recorded on read events per §4.7.5. Empty for
	// events that are not reads or when no layer list is configured.
	ResolvedLayers []string
	// ResultSize is the number of result items a read event returned
	// (§4.7.5 "result size"). Zero for non-read events.
	ResultSize int

	// SchemaVersion is the §8.1 record format version. Zero means a record
	// written before the member existed, which hashes without it.
	//
	// Spec: §8.1
	SchemaVersion int

	// Hash is the chain hash H(body || prev_hash), where H is SHA-256 for a
	// v1 record and SHA-384 for a v2 record (§8.6).
	Hash     string
	PrevHash string
}

// canonicalBody produces a deterministic byte representation of the
// event for hash chaining (excludes Hash and PrevHash by definition).
// Context keys are sorted so the encoding is stable across calls;
// Go's map iteration order is unspecified.
func (e Event) canonicalBody() []byte {
	parts := []string{
		string(e.Type),
		e.Timestamp.UTC().Format(time.RFC3339Nano),
		e.TraceID,
		e.Caller,
		e.Target,
	}
	keys := make([]string, 0, len(e.Context))
	for k := range e.Context {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		parts = append(parts, k+"="+e.Context[k])
	}
	// §4.7.5 read-call fields participate in the tamper-evident chain so
	// resolved layer composition and result size cannot be altered after
	// the fact without breaking the hash.
	parts = append(parts, "resolved_layers="+strings.Join(e.ResolvedLayers, ","))
	parts = append(parts, "result_size="+strconv.Itoa(e.ResultSize))
	// §8.1 structured caller attributes are tamper-evident: identity email,
	// group membership, the public-mode flag, and public-mode network
	// cannot be altered after the fact without breaking the hash.
	parts = append(parts, "caller_email="+e.CallerEmail)
	parts = append(parts, "caller_groups="+strings.Join(e.CallerGroups, ","))
	parts = append(parts, "caller_public_mode="+strconv.FormatBool(e.PublicMode))
	if e.CallerNetwork != nil {
		parts = append(parts, "caller_network="+e.CallerNetwork.SourceIP+"|"+e.CallerNetwork.ForwardedUser)
	}
	// An empty tenant contributes nothing, so a record written before the
	// attribute existed keeps its hash and an existing log still verifies.
	if e.Tenant != "" {
		parts = append(parts, "tenant="+e.Tenant)
	}
	// Spec: §8.1, §8.6: caller.client is hashed one part per non-empty
	// member, after the tenant part. A nil client contributes nothing, so a
	// record written before the attribute existed keeps its hash.
	if e.CallerClient != nil {
		for _, m := range e.CallerClient.members() {
			if *m.val != "" {
				parts = append(parts, "caller_client_"+m.key+"="+*m.val)
			}
		}
	}
	// Spec: §8.1, §8.6: schema_version is the last part and is present only
	// when greater than 0, so a record written before the member existed
	// keeps its hash.
	if e.SchemaVersion > 0 {
		parts = append(parts, "schema_version="+strconv.Itoa(e.SchemaVersion))
	}
	out := []byte{}
	for _, p := range parts {
		out = append(out, []byte(p)...)
		out = append(out, 0)
	}
	return out
}

// Sink is the SPI implementations satisfy.
type Sink interface {
	Append(ctx context.Context, e Event) error
	Verify(ctx context.Context) error
}

// LocalAuditSink and RegistryAuditSink are the §9.1 SPI-table names for
// the two audit seams. §9.1 lists them as distinct interfaces (the local
// MCP-server log and the registry's catalogue-event sink) while stating
// that "the audit.Sink interface is the seam"; both are therefore aliases
// of Sink. The §8.3 prose names LocalAuditSink as the interface the MCP
// server writes the local file log through, and the §9.1 default column
// names FileSink as RegistryAuditSink's backing. The aliases let code and
// the spec reference the same names. spec: §8.3, §9.1.
type (
	LocalAuditSink    = Sink
	RegistryAuditSink = Sink
)

// Memory is an in-memory hash-chained Sink.
type Memory struct {
	mu       sync.Mutex
	events   []Event
	lastHash string
}

// NewMemory returns a fresh in-memory Sink.
func NewMemory() *Memory { return &Memory{} }

// Append computes the hash chain entry and stores it.
func (m *Memory) Append(_ context.Context, e Event) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	normalizeEventClient(&e)
	if e.Timestamp.IsZero() {
		e.Timestamp = time.Now().UTC()
	}
	e.PrevHash = m.lastHash
	e.Hash = eventHash(e, m.lastHash)
	m.events = append(m.events, e)
	m.lastHash = e.Hash
	return nil
}

// Verify walks the chain and returns ErrChainBroken on any mismatch.
func (m *Memory) Verify(_ context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	prev := ""
	for i, e := range m.events {
		if e.PrevHash != prev {
			return errChainAt(ErrChainBroken, i, "PrevHash mismatch")
		}
		if eventHash(e, prev) != e.Hash {
			return errChainAt(ErrChainBroken, i, "Hash mismatch")
		}
		prev = e.Hash
	}
	return nil
}

// Events returns a copy of the recorded events.
func (m *Memory) Events() []Event {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Event, len(m.events))
	copy(out, m.events)
	return out
}

func errChainAt(err error, idx int, msg string) error {
	return chainErr{base: err, idx: idx, msg: msg}
}

type chainErr struct {
	base error
	idx  int
	msg  string
}

func (c chainErr) Error() string {
	return "audit: chain broken at index " + itoa(c.idx) + ": " + c.msg
}

func (c chainErr) Unwrap() error { return c.base }

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
