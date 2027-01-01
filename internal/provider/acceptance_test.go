// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"

	"github.com/solcreek/terraform-provider-googleads/internal/googleads"
)

// accCustomer returns a client for the account that the acceptance tests may
// change. They need an opt-in of their own besides TF_ACC, and refuse an account
// that is not a test account.
func accCustomer(t *testing.T) *googleads.Client {
	t.Helper()
	customer := os.Getenv("GOOGLE_ADS_ACC_CUSTOMER_ID")
	if os.Getenv("TF_ACC") != "1" || customer == "" {
		t.Skip("needs TF_ACC=1, GOOGLE_ADS_ACC_CUSTOMER_ID and credentials of a Google Ads test account")
	}
	t.Setenv("GOOGLE_ADS_CUSTOMER_ID", customer)
	c, err := googleads.New(t.Context(), googleads.Config{
		Auth: googleads.AuthConfig{
			CredentialsFile:           os.Getenv("GOOGLE_ADS_JSON_KEY_FILE_PATH"),
			ImpersonateServiceAccount: os.Getenv("GOOGLE_ADS_IMPERSONATE_SERVICE_ACCOUNT"),
			AccessToken:               os.Getenv("GOOGLE_ADS_ACCESS_TOKEN"),
			ClientID:                  os.Getenv("GOOGLE_ADS_CLIENT_ID"),
			ClientSecret:              os.Getenv("GOOGLE_ADS_CLIENT_SECRET"),
			RefreshToken:              os.Getenv("GOOGLE_ADS_REFRESH_TOKEN"),
		},
		CustomerID:      customer,
		LoginCustomerID: os.Getenv("GOOGLE_ADS_LOGIN_CUSTOMER_ID"),
		UserAgent:       "terraform-provider-googleads/test",
	})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := c.Search(t.Context(), customer, customerQuery)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Value("customer.test_account") != true {
		t.Fatal("GOOGLE_ADS_ACC_CUSTOMER_ID is not a test account; the tests create and remove campaigns, so they do not run there")
	}
	return c
}

func accName(t *testing.T) string {
	t.Helper()
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "tf-acc-" + hex.EncodeToString(b)
}

// TestAccQueries lets Google check the query that reads each resource. It
// changes nothing.
func TestAccQueries(t *testing.T) {
	c := accCustomer(t)
	for _, s := range specs() {
		t.Run(s.name, func(t *testing.T) {
			name := fmt.Sprintf("customers/%s/%s/1", c.CustomerID(), s.collection)
			if err := c.Validate(context.Background(), c.CustomerID(), googleads.SelectQuery(s.name, s.selects(), name)); err != nil {
				t.Error(err)
			}
		})
	}
}

// TestAccSearchCampaign builds a paused Search campaign with everything around
// it, changes it, imports it and removes it.
func TestAccSearchCampaign(t *testing.T) {
	accCustomer(t)
	name := accName(t)
	config := func(bidding, more, adStatus, headline string) string {
		return fmt.Sprintf(header+`
resource "googleads_campaign_budget" "t" {
  name          = %[1]q
  amount_micros = 10000000
}
resource "googleads_campaign" "t" {
  name                              = %[1]q
  status                            = "PAUSED"
  advertising_channel_type          = "SEARCH"
  campaign_budget                   = googleads_campaign_budget.t.id
  contains_eu_political_advertising = "DOES_NOT_CONTAIN_EU_POLITICAL_ADVERTISING"
  deletion_protection               = false
  %[2]s
  %[3]s
}
resource "googleads_campaign_criterion" "location" {
  campaign = googleads_campaign.t.id
  location = "geoTargetConstants/2158"
}
resource "googleads_campaign_criterion" "language" {
  campaign = googleads_campaign.t.id
  language = "languageConstants/1018"
}
resource "googleads_campaign_criterion" "negative" {
  campaign = googleads_campaign.t.id
  negative = true
  keyword = {
    text       = "free"
    match_type = "BROAD"
  }
}
resource "googleads_ad_group" "t" {
  campaign            = googleads_campaign.t.id
  name                = %[1]q
  deletion_protection = false
}
resource "googleads_ad_group_criterion" "t" {
  ad_group = googleads_ad_group.t.id
  keyword = {
    text       = "Running Shoes"
    match_type = "PHRASE"
  }
}
resource "googleads_ad_group_ad" "t" {
  ad_group   = googleads_ad_group.t.id
  status     = %[4]q
  final_urls = ["https://example.com/running"]
  responsive_search_ad = {
    headlines    = [{ text = %[5]q, pinned_field = "HEADLINE_1" }, { text = "Free Returns" }, { text = "Find Your Size" }]
    descriptions = [{ text = "Light shoes for road and trail." }, { text = "Compare models and sizes with our guide." }]
  }
}
resource "googleads_label" "t" {
  name = %[1]q
}
resource "googleads_campaign_label" "t" {
  campaign = googleads_campaign.t.id
  label    = googleads_label.t.id
}
resource "googleads_ad_group_label" "t" {
  ad_group = googleads_ad_group.t.id
  label    = googleads_label.t.id
}
resource "googleads_shared_set" "t" {
  name = %[1]q
  type = "NEGATIVE_KEYWORDS"
}
resource "googleads_shared_criterion" "t" {
  shared_set = googleads_shared_set.t.id
  keyword = {
    text       = "jobs"
    match_type = "BROAD"
  }
}
resource "googleads_campaign_shared_set" "t" {
  campaign   = googleads_campaign.t.id
  shared_set = googleads_shared_set.t.id
}
resource "googleads_asset" "t" {
  final_urls = ["https://example.com/sizes"]
  sitelink = {
    link_text = "Size Guide"
  }
}
resource "googleads_campaign_asset" "t" {
  campaign   = googleads_campaign.t.id
  asset      = googleads_asset.t.id
  field_type = "SITELINK"
}
resource "googleads_ad_group_asset" "t" {
  ad_group   = googleads_ad_group.t.id
  asset      = googleads_asset.t.id
  field_type = "SITELINK"
}
`, name, bidding, more, adStatus, headline)
	}
	steps := []resource.TestStep{
		{Config: config("maximize_conversions = {}", "", "ENABLED", "Running Shoes")},
		{Config: config("maximize_conversions = { target_cpa_micros = 5000000 }", `end_date_time = "2037-12-31 23:59:59"`, "PAUSED", "Trail Shoes")},
		{Config: config("manual_cpc = {}", "", "PAUSED", "Trail Shoes")},
		{Config: config("target_spend = {}", "", "PAUSED", "Trail Shoes"),
			ConfigPlanChecks: resource.ConfigPlanChecks{PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
	}
	for _, address := range strings.Fields("campaign_budget.t campaign.t campaign_criterion.location campaign_criterion.negative ad_group.t ad_group_criterion.t " +
		"ad_group_ad.t label.t campaign_label.t ad_group_label.t shared_set.t shared_criterion.t campaign_shared_set.t asset.t campaign_asset.t ad_group_asset.t") {
		steps = append(steps, resource.TestStep{ResourceName: "googleads_" + address, ImportState: true, ImportStateVerify: true,
			ImportStateVerifyIgnore: []string{"deletion_protection"}})
	}
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: serve(googleads.New), Steps: steps})
}
