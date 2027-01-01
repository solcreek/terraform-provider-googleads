// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"

	"github.com/solcreek/terraform-provider-googleads/internal/googleads"
)

// clientHolder receives the client in Configure.
type clientHolder struct{ client *googleads.Client }

func (h *clientHolder) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	h.set(req.ProviderData, &resp.Diagnostics)
}

func (h *clientHolder) set(data any, diags *diag.Diagnostics) {
	if data == nil {
		return // the provider is not configured yet
	}
	client, ok := data.(*googleads.Client)
	if !ok {
		diags.AddError("Unexpected provider data", fmt.Sprintf("Expected *googleads.Client, got %T. This is a bug in the provider.", data))
		return
	}
	h.client = client
}

type dataSourceBase struct{ clientHolder }

func (b *dataSourceBase) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	b.set(req.ProviderData, &resp.Diagnostics)
}

func customerValidator() validator.String {
	return stringvalidator.RegexMatches(customerPattern, "must be the ID of a Google Ads account: ten digits without hyphens")
}
