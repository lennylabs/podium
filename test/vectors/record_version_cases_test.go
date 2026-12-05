package vectors_test

import (
	"strings"

	"github.com/lennylabs/podium/pkg/version"
)

// v3 returns rec as a version 3 record that frames layer and the content
// digest of the stored package rule names. Apply it before the resources, so
// the resource helpers fill the resource digest map.
func v3(rec version.DeliveryRecord, layer string) version.DeliveryRecord {
	rec.RecordVersion = version.DeliveryRecordV3
	rec.Layer = layer
	rec.ContentDigest = digest384("stored package " + strings.TrimPrefix(rec.ID, "acme/"))
	return rec
}

// recordVersionCases are the responses cases of the §4.7.10 record version:
// the delivery_record member that step 2 reads first, and the layer that a
// version 3 record frames after the identity.
func recordVersionCases() []responseCase {
	return []responseCase{
		{name: "version 3 record", spec: withInline(v3(rule("v3"), "team-finance"), map[string]string{"a.md": "a\n"})},
		// A layer ID outside the unreserved set frames its raw UTF-8 bytes;
		// only cache keys use the §4.2 encoding.
		{name: "version 3 record of a layer outside the unreserved set", spec: loadSpec{rec: v3(rule("v3-raw"), "acme/legal team é")}},
		{name: "version 3 record of a row with no layer", spec: loadSpec{rec: v3(rule("v3-nolayer"), "")}},
		{name: "version 3 record with a null layer", spec: loadSpec{rec: v3(rule("v3-null"), "")},
			edit: func(o object) object { return o.set("layer", "null") }},
		{name: "delivery_record written as 3.0", spec: loadSpec{rec: v3(rule("v3-float"), "team-finance")},
			edit: func(o object) object { return o.set("delivery_record", "3.0") }},
		{name: "delivery_record written as 3e0", spec: loadSpec{rec: v3(rule("v3-exp"), "team-finance")},
			edit: func(o object) object { return o.set("delivery_record", "3e0") }},
		{name: "repeated delivery_record frames the later member", spec: loadSpec{rec: v3(rule("v3-repeat"), "team-finance")},
			edit: func(o object) object { return o.before("delivery_record", "2") }},
		{name: "null delivery_record reads as version 2", spec: loadSpec{rec: rule("v2-null")},
			edit: func(o object) object { return o.plus("delivery_record", "null").plus("layer", str("team-finance")) }},
		// A version 2 record frames no layer, so its layer member is outside
		// the record whatever it holds.
		{name: "version 2 body with a layer member", spec: loadSpec{rec: rule("v2-layer")},
			edit: func(o object) object { return o.plus("layer", str("team-finance")) }},
		{name: "DELIVERY_RECORD beside no delivery_record is ignored", spec: loadSpec{rec: rule("v2-case")},
			edit: func(o object) object { return o.plus("DELIVERY_RECORD", "3") }},
		{name: "LAYER beside layer is ignored", spec: loadSpec{rec: v3(rule("v3-case"), "team-finance")},
			edit: func(o object) object { return o.plus("LAYER", str("alice-personal")) }},
	}
}

// refusedRecordVersionCases are the record version cases every consumer
// refuses with materialize.content_hash_mismatch.
func refusedRecordVersionCases() []responseCase {
	member := func(name, value string) responseCase {
		return responseCase{name: name, spec: loadSpec{rec: v3(rule("v3-bad"), "team-finance")},
			edit: func(o object) object { return o.set("delivery_record", value) }}
	}
	return []responseCase{
		member("delivery_record 2", "2"),
		member("delivery_record 0", "0"),
		member("delivery_record -4", "-4"),
		member("delivery_record 4.5", "4.5"),
		member("delivery_record 2147483648", "2147483648"),
		member("delivery_record as the string 4", `"4"`),
		member("delivery_record as a string", `"3"`),
		member("delivery_record true", "true"),
		member("delivery_record as an object", `{"version":3}`),
		member("delivery_record 3.5", "3.5"),
		{name: "version 3 numeric layer", spec: loadSpec{rec: v3(rule("v3-numeric"), "")},
			edit: func(o object) object { return o.set("layer", "5") }},
		{name: "version 3 layer changed after hashing", spec: loadSpec{rec: v3(rule("v3-moved"), "team-finance")},
			edit: func(o object) object { return o.set("layer", str("alice-personal")) }},
		// The registry hashed a version 2 record and the body claims version
		// 3, or the reverse; the tags differ, so neither hash reproduces.
		{name: "version 3 body under a version 2 hash", spec: loadSpec{rec: rule("v3-v2hash")},
			edit: func(o object) object { return o.plus("delivery_record", "3").plus("layer", str("team-finance")) }},
		{name: "version 2 body under a version 3 hash", spec: loadSpec{rec: v3(rule("v2-v3hash"), "team-finance")},
			edit: func(o object) object { return o.without("delivery_record") }},
		{name: "version 3 body under a version 3 hash of no layer", spec: loadSpec{rec: v3(rule("v3-lost"), "")},
			edit: func(o object) object { return o.plus("layer", str("team-finance")) }},
	}
}

