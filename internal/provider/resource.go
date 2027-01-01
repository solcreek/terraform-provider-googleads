// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/solcreek/terraform-provider-googleads/internal/googleads"
)

// spec describes a resource. The Google Ads API treats all of them alike: a
// query reads them, and a mutate creates, updates or removes them.
type spec struct {
	name       string // as in queries, such as ad_group; also the name of the Terraform resource
	collection string // as in resource names, such as adGroups
	noun       string // for messages, such as "ad group"
	doc        string
	fields     []field

	// parent is the attribute with the resource name of an object in the same
	// account. A resource without one has the attribute `customer_id` instead.
	parent string
	// hasStatus: the resource has a status, and REMOVED means that it is gone.
	hasStatus bool
	// under lists the resources that take this one with them when removed.
	under []string
	// typeField names the field with the type, which tells the variant:
	// MAXIMIZE_CONVERSIONS goes with the field `maximize_conversions`.
	typeField string
	// protected says what is lost with the object. It then has the attribute
	// `deletion_protection`.
	protected string
	// permanent: the API cannot remove objects of this kind.
	permanent bool
	// fixedType: an object keeps its variant, so that another one creates a new object.
	fixedType bool
	// inner is a message that another collection updates: an ad group ad's `ad`
	// is changed through `ads`.
	inner, innerCollection string
	// check validates attributes that depend on each other.
	check func(values map[string]attr.Value, diags *diag.Diagnostics)
}

const (
	idName         = "id"
	customerName   = "customer_id"
	protectionName = "deletion_protection"
)

var customerPattern = regexp.MustCompile(`^[0-9]{10}$`)

// namePattern matches the resource names of a collection.
func namePattern(collection string) *regexp.Regexp {
	return regexp.MustCompile(`^customers/[0-9]+/` + collection + `/[A-Za-z0-9_~-]+$`)
}

func (s *spec) selects() string {
	out := []string{"resource_name"}
	if s.hasStatus {
		out = append(out, "status")
	}
	if s.typeField != "" {
		out = append(out, s.typeField)
	}
	for _, f := range s.fields {
		out = append(out, f.leaves("")...)
	}
	seen := map[string]bool{}
	var unique []string
	for _, p := range out {
		if !seen[p] {
			seen[p] = true
			unique = append(unique, s.name+"."+p)
		}
	}
	for _, parent := range s.under {
		unique = append(unique, parent+".status")
	}
	return strings.Join(unique, ", ")
}

func (s *spec) attrTypes() map[string]attr.Type {
	out := map[string]attr.Type{idName: types.StringType}
	if s.parent == "" {
		out[customerName] = types.StringType
	}
	if s.protected != "" {
		out[protectionName] = types.BoolType
	}
	for _, f := range s.fields {
		out[f.name] = f.attrType()
	}
	return out
}

// decode returns the attributes that a row sets. The second result is the type
// of the object when no attribute stands for it.
func (s *spec) decode(row googleads.Row) (map[string]attr.Value, string, error) {
	values := map[string]attr.Value{}
	variant := strings.ToLower(row.Text(s.name + "." + s.typeField))
	known, filled := false, ""
	for _, f := range s.fields {
		raw := row.Value(s.name + "." + f.path())
		if f.variant {
			if m, ok := raw.(map[string]any); filled == "" && raw != nil && raw != "" && (!ok || len(m) > 0) {
				filled = f.name
			}
			known = known || f.name == variant
			continue
		}
		v, err := f.decode(raw)
		if err != nil {
			return nil, "", err
		}
		values[f.name] = v
	}
	if filled != "" {
		variant, known = filled, true // what is there tells more than the type
	}
	for _, f := range s.fields {
		if !f.variant {
			continue
		}
		values[f.name] = f.null()
		if f.name != variant {
			continue
		}
		raw := row.Value(s.name + "." + f.path())
		if raw == nil && f.kind == object {
			raw = map[string]any{} // a message without values may be left out
		}
		v, err := f.decode(raw)
		if err != nil {
			return nil, "", err
		}
		values[f.name] = v
	}
	if s.typeField != "" && !known && s.hasVariants() {
		return values, strings.ToUpper(variant), nil
	}
	return values, "", nil
}

func (s *spec) hasVariants() bool {
	for _, f := range s.fields {
		if f.variant {
			return true
		}
	}
	return false
}

// apiResource implements every resource of the provider from its spec.
type apiResource struct {
	clientHolder
	spec *spec
}

