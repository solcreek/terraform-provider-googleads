// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/float64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/solcreek/terraform-provider-googleads/internal/googleads"
)

type kind int

const (
	text       kind = iota // string
	integer                // int64, a string in JSON
	smallInt               // int32, a number in JSON
	float                  // double or float
	boolean                // bool
	stringList             // ordered list of strings
	object                 // message
	objectSet              // repeated message whose order has no meaning
	objectList             // repeated message, read-only
)

// field describes one attribute and the field of the API behind it. Everything
// a resource does with an attribute follows from it: the schema, the JSON of a
// create, the update mask, the query and the way back into the state.
type field struct {
	name string
	// api is the path of the field in the API, when it is not name. An attribute
	// can stand for a field of a nested message, such as `location` for
	// `location.geo_target_constant`.
	api  string
	kind kind
	doc  string

	required bool
	readOnly bool
	// computed: Google chooses a value when the configuration sets none, and the
	// attribute then shows it.
	computed bool
	// def is the value used when the configuration sets none: a string or a bool.
	def any
	// immutable: the API refuses changes, so that one creates a new object.
	immutable bool
	// variant: one of several fields of which exactly one is set (a oneof).
	variant bool
	// same reports that two values mean the same to Google, which may spell one
	// differently from the configuration.
	same func(a, b string) bool

	values   []string // of an enum
	strings  []validator.String
	ints     []validator.Int64
	floats   []validator.Float64
	lists    []validator.List
	sets     []validator.Set
	children []field // of an object
}

func (f field) path() string {
	if f.api != "" {
		return f.api
	}
	return f.name
}

func (f field) elementType() types.ObjectType {
	t := types.ObjectType{AttrTypes: map[string]attr.Type{}}
	for _, c := range f.children {
		t.AttrTypes[c.name] = c.attrType()
	}
	return t
}

func (f field) attrType() attr.Type {
	switch f.kind {
	case integer, smallInt:
		return types.Int64Type
	case float:
		return types.Float64Type
	case boolean:
		return types.BoolType
	case stringList:
		return types.ListType{ElemType: types.StringType}
	case object:
		return f.elementType()
	case objectSet:
		return types.SetType{ElemType: f.elementType()}
	case objectList:
		return types.ListType{ElemType: f.elementType()}
	}
	return types.StringType
}

func (f field) null() attr.Value {
	switch f.kind {
	case integer, smallInt:
		return types.Int64Null()
	case float:
		return types.Float64Null()
	case boolean:
		return types.BoolNull()
	case stringList:
		return types.ListNull(types.StringType)
	case object:
		return types.ObjectNull(f.elementType().AttrTypes)
	case objectSet:
		return types.SetNull(f.elementType())
	case objectList:
		return types.ListNull(f.elementType())
	}
	return types.StringNull()
}

// leaves returns the paths to select in a query, below prefix.
func (f field) leaves(prefix string) []string {
	if f.kind != object {
		return []string{prefix + f.path()}
	}
	var out []string
	for _, c := range f.children {
		out = append(out, c.leaves(prefix+f.path()+".")...)
	}
	return out
}

// encode returns the JSON of a value, and false when there is none to send.
func (f field) encode(v attr.Value) (any, bool) {
	if v == nil || v.IsNull() || v.IsUnknown() || f.readOnly {
		return nil, false
	}
	switch v := v.(type) {
	case types.String:
		return v.ValueString(), true
	case types.Int64:
		if f.kind == smallInt {
			return v.ValueInt64(), true
		}
		return strconv.FormatInt(v.ValueInt64(), 10), true
	case types.Float64:
		return v.ValueFloat64(), true
	case types.Bool:
		return v.ValueBool(), true
	case types.List:
		out := []any{}
		for _, e := range v.Elements() {
			out = append(out, e.(types.String).ValueString())
		}
		return out, true
	case types.Object:
		return encodeAll(f.children, v.Attributes()), true
	case types.Set:
		out := []any{}
		for _, e := range v.Elements() {
			out = append(out, encodeAll(f.children, e.(types.Object).Attributes()))
		}
		return out, true
	}
	panic(fmt.Sprintf("attribute %s: unexpected value %T", f.name, v)) // a bug in a field table
}

