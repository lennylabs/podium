package attest

import (
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/lennylabs/podium/pkg/layer/layerid"
	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/version"
)

// Request is what a consumer asked a registry for: the requested ID as the
// consumer sent it, the pin as it sent it, empty for latest, and the raw
// layer ID it named, empty when it named none.
type Request struct {
	ID    string
	Pin   string
	Layer string
	// RequireLayerVerification is the consumer's §4.7.10 layer verification
	// setting. When it is set, the binding refuses a version 2 record on a
	// request that names no layer, as it does on one that names a layer.
	RequireLayerVerification bool
	// ImplicitLayer reports that Layer came from a registry response, the
	// layer of a sync-manifest entry, rather than from the consumer's caller
	// or configuration. Such a request accepts a version 2 record while
	// RequireLayerVerification is false; the consumer applies its own checks
	// to that record (§7.5).
	ImplicitLayer bool
}

// RequiresRecordV3 reports whether the binding refuses a version 2 delivery
// record for r: the request names a layer explicitly, or the consumer's
// layer verification setting is true.
//
// Spec: §4.7.10 (Record version negotiation), §4.7.11 (Request binding)
func (r Request) RequiresRecordV3() bool {
	return (r.Layer != "" && !r.ImplicitLayer) || r.RequireLayerVerification
}

// CheckRequestedID applies the §4.7.11 well-formed rule to a requested ID.
// A consumer calls it before it sends the request, and an ID that breaks
// the rule is a materialize.request_mismatch Failure with the constraint
// id_form. The rule runs under every mode, none included, because the
// adapters join an ID to a directory with path.Join, and an ID such as
// GIT~1, which Windows resolves to .git, would otherwise place output in
// the repository's Git directory.
//
// Spec: §4.7.11 (Well-formed requests and records)
func CheckRequestedID(id string) error {
	if why := pathFormViolation(id, true); why != "" {
		return fail(CodeRequestMismatch, ConstraintIDForm, "the requested ID "+why, nil)
	}
	return nil
}

// RefuseRequestedLayerRef is the refusal of a requested reference whose
// layer qualifier breaks the §4.6 layer ID rule, such as one that an earlier
// release wrote with a percent-encoded byte. It is the
// materialize.request_mismatch Failure with the constraint id_form that every
// other malformed reference receives, with a reason that names the qualifier.
//
// Spec: §4.2 (Layer-qualified references), §4.7.11 (Well-formed requests)
func RefuseRequestedLayerRef() error {
	return fail(CodeRequestMismatch, ConstraintIDForm, "the layer qualifier of the requested reference breaks the layer ID rule: "+layerid.Rule, nil)
}

// CheckResourcePath applies the §4.7.11 well-formed rule to one resource
// path of a served record, on the platform of the consumer. A path that
// breaks it is a materialize.request_mismatch Failure with the constraint
// resource_path.
//
// Spec: §4.7.11 (Well-formed requests and records)
func CheckResourcePath(p string) error {
	if why := pathFormViolation(p, false); why != "" {
		return fail(CodeRequestMismatch, ConstraintResourcePath, "a resource path "+why, nil)
	}
	return nil
}

// CheckRecordPaths applies CheckResourcePath to every resource path of a
// served record, in ascending path order so the refusal names the same path
// on every run.
//
// Spec: §4.7.11 (Well-formed requests and records)
func CheckRecordPaths(rec version.DeliveryRecord) error {
	for _, p := range sortedKeys(rec.Resources) {
		if err := CheckResourcePath(p); err != nil {
			return err
		}
	}
	return nil
}

// pathFormViolation returns why p breaks the well-formed rule, or "" when
// it meets it. An ID also refuses a segment that begins with a dot, which
// no discovered package has, and an @, which no canonical ID holds and
// which would let a requested ID spell the versioned subject name of
// another artifact; a resource path may hold either, such as
// .github/workflow.yml.
func pathFormViolation(p string, isID bool) string {
	switch {
	case p == "":
		return "is empty"
	case strings.HasPrefix(p, "/"):
		return "begins with /"
	case !isID && filepath.VolumeName(p) != "":
		return "begins with a volume name"
	}
	for _, seg := range strings.Split(p, "/") {
		if why := segmentViolation(seg, isID); why != "" {
			return why
		}
	}
	return ""
}

