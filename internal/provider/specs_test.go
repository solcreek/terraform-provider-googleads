// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/solcreek/terraform-provider-googleads/internal/googleads"
)

// TestSpecsMatchTheAPI compares every field of every resource with what Google
// publishes: its existence, type and enum values, whether it can be changed, and
// whether the query that reads the resource may select it.
func TestSpecsMatchTheAPI(t *testing.T) {
	s := loadSchema()
	// Google would accept a change of these, but not every one.
	stricter := map[string]string{
		"campaign_budget.explicitly_shared": "a shared budget can never become one that is not shared",
	}
	for _, spec := range specs() {
		message := strings.ReplaceAll(strings.ToUpper(spec.name[:1])+googleads.Camel(spec.name)[1:], "_", "")
		if s.Schemas[message] == nil {
			t.Errorf("%s: no message %s", spec.name, message)
			continue
		}
		if kinds[spec.collection].resource != spec.name {
			t.Errorf("%s: unexpected collection %s", spec.name, spec.collection)
		}
		for column := range strings.SplitSeq(spec.selects(), ", ") {
			of, _, _ := strings.Cut(column, ".")
			if !slices.Contains(s.Selectable, column) || of != spec.name && !slices.Contains(attributed[spec.name], of) {
				t.Errorf("%s: cannot select %s", spec.name, column)
			}
		}
		if _, ok := s.Schemas[message]["status"]; ok != spec.hasStatus {
			t.Errorf("%s: hasStatus = %t", spec.name, spec.hasStatus)
		}
		for _, f := range spec.fields {
			if f.variant && f.name != "bidding_strategy" {
				types, _ := s.lookup(message, spec.typeField)
				if !slices.Contains(types.Enum, strings.ToUpper(f.name)) {
					t.Errorf("%s.%s: %s has no value for it", spec.name, f.name, spec.typeField)
				}
			}
			top, _ := s.lookup(message, strings.Split(f.path(), ".")[0])
			if spec.inner != "" && strings.HasPrefix(f.path(), spec.inner+".") {
				top, _ = s.lookup(message, strings.Join(strings.Split(f.path(), ".")[:2], "."))
			}
			if f.immutable != top.Immutable && stricter[spec.name+"."+f.name] == "" {
				t.Errorf("%s.%s: immutable = %t, but the API says %t", spec.name, f.name, f.immutable, top.Immutable)
			}
			compare(t, s, message, "", spec.name, f)
		}
	}
}

func compare(t *testing.T, s apiSchema, message, prefix, name string, f field) {
	t.Helper()
	name += "." + f.name
	got, ok := s.lookup(message, prefix+f.path())
	if !ok {
		t.Errorf("%s: the API has no field %s", name, prefix+f.path())
		return
	}
	if f.doc == "" {
		t.Errorf("%s: no documentation", name)
	}
	want := map[kind][]string{
		text: {"string"}, integer: {"int64", "integer"}, smallInt: {"integer"}, float: {"number"}, boolean: {"boolean"},
		stringList: {"array"}, object: {""}, objectSet: {"array"}, objectList: {"array"},
	}[f.kind]
	if !slices.Contains(want, got.Type) {
		t.Errorf("%s: kind %d, but the API has type %q", name, f.kind, got.Type)
	}
	if f.kind == integer && got.Type != "int64" {
		t.Errorf("%s: a number in JSON, not a string", name)
	}
	if got.ReadOnly && !f.readOnly {
		t.Errorf("%s: output only", name)
	}
	for _, v := range f.values {
		if !slices.Contains(got.Enum, v) {
			t.Errorf("%s: the API has no value %s", name, v)
		}
	}
	if len(got.Enum) > 0 && len(f.values) == 0 && !f.readOnly && f.strings == nil {
		t.Errorf("%s: an enum that is not validated", name)
	}
	if v, ok := f.def.(string); ok && !slices.Contains(f.values, v) {
		t.Errorf("%s: the default %s is no value", name, v)
	}
	for _, c := range f.children {
		if f.kind == object {
			compare(t, s, message, prefix+f.path()+".", name, c)
			continue
		}
		compare(t, s, got.Items, "", name, c)
	}
}

// TestSchemasAreValid lets the framework check the schemas made from the tables.
func TestSchemasAreValid(t *testing.T) {
	for _, spec := range specs() {
		var resp resource.SchemaResponse
		(&apiResource{spec: spec}).Schema(t.Context(), resource.SchemaRequest{}, &resp)
		if diags := resp.Schema.ValidateImplementation(t.Context()); diags.HasError() {
			t.Errorf("%s: %v", spec.name, diags)
		}
		if got, want := resp.Schema.Type().String(), len(spec.attrTypes()); want == 0 || got == "" {
			t.Errorf("%s: no attributes", spec.name)
		}
		for name, a := range resp.Schema.Attributes {
			if typ := spec.attrTypes()[name]; typ == nil || !a.GetType().Equal(typ) {
				t.Errorf("%s.%s: type %v, but the state has %v", spec.name, name, a.GetType(), typ)
			}
		}
	}
}