func encodeAll(fields []field, values map[string]attr.Value) googleads.Object {
	out := googleads.Object{}
	for _, f := range fields {
		if v, ok := f.encode(values[f.name]); ok {
			put(out, f.path(), v)
		}
	}
	return out
}

// put sets the value at a path, and creates the messages on the way.
func put(o googleads.Object, path string, v any) {
	for {
		name, rest, nested := strings.Cut(path, ".")
		name = googleads.Camel(name)
		if !nested {
			o[name] = v
			return
		}
		child, ok := o[name].(googleads.Object)
		if !ok {
			child = googleads.Object{}
			o[name] = child
		}
		o, path = child, rest
	}
}

// decode turns the JSON of a query's result into a value. Google leaves out
// fields that are not set, and sometimes those that are false, zero or empty.
func (f field) decode(v any) (attr.Value, error) {
	bad := func() error { return fmt.Errorf("unexpected value of `%s` from Google Ads: %v", f.path(), v) }
	if v == nil {
		switch {
		case f.kind == boolean && (f.def != nil || f.computed):
			return types.BoolValue(false), nil
		case f.kind == smallInt && f.required:
			return types.Int64Value(0), nil // such as the hour of midnight
		case f.kind == object && f.computed:
			v = map[string]any{}
		default:
			return f.null(), nil
		}
	}
	switch f.kind {
	case text:
		s, ok := v.(string)
		if !ok {
			return nil, bad()
		}
		if s == "" || s == "UNSPECIFIED" && f.values != nil {
			return f.null(), nil
		}
		return types.StringValue(s), nil
	case boolean:
		b, ok := v.(bool)
		if !ok {
			return nil, bad()
		}
		return types.BoolValue(b), nil
	case integer, smallInt:
		n, err := strconv.ParseInt(fmt.Sprint(v), 10, 64)
		if err != nil {
			return nil, bad()
		}
		if n == 0 && f.kind == integer && !f.required {
			return f.null(), nil // an amount that is not set
		}
		return types.Int64Value(n), nil
	case float:
		n, ok := v.(json.Number)
		if !ok {
			return nil, bad()
		}
		x, err := n.Float64()
		if err != nil {
			return nil, bad()
		}
		return types.Float64Value(x), nil
	case stringList:
		items, ok := v.([]any)
		if !ok {
			return nil, bad()
		}
		if len(items) == 0 {
			return f.null(), nil
		}
		var out []attr.Value
		for _, item := range items {
			s, ok := item.(string)
			if !ok {
				return nil, bad()
			}
			out = append(out, types.StringValue(s))
		}
		return types.ListValueMust(types.StringType, out), nil
	case object:
		m, ok := v.(map[string]any)
		if !ok {
			return nil, bad()
		}
		return f.decodeObject(m)
	case objectSet, objectList:
		items, ok := v.([]any)
		if !ok {
			return nil, bad()
		}
		out := []attr.Value{}
		for _, item := range items {
			m, ok := item.(map[string]any)
			if !ok {
				return nil, bad()
			}
			o, err := f.decodeObject(m)
			if err != nil {
				return nil, err
			}
			if !slices.ContainsFunc(out, o.Equal) {
				out = append(out, o)
			}
		}
		if f.kind == objectList {
			return types.ListValueMust(f.elementType(), out), nil
		}
		return types.SetValueMust(f.elementType(), out), nil
	}
	return nil, bad()
}