var (
	_ resource.ResourceWithModifyPlan     = (*apiResource)(nil)
	_ resource.ResourceWithImportState    = (*apiResource)(nil)
	_ resource.ResourceWithValidateConfig = (*apiResource)(nil)
)

func (r *apiResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + r.spec.name
}

func (r *apiResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	s := r.spec
	attrs := attributes(s.fields)
	id := "1234567890"
	attrs[idName] = schema.StringAttribute{
		MarkdownDescription: fmt.Sprintf("Resource name, such as `customers/%s/%s/%s`. Other resources refer to the %s with it.",
			id, s.collection, exampleID(s), s.noun),
		Computed:      true,
		PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
	}
	if s.parent == "" {
		attrs[customerName] = schema.StringAttribute{
			MarkdownDescription: "ID of the Google Ads account, ten digits without hyphens. Defaults to the `customer_id` of the provider. " +
				"Changing it creates a new object.",
			Optional:      true,
			Computed:      true,
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			Validators:    []validator.String{customerValidator()},
		}
	}
	if s.protected != "" {
		attrs[protectionName] = schema.BoolAttribute{
			MarkdownDescription: "Refuse to remove or replace the " + s.noun + ". Defaults to `true`, because " + s.protected +
				" Apply `false` before destroying it.",
			Optional: true,
			Computed: true,
			Default:  booldefault.StaticBool(true),
		}
	}
	resp.Schema = schema.Schema{MarkdownDescription: s.doc, Attributes: attrs}
}

// exampleID returns an ID of the form that the collection uses.
func exampleID(s *spec) string {
	switch {
	case s.name == "customer_asset":
		return "222~SITELINK"
	case strings.HasSuffix(s.name, "_asset"):
		return "111~222~SITELINK"
	case s.parent != "" && s.name != "ad_group":
		return "111~222"
	}
	return "111"
}

func (r *apiResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	values := objectValues(ctx, req.Config.Get, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	var names, set []string
	unknown := false
	for _, f := range r.spec.fields {
		if !f.variant {
			continue
		}
		names = append(names, "`"+f.name+"`")
		switch v := values[f.name]; {
		case v.IsUnknown():
			unknown = true
		case !v.IsNull():
			set = append(set, "`"+f.name+"`")
		}
	}
	if len(names) > 0 && (len(set) > 1 || len(set) == 0 && !unknown) {
		got := "none is set"
		if len(set) > 0 {
			got = strings.Join(set, " and ") + " are set"
		}
		resp.Diagnostics.AddError("Invalid combination of arguments",
			fmt.Sprintf("Set exactly one of %s: %s.", strings.Join(names, ", "), got))
	}
	if r.spec.check != nil {
		r.spec.check(values, &resp.Diagnostics)
	}
}

func (r *apiResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	var state, plan map[string]attr.Value
	if !req.State.Raw.IsNull() {
		state = objectValues(ctx, req.State.Get, &resp.Diagnostics)
	}
	if !req.Plan.Raw.IsNull() {
		plan = objectValues(ctx, req.Plan.Get, &resp.Diagnostics)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	if plan == nil {
		// Checked while planning as well as in Delete: otherwise a destroy would
		// remove the ads and keywords first, and only then find the campaign
		// protected.
		r.refuseProtected(state, "", &resp.Diagnostics)
		return
	}
	replaced := ""
	if r.spec.parent == "" && r.client != nil {
		var configured types.String
		resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root(customerName), &configured)...)
		customer := plan[customerName].(types.String)
		if configured.IsNull() && r.client.CustomerID() != "" {
			customer = types.StringValue(r.client.CustomerID())
			resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root(customerName), customer)...)
		}
		if customer.IsUnknown() && configured.IsNull() {
			resp.Diagnostics.AddAttributeError(path.Root(customerName), "Missing customer ID",
				"Set `customer_id` here or in the provider configuration: the ID of the Google Ads account, ten digits without hyphens.")
			return
		}
		if state != nil && !customer.Equal(state[customerName]) {
			resp.RequiresReplace = append(resp.RequiresReplace, path.Root(customerName))
			replaced = customerName
		}
	}
	if state == nil {
		return
	}
	for _, f := range r.spec.fields {
		if f.immutable && !plan[f.name].Equal(state[f.name]) {
			replaced = f.name
		}
		if f.variant && r.spec.fixedType && plan[f.name].IsNull() != state[f.name].IsNull() {
			resp.RequiresReplace = append(resp.RequiresReplace, path.Root(f.name))
		}
	}
	if replaced != "" {
		r.refuseProtected(state, replaced, &resp.Diagnostics)
	}
}