// segmentViolation returns why one segment of a requested ID (isID) or of a
// resource path breaks the well-formed rule, or "" when it meets it.
func segmentViolation(seg string, isID bool) string {
	switch {
	case seg == "":
		return "holds an empty segment"
	case !utf8.ValidString(seg):
		return "is not valid UTF-8"
	case strings.ContainsRune(seg, '\\'):
		return "holds a backslash"
	case strings.ContainsFunc(seg, isControl):
		return "holds a control character"
	case seg == "." || seg == "..":
		return fmt.Sprintf("holds the segment %q", seg)
	case isID && strings.HasPrefix(seg, "."):
		return "holds a segment that begins with ."
	case isID && strings.Contains(seg, "@"):
		return "holds @"
	case !IsPortableName(seg):
		return fmt.Sprintf("holds the segment %q, which is not a portable name", seg)
	}
	return ""
}

// isControl reports whether r is a control character of the well-formed
// rule: U+0000 to U+001F and U+007F to U+009F.
func isControl(r rune) bool {
	return r <= 0x1F || (r >= 0x7F && r <= 0x9F)
}

// BindRequest applies the §4.7.11 request binding to a record that the
// §4.7.10 procedure verified: the served ID equals the requested ID byte for
// byte, the served version or content hash meets the pin as the registry's
// own pin rule reads it, the record is of version 3 where the request names
// a layer or the consumer requires layer verification, and the layer a
// version 3 record frames equals a layer the request names. A failure is a
// materialize.request_mismatch Failure with the constraint id, version,
// content_hash, delivery_record, or layer, which no mode reduces to a
// warning.
//
// Spec: §4.7.11 (Request binding)
func BindRequest(req Request, rec version.DeliveryRecord) error {
	if rec.ID != req.ID {
		return fail(CodeRequestMismatch, ConstraintID, "the served ID differs from the requested ID", nil)
	}
	if err := bindPin(req.Pin, rec); err != nil {
		return err
	}
	return bindLayer(req, rec)
}

// bindLayer applies the two layer conditions of the binding. A version 2
// record attests no layer, so a request that needs one refuses it, and the
// message names both causes §6.10 gives: a registry before 0.8.0, which
// serves no version 3 record, and a party on the network path that removed
// the request header.
//
// Spec: §4.7.10 (Record version negotiation, Layer verification setting),
// §4.7.11 (Request binding)
func bindLayer(req Request, rec version.DeliveryRecord) error {
	if req.RequiresRecordV3() && !version.FramesLayer(rec.RecordVersion) {
		return NewVersion2Failure("the registry served a version 2 delivery record, which attests no layer; a registry serves no version 3 record when it runs a release before 0.8.0 or when a party on the network path removed the request header")
	}
	// Only a version 3 or version 4 record frames a layer. A version 2
	// record reaches here only for a request that names no layer or names
	// it implicitly.
	if version.FramesLayer(rec.RecordVersion) && req.Layer != "" && rec.Layer != req.Layer {
		return fail(CodeRequestMismatch, ConstraintLayer, "the served layer differs from the requested layer", nil)
	}
	return nil
}