func (f field) decodeObject(m map[string]any) (attr.Value, error) {
	values := map[string]attr.Value{}
	for _, c := range f.children {
		v, err := c.decode(googleads.Row(m).Value(c.path()))
		if err != nil {
			return nil, err
		}
		values[c.name] = v
	}
	return types.ObjectValueMust(f.elementType().AttrTypes, values), nil
}

// diff adds what changed from state to plan to an update: the new values to body
// and their paths to mask.
func (f field) diff(plan, state attr.Value, prefix string, body googleads.Object, mask *[]string) {
	if f.readOnly || f.immutable || plan.IsUnknown() || plan.Equal(state) {
		return
	}
	if f.variant && plan.IsNull() {
		return // setting another variant clears this one
	}
	path := prefix + f.path()
	if f.kind != object {
		*mask = append(*mask, path)
		if v, ok := f.encode(plan); ok {
			put(body, path, v)
		}
		return
	}
	// A message itself can be in the mask only when it has no fields, so the
	// mask names fields. The body must still contain the message: with no value
	// in it, it says which variant is chosen.
	before, after := state.(types.Object), plan.(types.Object)
	if googleads.Row(body).Value(path) == nil {
		put(body, path, googleads.Object{})
	}
	for _, c := range f.children {
		old := c.null()
		if !before.IsNull() && !before.IsUnknown() {
			old = before.Attributes()[c.name]
		}
		value := c.null()
		if !after.IsNull() {
			value = after.Attributes()[c.name]
		}
		if before.IsNull() && value.IsNull() && !c.readOnly && !c.immutable {
			*mask = append(*mask, path+"."+c.path()) // a new variant: name all of its fields
			continue
		}
		c.diff(value, old, path+".", body, mask)
	}
}

// resolve fills in what the plan left unknown with what Google Ads returns. A
// known value stays as planned, which Terraform insists on; if Google changed
// it, the next refresh shows that.
func (f field) resolve(plan, got attr.Value) attr.Value {
	if plan.IsUnknown() {
		if got == nil || got.IsUnknown() {
			return f.null()
		}
		return got
	}
	p, ok := plan.(types.Object)
	if !ok || p.IsNull() {
		return plan
	}
	g, _ := got.(types.Object)
	values := map[string]attr.Value{}
	for _, c := range f.children {
		values[c.name] = c.resolve(p.Attributes()[c.name], g.Attributes()[c.name])
	}
	return types.ObjectValueMust(f.elementType().AttrTypes, values)
}

// keep returns the earlier value where Google's spelling of it means the same.
func (f field) keep(state, got attr.Value) attr.Value {
	switch g := got.(type) {
	case types.String:
		if s, ok := state.(types.String); ok && f.same != nil && !s.IsNull() && !g.IsNull() && f.same(s.ValueString(), g.ValueString()) {
			return state
		}
	case types.Object:
		s, ok := state.(types.Object)
		if !ok || s.IsNull() || s.IsUnknown() || g.IsNull() {
			return got
		}
		values := map[string]attr.Value{}
		for _, c := range f.children {
			values[c.name] = c.keep(s.Attributes()[c.name], g.Attributes()[c.name])
		}
		return types.ObjectValueMust(f.elementType().AttrTypes, values)
	}
	return got
}

func (f field) description() string {
	doc := f.doc
	if n := len(f.values); n > 0 && n <= 24 {
		doc += " One of `" + strings.Join(f.values, "`, `") + "`."
	}
	if f.def != nil {
		doc += fmt.Sprintf(" Defaults to `%v`.", f.def)
	}
	if f.computed {
		doc += " Google chooses it when it is not set."
	}
	if f.immutable {
		doc += " Changing it creates a new object."
	}
	return doc
}