// refuseProtected adds an error when the object may not be removed, and reports
// whether it did. The attribute that forces a replacement is named if there is one.
func (r *apiResource) refuseProtected(state map[string]attr.Value, attribute string, diags *diag.Diagnostics) bool {
	protection, ok := state[protectionName].(types.Bool)
	if !ok || !protection.IsNull() && !protection.ValueBool() {
		return false
	}
	what := fmt.Sprintf("The %s %s", r.spec.noun, state[idName].(types.String).ValueString())
	if name, ok := state["name"].(types.String); ok && !name.IsNull() {
		what += fmt.Sprintf(" (%q)", name.ValueString())
	}
	if attribute != "" {
		what += fmt.Sprintf(" would be replaced, because `%s` cannot be changed in place. It", attribute)
	}
	diags.AddError("Deletion protection is enabled",
		what+" has `deletion_protection = true`, so it is not removed. Set `deletion_protection = false` and apply that first.")
	return true
}

func (r *apiResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	values := objectValues(ctx, req.Plan.Get, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	customer, err := r.customer(values)
	if err != nil {
		resp.Diagnostics.AddError("Cannot create the "+r.spec.noun, err.Error())
		return
	}
	name, err := r.client.Create(ctx, customer, r.spec.collection, encodeAll(r.spec.fields, values))
	if err != nil {
		resp.Diagnostics.AddError("Cannot create the "+r.spec.noun, err.Error())
		return
	}
	values[idName] = types.StringValue(name)
	if r.spec.parent == "" {
		values[customerName] = types.StringValue(customer)
	}
	r.store(ctx, values, resp.State.Set, &resp.Diagnostics)
}

// customer returns the account that a new object belongs to.
func (r *apiResource) customer(values map[string]attr.Value) (string, error) {
	if r.spec.parent != "" {
		customer, _, _, err := googleads.SplitName(values[r.spec.parent].(types.String).ValueString())
		return customer, err
	}
	if v := values[customerName].(types.String).ValueString(); v != "" {
		return v, nil
	}
	if v := r.client.CustomerID(); v != "" {
		return v, nil
	}
	return "", fmt.Errorf("set `customer_id` on the resource or in the provider configuration")
}

// store writes the state after a create or an update. Only when the plan left
// something to Google does it read the object, which costs an operation of the
// daily quota.
func (r *apiResource) store(ctx context.Context, values map[string]attr.Value, set func(context.Context, any) diag.Diagnostics, diags *diag.Diagnostics) {
	unknown := false
	known := maps.Clone(values)
	for _, f := range r.spec.fields {
		known[f.name] = f.resolve(values[f.name], nil)
		unknown = unknown || !known[f.name].Equal(values[f.name])
	}
	// The change is made, so it has to be in the state whatever happens next.
	diags.Append(set(ctx, types.ObjectValueMust(r.spec.attrTypes(), known))...)
	if !unknown || diags.HasError() {
		return
	}
	name := values[idName].(types.String).ValueString()
	row, err := r.get(ctx, name)
	if err != nil || row == nil {
		reason := "it is not returned yet"
		if err != nil {
			reason = err.Error()
		}
		diags.AddWarning("Cannot read the "+r.spec.noun+" back",
			fmt.Sprintf("The change to %s was made. The values that Google chose for it are missing from the state until the next refresh: %s",
				name, reason))
		return
	}
	got, _, err := r.spec.decode(row)
	if err != nil {
		diags.AddWarning("Cannot read the "+r.spec.noun+" back", err.Error())
		return
	}
	for _, f := range r.spec.fields {
		known[f.name] = f.resolve(values[f.name], got[f.name])
	}
	diags.Append(set(ctx, types.ObjectValueMust(r.spec.attrTypes(), known))...)
}

// get returns the row of an object, or nil when it is gone. Google keeps removed
// objects and goes on returning them, and does not mark what was below them.
func (r *apiResource) get(ctx context.Context, name string) (googleads.Row, error) {
	row, err := r.client.Get(ctx, r.spec.name, r.spec.selects(), name)
	if err != nil || row == nil {
		return nil, err
	}
	for _, resource := range append([]string{r.spec.name}, r.spec.under...) {
		if row.Text(resource+".status") == "REMOVED" {
			return nil, nil
		}
	}
	return row, nil
}

func (r *apiResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	values := objectValues(ctx, req.State.Get, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	name := values[idName].(types.String).ValueString()
	row, err := r.get(ctx, name)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read the "+r.spec.noun, err.Error())
		return
	}
	if row == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	got, _, err := r.spec.decode(row)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read the "+r.spec.noun, err.Error())
		return
	}
	for _, f := range r.spec.fields {
		values[f.name] = f.keep(values[f.name], got[f.name])
	}
	if r.spec.parent == "" {
		customer, _, _, err := googleads.SplitName(name)
		if err != nil {
			resp.Diagnostics.AddError("Cannot read the "+r.spec.noun, err.Error())
			return
		}
		values[customerName] = types.StringValue(customer)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, types.ObjectValueMust(r.spec.attrTypes(), values))...)
}