// bindPin compares the served version or content hash with pin. A pin is
// parsed by version.ParsePin, the parser the registry resolves pins with,
// so the binding refuses no answer the registry's own rule selects.
func bindPin(pin string, rec version.DeliveryRecord) error {
	refuse := func(detail string) error {
		return fail(CodeRequestMismatch, ConstraintVersion, detail, nil)
	}
	p, err := version.ParsePin(pin)
	if err != nil {
		return refuse("the pin names no version a registry can serve")
	}
	switch p.Kind {
	case version.PinLatest:
		return nil
	case version.PinContentHash:
		if rec.ContentHash != p.ContentHash() {
			return fail(CodeRequestMismatch, ConstraintContentHash, "the served content hash differs from the content pin", nil)
		}
		return nil
	case version.PinContentDigest:
		// Spec: §4.7.11 (Request binding) — a version 2 record frames no
		// content digest, so it answers no sha384: pin.
		if !version.FramesLayer(rec.RecordVersion) {
			return fail(CodeRequestMismatch, ConstraintContentDigest, "a sha384: content pin needs a delivery record of version 3 or later, and the registry served a version 2 record, which carries no content digest", nil)
		}
		if rec.ContentDigest != p.ContentDigest() {
			return fail(CodeRequestMismatch, ConstraintContentDigest, "the served content digest differs from the content pin", nil)
		}
		return nil
	case version.PinExact:
		if p.Auto {
			if rec.Version != pin {
				return refuse("the served version differs from the registry-assigned pin")
			}
			return nil
		}
		return bindNumbers(rec.Version, p, 3, refuse)
	case version.PinMinor:
		return bindNumbers(rec.Version, p, 2, refuse)
	case version.PinMajor:
		return bindNumbers(rec.Version, p, 1, refuse)
	}
	// ParsePin returns no other kind; a new kind binds nothing until the
	// binding states it, so it is refused rather than admitted.
	return refuse("the pin is of an unknown kind")
}

// bindNumbers requires served to have the major.minor.patch form and its
// first n numbers to equal those of p by value. A pin with a negative
// number names no version.
func bindNumbers(served string, p version.Pin, n int, refuse func(string) error) error {
	want := []int{p.Major, p.Minor, p.Patch}[:n]
	for _, v := range want {
		if v < 0 {
			return refuse("the pin holds a negative number and names no version")
		}
	}
	got, ok := servedNumbers(served)
	if !ok {
		return refuse("the served version does not have the major.minor.patch form")
	}
	for i, v := range want {
		if got[i] != fmt.Sprint(v) {
			return refuse("the served version does not meet the pin")
		}
	}
	return nil
}

// servedNumbers splits a served version of the major.minor.patch form into
// its three numbers, each with its leading zeros removed so that numbers
// compare by value as decimal text, whatever their size.
func servedNumbers(v string) ([3]string, bool) {
	var out [3]string
	if manifest.ValidateVersion(v) != nil {
		return out, false
	}
	for i, part := range strings.SplitN(v, ".", 3) {
		trimmed := strings.TrimLeft(part, "0")
		if trimmed == "" {
			trimmed = "0"
		}
		out[i] = trimmed
	}
	return out, true
}

// BatchRequest is what a §7.6.2 batch request asked for: the IDs, an ID
// once for each time the request lists it; the version_pins and layer_pins
// maps; and the consumer's §4.7.10 layer verification setting.
type BatchRequest struct {
	IDs                      []string
	Pins                     map[string]string
	LayerPins                map[string]string
	RequireLayerVerification bool
}

// BindBatch applies the §4.7.11 rule for batch entries to the entries of a
// §7.6.2 batch response: req lists the IDs of the request with the pin and
// the requested layer of each. It returns one error for each entry, nil for an entry
// that is not ok and for an ok entry that answers the request. An ok entry
// whose id the request does not list, and each ok entry whose id occurs in
// more ok entries than the request lists it, fail with the constraint
// batch_entry; every other ok entry is bound by BindRequest under its ID's
// pin and requested layer. A requested ID that no entry answers is
// withheld, which the caller reports.
//
// Spec: §4.7.11 (Batch entries), §7.6.2
func BindBatch(req BatchRequest, entries []version.BatchEntry) []error {
	want := map[string]int{}
	for _, id := range req.IDs {
		want[id]++
	}
	got := map[string]int{}
	for _, e := range entries {
		if e.Status == "ok" && e.Err == nil {
			got[e.Served.Record.ID]++
		}
	}
	out := make([]error, len(entries))
	for i, e := range entries {
		if e.Status != "ok" || e.Err != nil {
			continue
		}
		id := e.Served.Record.ID
		if want[id] == 0 || got[id] > want[id] {
			out[i] = fail(CodeRequestMismatch, ConstraintBatchEntry, "the entry answers no requested ID, or repeats one", nil)
			continue
		}
		out[i] = BindRequest(Request{ID: id, Pin: req.Pins[id], Layer: req.LayerPins[id],
			RequireLayerVerification: req.RequireLayerVerification}, e.Served.Record)
	}
	return out
}