// unsupportedRecordVersionCases are the cases of a registry of a later
// release that serves a record version above 3: every consumer refuses them
// with materialize.record_version_unsupported and the served version, before
// it reads any other member, so an unknown delivery_hash tag and members no
// record version of this release defines change nothing.
func unsupportedRecordVersionCases() []responseCase {
	later := func(name, value string, served int, edit func(object) object) responseCase {
		return responseCase{name: name, spec: loadSpec{rec: v3(rule("v4"), "team-finance")}, unsupported: served,
			edit: func(o object) object {
				o = o.set("delivery_record", value)
				if edit != nil {
					o = edit(o)
				}
				return o
			}}
	}
	return []responseCase{
		later("delivery_record 4", "4", 4, nil),
		later("delivery_record written as 4.0", "4.0", 4, nil),
		later("delivery_record 2147483647", "2147483647", 2147483647, nil),
		later("delivery_record 4 under an unknown digest tag", "4", 4, func(o object) object {
			return o.set("delivery_hash", str("sha512:"+strings.Repeat("ab", 64))).
				plus("record_extensions", `{"pqc":true}`)
		}),
		later("delivery_record 4 with a mistyped member", "4", 4, func(o object) object {
			return o.set("version", "5")
		}),
	}
}

// recordVersionBatchCases are the batch cases of the record version.
func recordVersionBatchCases(first, last entrySpec) []batchCase {
	around := func(name string, e entrySpec) batchCase {
		e.refuse = true
		return batchCase{name: name, entries: []entrySpec{first, e, last}}
	}
	return []batchCase{
		{name: "version 3 entries", entries: []entrySpec{
			okEntry(v3(rule("batch-v3"), "team-finance"), inlineRef("a.md", "a\n")),
			okEntry(v3(rule("batch-v3-nolayer"), "")),
		}},
		{name: "version 2 entry with a layer member", entries: []entrySpec{first, func() entrySpec {
			e := okEntry(rule("batch-v2-layer"))
			e.edit = func(o object) object { return o.set("layer", str("team-finance")) }
			return e
		}()}},
		around("version 3 entry under a version 2 hash", func() entrySpec {
			e := okEntry(rule("batch-v3-v2hash"))
			e.edit = func(o object) object { return o.plus("delivery_record", "3").set("layer", str("team-finance")) }
			return e
		}()),
		around("entry with delivery_record 2", func() entrySpec {
			e := okEntry(v3(rule("batch-v2-member"), "team-finance"))
			e.edit = func(o object) object { return o.set("delivery_record", "2") }
			return e
		}()),
		around("entry with delivery_record 4", func() entrySpec {
			e := okEntry(v3(rule("batch-v4"), "team-finance"))
			e.unsupported = 4
			e.edit = func(o object) object {
				return o.set("delivery_record", "4").set("delivery_hash", str("sha512:"+strings.Repeat("cd", 64)))
			}
			return e
		}()),
		around("version 3 entry whose layer changed after hashing", func() entrySpec {
			e := okEntry(v3(rule("batch-v3-moved"), "team-finance"))
			e.edit = func(o object) object { return o.set("layer", str("alice-personal")) }
			return e
		}()),
	}
}