func (r *apiResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	plan := objectValues(ctx, req.Plan.Get, &resp.Diagnostics)
	state := objectValues(ctx, req.State.Get, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	body, mask := googleads.Object{}, []string{}
	for _, f := range r.spec.fields {
		f.diff(plan[f.name], state[f.name], "", body, &mask)
	}
	name := state[idName].(types.String).ValueString()
	if err := r.update(ctx, name, body, mask); err != nil {
		resp.Diagnostics.AddError("Cannot update the "+r.spec.noun, err.Error())
		return
	}
	r.store(ctx, plan, resp.State.Set, &resp.Diagnostics)
}

func (r *apiResource) update(ctx context.Context, name string, body googleads.Object, mask []string) error {
	var outer, inner []string
	for _, p := range mask {
		if rest, ok := strings.CutPrefix(p, r.spec.inner+"."); ok && r.spec.inner != "" {
			inner = append(inner, rest)
		} else {
			outer = append(outer, p)
		}
	}
	if len(inner) > 0 {
		customer, _, id, err := googleads.SplitName(name)
		if err != nil {
			return err
		}
		id = id[strings.LastIndex(id, "~")+1:]
		object, _ := body[googleads.Camel(r.spec.inner)].(googleads.Object)
		if object == nil {
			object = googleads.Object{}
		}
		if err := r.client.Update(ctx, fmt.Sprintf("customers/%s/%s/%s", customer, r.spec.innerCollection, id), object, inner); err != nil {
			return err
		}
		delete(body, googleads.Camel(r.spec.inner))
	}
	if len(outer) == 0 {
		return nil
	}
	return r.client.Update(ctx, name, body, outer)
}

func (r *apiResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	values := objectValues(ctx, req.State.Get, &resp.Diagnostics)
	if resp.Diagnostics.HasError() || r.refuseProtected(values, "", &resp.Diagnostics) {
		return
	}
	name := values[idName].(types.String).ValueString()
	if r.spec.permanent {
		resp.Diagnostics.AddWarning("The "+r.spec.noun+" stays in Google Ads",
			fmt.Sprintf("The Google Ads API cannot remove an %s. %s is no longer managed, and serves nowhere once nothing links to it.", r.spec.noun, name))
		return
	}
	if err := r.client.Remove(ctx, name); err != nil {
		resp.Diagnostics.AddError("Cannot remove the "+r.spec.noun, err.Error())
	}
}

func (r *apiResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if !namePattern(r.spec.collection).MatchString(req.ID) {
		resp.Diagnostics.AddError("Invalid import ID",
			fmt.Sprintf("Expected a resource name such as `customers/1234567890/%s/%s`, got %q.", r.spec.collection, exampleID(r.spec), req.ID))
		return
	}
	row, err := r.get(ctx, req.ID)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read the "+r.spec.noun, err.Error())
		return
	}
	if row == nil {
		resp.Diagnostics.AddError("Cannot import the "+r.spec.noun, req.ID+" does not exist, or has been removed.")
		return
	}
	_, unsupported, err := r.spec.decode(row)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read the "+r.spec.noun, err.Error())
		return
	}
	if unsupported != "" {
		resp.Diagnostics.AddError("Cannot import the "+r.spec.noun,
			fmt.Sprintf("%s is of type %s, which this resource does not support.", req.ID, unsupported))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(idName), req.ID)...)
	if r.spec.protected != "" {
		// Left null, it would show every import as a change as well.
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(protectionName), true)...)
	}
}

// objectValues reads a configuration, plan or state into its attributes.
func objectValues(ctx context.Context, get func(context.Context, any) diag.Diagnostics, diags *diag.Diagnostics) map[string]attr.Value {
	var o types.Object
	diags.Append(get(ctx, &o)...)
	return o.Attributes()
}
