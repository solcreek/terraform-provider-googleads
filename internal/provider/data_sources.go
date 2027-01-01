// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func customerAttribute() schema.StringAttribute {
	return schema.StringAttribute{
		MarkdownDescription: "ID of the Google Ads account, ten digits without hyphens. Defaults to the `customer_id` of the provider.",
		Optional:            true,
		Computed:            true,
		Validators:          []validator.String{customerValidator()},
	}
}

// account returns the account to ask: the one configured, or that of the provider.
func (b *dataSourceBase) account(configured types.String, diags *diag.Diagnostics) types.String {
	if !configured.IsNull() {
		return configured
	}
	if b.client.CustomerID() == "" {
		diags.AddAttributeError(path.Root(customerName), "Missing customer ID", "Set `customer_id` here or in the provider configuration.")
	}
	return types.StringValue(b.client.CustomerID())
}

type searchDataSource struct{ dataSourceBase }

type searchModel struct {
	CustomerID  types.String `tfsdk:"customer_id"`
	Query       types.String `tfsdk:"query"`
	ResultsJSON types.String `tfsdk:"results_json"`
}

func (d *searchDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_search"
}

func (d *searchDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "The result of a query in the [Google Ads Query Language](https://developers.google.com/google-ads/api/docs/query/overview). " +
			"It reads anything in the account, and the constants that Google publishes, such as locations and languages.",
		Attributes: map[string]schema.Attribute{
			customerName: customerAttribute(),
			"query": schema.StringAttribute{
				MarkdownDescription: "The query. Objects that are removed are returned as well, unless it excludes them.",
				Required:            true,
				Validators:          []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"results_json": schema.StringAttribute{
				MarkdownDescription: "The rows, as a JSON array for `jsondecode`. Names are in lowerCamelCase, 64-bit integers are strings, and fields without a value are left out.",
				Computed:            true,
			},
		},
	}
}

func (d *searchDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m searchModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	m.CustomerID = d.account(m.CustomerID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	rows, err := d.client.Search(ctx, m.CustomerID.ValueString(), m.Query.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Cannot run the query", err.Error())
		return
	}
	body, err := json.Marshal(rows)
	if err != nil {
		resp.Diagnostics.AddError("Cannot encode the result", err.Error())
		return
	}
	m.ResultsJSON = types.StringValue(string(body))
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

type customerDataSource struct{ dataSourceBase }

type customerModel struct {
	ID                  types.String `tfsdk:"id"`
	CustomerID          types.String `tfsdk:"customer_id"`
	DescriptiveName     types.String `tfsdk:"descriptive_name"`
	CurrencyCode        types.String `tfsdk:"currency_code"`
	TimeZone            types.String `tfsdk:"time_zone"`
	Status              types.String `tfsdk:"status"`
	Manager             types.Bool   `tfsdk:"manager"`
	TestAccount         types.Bool   `tfsdk:"test_account"`
	AutoTaggingEnabled  types.Bool   `tfsdk:"auto_tagging_enabled"`
	TrackingURLTemplate types.String `tfsdk:"tracking_url_template"`
	FinalURLSuffix      types.String `tfsdk:"final_url_suffix"`
}

func (d *customerDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_customer"
}

func (d *customerDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	text := func(doc string) schema.StringAttribute {
		return schema.StringAttribute{MarkdownDescription: doc, Computed: true}
	}
	flag := func(doc string) schema.BoolAttribute {
		return schema.BoolAttribute{MarkdownDescription: doc, Computed: true}
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: "A Google Ads account.",
		Attributes: map[string]schema.Attribute{
			idName:                  text("Resource name, such as `customers/1234567890`."),
			customerName:            customerAttribute(),
			"descriptive_name":      text("Name."),
			"currency_code":         text("Currency of all amounts, such as `TWD`."),
			"time_zone":             text("Time zone, such as `Asia/Taipei`."),
			"status":                text("Status, such as `ENABLED`."),
			"manager":               flag("Whether it is a manager account, which holds other accounts and no campaigns."),
			"test_account":          flag("Whether it is a test account, whose ads never serve."),
			"auto_tagging_enabled":  flag("Whether Google adds the parameter `gclid` to landing page URLs."),
			"tracking_url_template": text("URL template for tracking."),
			"final_url_suffix":      text("Parameters to append to landing page URLs."),
		},
	}
}

const customerQuery = "SELECT customer.resource_name, customer.descriptive_name, customer.currency_code, customer.time_zone, customer.status, " +
	"customer.manager, customer.test_account, customer.auto_tagging_enabled, customer.tracking_url_template, customer.final_url_suffix FROM customer"

func (d *customerDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m customerModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	m.CustomerID = d.account(m.CustomerID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	rows, err := d.client.Search(ctx, m.CustomerID.ValueString(), customerQuery)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read the account", err.Error())
		return
	}
	if len(rows) != 1 {
		resp.Diagnostics.AddError("Cannot read the account", "Google Ads returned no account "+m.CustomerID.ValueString()+".")
		return
	}
	text := func(field string) types.String {
		if s := rows[0].Text("customer." + field); s != "" {
			return types.StringValue(s)
		}
		return types.StringNull()
	}
	flag := func(field string) types.Bool {
		b, _ := rows[0].Value("customer." + field).(bool)
		return types.BoolValue(b)
	}
	m.ID = text("resource_name")
	m.DescriptiveName = text("descriptive_name")
	m.CurrencyCode = text("currency_code")
	m.TimeZone = text("time_zone")
	m.Status = text("status")
	m.Manager = flag("manager")
	m.TestAccount = flag("test_account")
	m.AutoTaggingEnabled = flag("auto_tagging_enabled")
	m.TrackingURLTemplate = text("tracking_url_template")
	m.FinalURLSuffix = text("final_url_suffix")
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

type accessibleCustomersDataSource struct{ dataSourceBase }

type accessibleCustomersModel struct {
	CustomerIDs types.List `tfsdk:"customer_ids"`
}

func (d *accessibleCustomersDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_accessible_customers"
}

func (d *accessibleCustomersDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "The Google Ads accounts that the credentials have direct access to. Accounts below a manager account are not listed.",
		Attributes: map[string]schema.Attribute{
			"customer_ids": schema.ListAttribute{MarkdownDescription: "IDs, in ascending order.", ElementType: types.StringType, Computed: true},
		},
	}
}

func (d *accessibleCustomersDataSource) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	ids, err := d.client.AccessibleCustomers(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Cannot list the accounts", err.Error())
		return
	}
	slices.Sort(ids)
	list, diags := types.ListValueFrom(ctx, types.StringType, ids)
	resp.Diagnostics.Append(diags...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &accessibleCustomersModel{CustomerIDs: list})...)
}