func (f field) attribute() schema.Attribute {
	optional := !f.required && !f.readOnly
	computed := f.computed || f.readOnly || f.def != nil
	doc := f.description()

	// An attribute that Google fills in keeps its value through an update.
	keepsState := f.computed || f.readOnly

	switch f.kind {
	case text:
		a := schema.StringAttribute{MarkdownDescription: doc, Required: f.required, Optional: optional, Computed: computed}
		if f.def != nil {
			a.Default = stringdefault.StaticString(f.def.(string))
		}
		if keepsState {
			a.PlanModifiers = append(a.PlanModifiers, stringplanmodifier.UseStateForUnknown())
		}
		if f.immutable {
			a.PlanModifiers = append(a.PlanModifiers, stringplanmodifier.RequiresReplace())
		}
		if !f.readOnly {
			// Google does not tell an empty string from one that is not set.
			a.Validators = append(a.Validators, stringvalidator.LengthAtLeast(1))
			if len(f.values) > 0 {
				a.Validators = []validator.String{stringvalidator.OneOf(f.values...)}
			}
			a.Validators = append(a.Validators, f.strings...)
		}
		return a
	case integer, smallInt:
		a := schema.Int64Attribute{MarkdownDescription: doc, Required: f.required, Optional: optional, Computed: computed, Validators: f.ints}
		if keepsState {
			a.PlanModifiers = append(a.PlanModifiers, int64planmodifier.UseStateForUnknown())
		}
		if f.immutable {
			a.PlanModifiers = append(a.PlanModifiers, int64planmodifier.RequiresReplace())
		}
		return a
	case float:
		a := schema.Float64Attribute{MarkdownDescription: doc, Required: f.required, Optional: optional, Computed: computed, Validators: f.floats}
		if keepsState {
			a.PlanModifiers = append(a.PlanModifiers, float64planmodifier.UseStateForUnknown())
		}
		if f.immutable {
			a.PlanModifiers = append(a.PlanModifiers, float64planmodifier.RequiresReplace())
		}
		return a
	case boolean:
		a := schema.BoolAttribute{MarkdownDescription: doc, Required: f.required, Optional: optional, Computed: computed}
		if f.def != nil {
			a.Default = booldefault.StaticBool(f.def.(bool))
		}
		if keepsState {
			a.PlanModifiers = append(a.PlanModifiers, boolplanmodifier.UseStateForUnknown())
		}
		if f.immutable {
			a.PlanModifiers = append(a.PlanModifiers, boolplanmodifier.RequiresReplace())
		}
		return a
	case stringList:
		a := schema.ListAttribute{MarkdownDescription: doc, ElementType: types.StringType, Required: f.required, Optional: optional,
			Computed: computed, Validators: f.lists}
		if keepsState {
			a.PlanModifiers = append(a.PlanModifiers, listplanmodifier.UseStateForUnknown())
		}
		return a
	case object:
		a := schema.SingleNestedAttribute{MarkdownDescription: doc, Required: f.required, Optional: optional, Computed: computed,
			Attributes: attributes(f.children)}
		if keepsState {
			a.PlanModifiers = append(a.PlanModifiers, objectplanmodifier.UseStateForUnknown())
		}
		if f.immutable {
			a.PlanModifiers = append(a.PlanModifiers, objectplanmodifier.RequiresReplace())
		}
		return a
	case objectSet:
		return schema.SetNestedAttribute{MarkdownDescription: doc, Required: f.required, Optional: optional, Computed: computed,
			Validators: f.sets, NestedObject: schema.NestedAttributeObject{Attributes: attributes(f.children)}}
	case objectList:
		return schema.ListNestedAttribute{MarkdownDescription: doc, Computed: true,
			PlanModifiers: []planmodifier.List{listplanmodifier.UseStateForUnknown()},
			NestedObject:  schema.NestedAttributeObject{Attributes: attributes(f.children)}}
	}
	panic("attribute " + f.name + ": unknown kind")
}

func attributes(fields []field) map[string]schema.Attribute {
	out := map[string]schema.Attribute{}
	for _, f := range fields {
		out[f.name] = f.attribute()
	}
	return out
}
