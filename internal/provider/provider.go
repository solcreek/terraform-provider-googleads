// SPDX-License-Identifier: MPL-2.0

// Package provider implements the Google Ads provider.
package provider

import (
	"context"
	"os"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/solcreek/terraform-provider-googleads/internal/googleads"
)

type googleadsProvider struct {
	version   string
	newClient func(context.Context, googleads.Config) (*googleads.Client, error)
}

// New returns the provider.
func New(version string) func() provider.Provider {
	return func() provider.Provider { return &googleadsProvider{version: version, newClient: googleads.New} }
}

type providerModel struct {
	CustomerID                types.String `tfsdk:"customer_id"`
	LoginCustomerID           types.String `tfsdk:"login_customer_id"`
	CredentialsFile           types.String `tfsdk:"credentials_file"`
	ImpersonateServiceAccount types.String `tfsdk:"impersonate_service_account"`
	AccessToken               types.String `tfsdk:"access_token"`
	ClientID                  types.String `tfsdk:"client_id"`
	ClientSecret              types.String `tfsdk:"client_secret"`
	RefreshToken              types.String `tfsdk:"refresh_token"`
	ReadOnly                  types.Bool   `tfsdk:"read_only"`
}

func (p *googleadsProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "googleads"
	resp.Version = p.version
}

func (p *googleadsProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	text := func(doc, env string, validators ...validator.String) schema.StringAttribute {
		return schema.StringAttribute{MarkdownDescription: doc + " Falls back to `" + env + "`.", Optional: true, Validators: validators}
	}
	secret := func(doc, env string) schema.StringAttribute {
		a := text(doc, env)
		a.Sensitive = true
		return a
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manage Google Ads campaigns, ads, keywords, budgets, conversions and assets.",
		Attributes: map[string]schema.Attribute{
			"customer_id": text("ID of the Google Ads account to manage, ten digits without hyphens. Resources can name another.",
				"GOOGLE_ADS_CUSTOMER_ID", customerValidator()),
			"login_customer_id": text("ID of the manager account through which the credentials have access to the account, ten digits without hyphens. "+
				"Not needed when they have direct access.", "GOOGLE_ADS_LOGIN_CUSTOMER_ID", customerValidator()),
			"credentials_file": text("Path of a service account key.", "GOOGLE_ADS_JSON_KEY_FILE_PATH"),
			"impersonate_service_account": text("Email address of a service account to act as, without a key. The Application Default Credentials need the role "+
				"Service Account Token Creator on it.", "GOOGLE_ADS_IMPERSONATE_SERVICE_ACCOUNT"),
			"access_token":  secret("OAuth access token with the scope `"+googleads.Scope+"`. It is not renewed.", "GOOGLE_ADS_ACCESS_TOKEN"),
			"client_id":     text("ID of an OAuth client, for use with `client_secret` and `refresh_token`.", "GOOGLE_ADS_CLIENT_ID"),
			"client_secret": secret("Secret of the OAuth client.", "GOOGLE_ADS_CLIENT_SECRET"),
			"refresh_token": secret("OAuth refresh token of a user who has access to the account.", "GOOGLE_ADS_REFRESH_TOKEN"),
			"read_only": schema.BoolAttribute{
				MarkdownDescription: "Refuse every change, for plans and drift checks. Google Ads has no read-only OAuth scope. Defaults to `false`.",
				Optional:            true,
			},
		},
	}
}

func (p *googleadsProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var m providerModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	setting := func(name string, v types.String, env string) string {
		if v.IsUnknown() {
			resp.Diagnostics.AddAttributeError(path.Root(name), "Unknown provider configuration",
				"The value of `"+name+"` is known only after apply, and the provider needs it before. Use a value that does not depend on a resource.")
		}
		if v.IsNull() {
			return os.Getenv(env)
		}
		return v.ValueString()
	}
	if m.ReadOnly.IsUnknown() {
		resp.Diagnostics.AddAttributeError(path.Root("read_only"), "Unknown provider configuration",
			"The value of `read_only` is known only after apply, and the provider needs it before.")
	}

	// Credentials in the configuration take the place of all of those in the
	// environment, so that a leftover variable does not conflict with them.
	auth := googleads.AuthConfig{
		CredentialsFile:           setting("credentials_file", m.CredentialsFile, ""),
		ImpersonateServiceAccount: setting("impersonate_service_account", m.ImpersonateServiceAccount, ""),
		AccessToken:               setting("access_token", m.AccessToken, ""),
		ClientID:                  setting("client_id", m.ClientID, ""),
		ClientSecret:              setting("client_secret", m.ClientSecret, ""),
		RefreshToken:              setting("refresh_token", m.RefreshToken, ""),
	}
	env := googleads.AuthConfig{
		CredentialsFile:           os.Getenv("GOOGLE_ADS_JSON_KEY_FILE_PATH"),
		ImpersonateServiceAccount: os.Getenv("GOOGLE_ADS_IMPERSONATE_SERVICE_ACCOUNT"),
		AccessToken:               os.Getenv("GOOGLE_ADS_ACCESS_TOKEN"),
		ClientID:                  os.Getenv("GOOGLE_ADS_CLIENT_ID"),
		ClientSecret:              os.Getenv("GOOGLE_ADS_CLIENT_SECRET"),
		RefreshToken:              os.Getenv("GOOGLE_ADS_REFRESH_TOKEN"),
	}
	if auth.CredentialsFile == "" && auth.ImpersonateServiceAccount == "" && auth.AccessToken == "" {
		if auth.ClientID == "" && auth.ClientSecret == "" && auth.RefreshToken == "" {
			auth = env
		} else {
			// The secrets of an OAuth client are often kept out of the configuration.
			auth.ClientID = firstOf(auth.ClientID, env.ClientID)
			auth.ClientSecret = firstOf(auth.ClientSecret, env.ClientSecret)
			auth.RefreshToken = firstOf(auth.RefreshToken, env.RefreshToken)
		}
	}
	cfg := googleads.Config{
		Auth:            auth,
		CustomerID:      setting("customer_id", m.CustomerID, "GOOGLE_ADS_CUSTOMER_ID"),
		LoginCustomerID: setting("login_customer_id", m.LoginCustomerID, "GOOGLE_ADS_LOGIN_CUSTOMER_ID"),
		ReadOnly:        m.ReadOnly.ValueBool(),
		UserAgent:       "terraform-provider-googleads/" + p.version,
	}
	// The validators of the schema do not see the environment.
	for name, id := range map[string]string{"customer_id": cfg.CustomerID, "login_customer_id": cfg.LoginCustomerID} {
		if id != "" && !customerPattern.MatchString(id) {
			resp.Diagnostics.AddAttributeError(path.Root(name), "Invalid customer ID",
				"Expected the ID of a Google Ads account, ten digits without hyphens, such as `1234567890`.")
		}
	}
	if resp.Diagnostics.HasError() {
		return
	}
	if err := cfg.Auth.Validate(); err != nil {
		resp.Diagnostics.AddError("Invalid credentials configuration", err.Error())
		return
	}
	client, err := p.newClient(ctx, cfg)
	if err != nil {
		resp.Diagnostics.AddError("Cannot configure the Google Ads client", err.Error())
		return
	}
	resp.ResourceData = client
	resp.DataSourceData = client
}

func firstOf(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (p *googleadsProvider) Resources(context.Context) []func() resource.Resource { return resources() }

func (p *googleadsProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		func() datasource.DataSource { return &searchDataSource{} },
		func() datasource.DataSource { return &customerDataSource{} },
		func() datasource.DataSource { return &accessibleCustomersDataSource{} },
	}
}
