package audit

import (
	"context"
	_ "embed"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// schemaV2 is the published v2 record schema.
//
//go:embed schema/audit-event.v2.schema.json
var schemaV2 []byte

const schemaV2ID = "https://raw.githubusercontent.com/lennylabs/podium/main/pkg/audit/schema/audit-event.v2.schema.json"

func loadSchemaV2(t *testing.T) *jsonSchema {
	t.Helper()
	var s jsonSchema
	if err := json.Unmarshal(schemaV2, &s); err != nil {
		t.Fatalf("decode schema v2: %v", err)
	}
	return &s
}

// The v2 schema declares the members, required set, and member schemas of
// v1, and differs only in schema_version, hash, and prev_hash.
//
// Spec: §8.1
func TestSchemaV2_MembersOfV1(t *testing.T) {
	t.Parallel()
	v1, v2 := loadSchemaV1(t), loadSchemaV2(t)
	if v2.ID != schemaV2ID || v2.Dialect != v1.Dialect {
		t.Errorf("$id = %q, $schema = %q", v2.ID, v2.Dialect)
	}
	if !reflect.DeepEqual(propertyNames(v1), propertyNames(v2)) || !reflect.DeepEqual(v1.Required, v2.Required) {
		t.Fatalf("v2 properties %v required %v, want v1's %v %v", propertyNames(v2), v2.Required, propertyNames(v1), v1.Required)
	}
	for name, p := range v1.Properties {
		switch name {
		case "schema_version", "hash", "prev_hash":
			continue
		}
		if !reflect.DeepEqual(p, v2.Properties[name]) {
			t.Errorf("property %s differs between v1 and v2", name)
		}
	}
	if got := string(v2.property(t, "schema_version").Const); got != "2" {
		t.Errorf("schema_version const = %s, want 2", got)
	}
}

// A record a v2 stream emits, and its successor that links to it with 96
// digits, validate against the v2 schema and not against v1; a v2 record
// whose 64-digit prev_hash names a v1 record also validates.
//
// Spec: §8.1, §8.6
func TestSchemaV2_StreamRecordConforms(t *testing.T) {
	t.Parallel()
	v1, v2 := loadSchemaV1(t), loadSchemaV2(t)
	w := &writeRecorder{}
	s, err := Open(context.Background(), "stdout", OpenOptions{Stdout: w, SchemaVersion: SchemaVersion2})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	for _, e := range []Event{fullEvent(), {Type: EventRetentionEnforced}} {
		if err := s.Append(context.Background(), e); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}
	for i, line := range w.snapshot() {
		var record map[string]any
		if err := json.Unmarshal(line, &record); err != nil {
			t.Fatalf("line %d: %v", i, err)
		}
		if errs := v2.validate("record", record); len(errs) != 0 {
			t.Errorf("line %d against v2: %v", i, errs)
		}
		if errs := v1.validate("record", record); len(errs) == 0 {
			t.Errorf("line %d validated against v1", i)
		}
	}
	mixed := map[string]any{
		"type": "artifact.loaded", "timestamp": "2026-12-08T10:00:00Z", "schema_version": float64(2),
		"hash": strings.Repeat("a", 96), "prev_hash": strings.Repeat("b", 64),
	}
	if errs := v2.validate("record", mixed); len(errs) != 0 {
		t.Errorf("v2 record linking to a v1 record: %v", errs)
	}
	for name, mutate := range map[string]func(map[string]any){
		"64-digit hash":     func(r map[string]any) { r["hash"] = strings.Repeat("a", 64) },
		"80-digit link":     func(r map[string]any) { r["prev_hash"] = strings.Repeat("b", 80) },
		"schema_version 1":  func(r map[string]any) { r["schema_version"] = float64(1) },
		"no schema_version": func(r map[string]any) { delete(r, "schema_version") },
	} {
		r := map[string]any{}
		for k, v := range mixed {
			r[k] = v
		}
		mutate(r)
		if errs := v2.validate("record", r); len(errs) == 0 {
			t.Errorf("%s: the v2 schema admitted %v", name, r)
		}
	}
}
