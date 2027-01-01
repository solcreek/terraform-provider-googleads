// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/solcreek/terraform-provider-googleads/internal/googleads"
)

const budgetConfig = `
resource "googleads_campaign_budget" "b" {
  name          = "Daily"
  amount_micros = 5000000
}
`

func campaignConfig(arguments string) string {
	return budgetConfig + `
resource "googleads_campaign" "c" {
  name                              = "Search"
  status                            = "PAUSED"
  advertising_channel_type          = "SEARCH"
  campaign_budget                   = googleads_campaign_budget.b.id
  contains_eu_political_advertising = "DOES_NOT_CONTAIN_EU_POLITICAL_ADVERTISING"
  deletion_protection               = false
` + arguments + "\n}\n"
}

func adGroupConfig(arguments string) string {
	return campaignConfig("maximize_conversions = {}") + `
resource "googleads_ad_group" "g" {
  campaign            = googleads_campaign.c.id
  name                = "Shoes"
  deletion_protection = false
` + arguments + "\n}\n"
}

const assetConfig = `
resource "googleads_asset" "a" {
  sitelink = {
    link_text = "Sale"
  }
  final_urls = ["https://example.com/sale"]
}
`

const labelConfig = `
resource "googleads_label" "l" {
  name = "Brand"
}
`

const sharedSetConfig = `
resource "googleads_shared_set" "s" {
  name = "Negatives"
  type = "NEGATIVE_KEYWORDS"
}
`

// block returns a resource named "t" of a type.
func block(typ, arguments string) string {
	return fmt.Sprintf("resource \"googleads_%s\" \"t\" {\n%s\n}\n", typ, arguments)
}

// value asserts a field of the only object of a collection.
func (f *fakeAds) value(collection, path string, want any) resource.TestCheckFunc {
	return func(*terraform.State) error {
		got := googleads.Row(f.one(collection)).Value(path)
		if n, ok := got.(float64); ok && n == float64(int(n)) {
			got = int(n) // printed without an exponent
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			return fmt.Errorf("%s: %s is %v, expected %v", collection, path, got, want)
		}
		return nil
	}
}

// TestLifecycle creates, refreshes, imports, changes and destroys each resource.
// The testing framework checks after every apply that a second plan is empty.
func TestLifecycle(t *testing.T) {
	t.Parallel()
	rsa := func(headline, more string) string {
		return `
  ad_group   = googleads_ad_group.g.id
  final_urls = ["https://example.com/shoes"]
  responsive_search_ad = {
    headlines = [{ text = "` + headline + `", pinned_field = "HEADLINE_1" }, { text = "Two" }, { text = "Three" }]
    descriptions = [{ text = "First" }, { text = "Second" }]
    ` + more + `
  }`
	}
	type check struct {
		path string
		want any
	}
	for name, tc := range map[string]struct {
		spec          string // the resource, when the name of the case is another
		base          string
		first, second string
		checks        []check  // fields of the object after the second step
		update        []string // requests of the second step; nil when it replaces the object
	}{
		"campaign_budget": {
			first:  "name = \"B\"\namount_micros = 1000000",
			second: "name = \"B2\"\namount_micros = 2000000\ndelivery_method = \"ACCELERATED\"",
			checks: []check{{"name", "B2"}, {"amount_micros", "2000000"}, {"explicitly_shared", true}, {"period", "DAILY"}},
			update: []string{"update campaignBudgets name,amount_micros,delivery_method"},
		},
		"campaign_budget for one campaign": {
			spec:   "campaign_budget",
			first:  "amount_micros = 1000000\nexplicitly_shared = false",
			second: "amount_micros = 3000000\nexplicitly_shared = false",
			checks: []check{{"amount_micros", "3000000"}, {"explicitly_shared", false}},
			update: []string{"update campaignBudgets amount_micros"},
		},
		"campaign_budget for a period": {
			spec:   "campaign_budget",
			first:  "name = \"B\"\nperiod = \"CUSTOM_PERIOD\"\ntotal_amount_micros = 70000000",
			second: "name = \"B\"\nperiod = \"CUSTOM_PERIOD\"\ntotal_amount_micros = 80000000",
			checks: []check{{"total_amount_micros", "80000000"}, {"amount_micros", nil}},
			update: []string{"update campaignBudgets total_amount_micros"},
		},
		"ad_group": {
			base:   campaignConfig("manual_cpc = {}"),
			first:  "campaign = googleads_campaign.c.id\nname = \"G\"\ndeletion_protection = false\ntarget_roas = 2.5",
			second: "campaign = googleads_campaign.c.id\nname = \"G\"\ndeletion_protection = false\nstatus = \"PAUSED\"\ncpc_bid_micros = 250000\nfinal_url_suffix = \"a=b\"",
			checks: []check{{"status", "PAUSED"}, {"cpc_bid_micros", "250000"}, {"target_roas", nil}, {"type", "SEARCH_STANDARD"}, {"final_url_suffix", "a=b"}},
			update: []string{"update adGroups status,cpc_bid_micros,target_roas,final_url_suffix"},
		},
		"ad_group_ad": {
			base:   adGroupConfig(""),
			first:  rsa("One", `path1 = "sale"`),
			second: "status = \"PAUSED\"\n" + rsa("Uno", ""),
			checks: []check{{"status", "PAUSED"}, {"ad.responsive_search_ad.path1", nil}, {"ad.final_urls", "[https://example.com/shoes]"}},
			update: []string{"update ads responsive_search_ad.headlines,responsive_search_ad.path1", "update adGroupAds status"},
		},
		"ad_group_criterion": {
			base:   adGroupConfig(""),
			first:  "ad_group = googleads_ad_group.g.id\nkeyword = {\ntext = \"running shoes\"\nmatch_type = \"PHRASE\"\n}",
			second: "ad_group = googleads_ad_group.g.id\nkeyword = {\ntext = \"running shoes\"\nmatch_type = \"PHRASE\"\n}\nstatus = \"PAUSED\"\ncpc_bid_micros = 900000\nfinal_urls = [\"https://example.com/run\"]",
			checks: []check{{"status", "PAUSED"}, {"cpc_bid_micros", "900000"}, {"keyword.text", "running shoes"}, {"type", "KEYWORD"}},
			update: []string{"update adGroupCriteria status,cpc_bid_micros,final_urls"},
		},
		"ad_group_criterion of an audience": {
			spec:   "ad_group_criterion",
			base:   adGroupConfig(""),
			first:  "ad_group = googleads_ad_group.g.id\nage_range = \"AGE_RANGE_18_24\"\nnegative = true",
			second: "ad_group = googleads_ad_group.g.id\ngender = \"FEMALE\"\nbid_modifier = 1.5",
			checks: []check{{"gender.type", "FEMALE"}, {"age_range", nil}, {"negative", false}, {"bid_modifier", 1.5}},
		},
		"campaign_criterion": {
			base:   campaignConfig("maximize_conversions = {}"),
			first:  "campaign = googleads_campaign.c.id\nlocation = \"geoTargetConstants/2158\"",
			second: "campaign = googleads_campaign.c.id\nlocation = \"geoTargetConstants/2158\"\nbid_modifier = 1.2",
			checks: []check{{"location.geo_target_constant", "geoTargetConstants/2158"}, {"bid_modifier", 1.2}},
			update: []string{"update campaignCriteria bid_modifier"},
		},
		"campaign_criterion of a schedule": {
			spec:   "campaign_criterion",
			base:   campaignConfig("maximize_conversions = {}"),
			first:  "campaign = googleads_campaign.c.id\nad_schedule = {\nday_of_week = \"MONDAY\"\nstart_hour = 0\nstart_minute = \"ZERO\"\nend_hour = 24\nend_minute = \"ZERO\"\n}",
			second: "campaign = googleads_campaign.c.id\nad_schedule = {\nday_of_week = \"MONDAY\"\nstart_hour = 9\nstart_minute = \"THIRTY\"\nend_hour = 24\nend_minute = \"ZERO\"\n}",
			checks: []check{{"ad_schedule.start_hour", 9}, {"ad_schedule.start_minute", "THIRTY"}},
		},
		"campaign_criterion of an address": {
			spec:   "campaign_criterion",
			base:   campaignConfig("maximize_conversions = {}"),
			first:  "campaign = googleads_campaign.c.id\nnegative = true\nip_block = \"192.0.2.1\"",
			second: "campaign = googleads_campaign.c.id\nproximity = {\nlatitude_in_micro_degrees = 25033000\nlongitude_in_micro_degrees = 121565000\nradius = 2.5\nradius_units = \"KILOMETERS\"\n}",
			checks: []check{{"proximity.geo_point.latitude_in_micro_degrees", 25033000}, {"proximity.radius", 2.5}, {"negative", false}},
		},
		"campaign_criterion of a device": {
			spec:   "campaign_criterion",
			base:   campaignConfig("maximize_conversions = {}"),
			first:  "campaign = googleads_campaign.c.id\ndevice = \"MOBILE\"\nbid_modifier = 0",
			second: "campaign = googleads_campaign.c.id\ndevice = \"MOBILE\"\nbid_modifier = 0.5",
			checks: []check{{"device.type", "MOBILE"}, {"bid_modifier", 0.5}},
			update: []string{"update campaignCriteria bid_modifier"},
		},
		"bidding_strategy": {
			first:  "name = \"P\"\ntarget_cpa = {\ntarget_cpa_micros = 1000000\n}",
			second: "name = \"P\"\ntarget_cpa = {\ntarget_cpa_micros = 2000000\ncpc_bid_ceiling_micros = 500000\n}",
			checks: []check{{"target_cpa.target_cpa_micros", "2000000"}, {"target_cpa.cpc_bid_ceiling_micros", "500000"}},
			update: []string{"update biddingStrategies target_cpa.target_cpa_micros,target_cpa.cpc_bid_ceiling_micros"},
		},
		"conversion_action": {
			first:  "name = \"Purchase\"\ntype = \"WEBPAGE\"\ncategory = \"PURCHASE\"\ndeletion_protection = false",
			second: "name = \"Purchase\"\ntype = \"WEBPAGE\"\ncategory = \"PURCHASE\"\ndeletion_protection = false\nclick_through_lookback_window_days = 60\nvalue_settings = {\ndefault_value = 25\n}",
			checks: []check{{"click_through_lookback_window_days", "60"}, {"value_settings.default_value", 25}, {"value_settings.default_currency_code", "TWD"}, {"counting_type", "MANY_PER_CLICK"}},
			update: []string{"update conversionActions click_through_lookback_window_days,value_settings.default_value"},
		},
		"shared_set": {
			first:  "name = \"N\"\ntype = \"NEGATIVE_KEYWORDS\"",
			second: "name = \"N2\"\ntype = \"NEGATIVE_KEYWORDS\"",
			checks: []check{{"name", "N2"}},
			update: []string{"update sharedSets name"},
		},
		"shared_criterion": {
			base:   sharedSetConfig,
			first:  "shared_set = googleads_shared_set.s.id\nkeyword = {\ntext = \"free\"\nmatch_type = \"BROAD\"\n}",
			second: "shared_set = googleads_shared_set.s.id\nkeyword = {\ntext = \"free\"\nmatch_type = \"EXACT\"\n}",
			checks: []check{{"keyword.match_type", "EXACT"}},
		},
		"campaign_shared_set": {
			base:  campaignConfig("maximize_conversions = {}") + sharedSetConfig,
			first: "campaign = googleads_campaign.c.id\nshared_set = googleads_shared_set.s.id",
		},
		"customer_negative_criterion": {
			first:  `placement = "example.com"`,
			second: `content_label = "PROFANITY"`,
			checks: []check{{"content_label.type", "PROFANITY"}, {"placement", nil}},
		},
		"label": {
			first:  "name = \"L\"\ndescription = \"Old\"",
			second: "name = \"L\"\nbackground_color = \"#1a73e8\"",
			checks: []check{{"text_label.background_color", "#1a73e8"}, {"text_label.description", nil}},
			update: []string{"update labels text_label.description,text_label.background_color"},
		},
		"campaign_label": {
			base:  campaignConfig("maximize_conversions = {}") + labelConfig,
			first: "campaign = googleads_campaign.c.id\nlabel = googleads_label.l.id",
		},
		"ad_group_label": {
			base:  adGroupConfig("") + labelConfig,
			first: "ad_group = googleads_ad_group.g.id\nlabel = googleads_label.l.id",
		},
		"asset": {
			first:  "final_urls = [\"https://example.com/a\"]\nsitelink = {\nlink_text = \"Sale\"\ndescription1 = \"One\"\ndescription2 = \"Two\"\n}",
			second: "final_urls = [\"https://example.com/b\"]\nsitelink = {\nlink_text = \"Sale\"\nend_date = \"2027-12-31\"\n}",
			checks: []check{{"sitelink_asset.end_date", "2027-12-31"}, {"sitelink_asset.description1", nil}, {"final_urls", "[https://example.com/b]"}},
			update: []string{"update assets sitelink_asset.description1,sitelink_asset.description2,sitelink_asset.end_date,final_urls"},
		},
		"asset of snippets": {
			spec:   "asset",
			first:  "structured_snippet = {\nheader = \"Brands\"\nvalues = [\"A\", \"B\", \"C\"]\n}",
			second: "structured_snippet = {\nheader = \"Brands\"\nvalues = [\"A\", \"B\", \"D\"]\n}",
			checks: []check{{"structured_snippet_asset.values", "[A B D]"}},
			update: []string{"update assets structured_snippet_asset.values"},
		},
		"campaign_asset": {
			base:   campaignConfig("maximize_conversions = {}") + assetConfig,
			first:  "campaign = googleads_campaign.c.id\nasset = googleads_asset.a.id\nfield_type = \"SITELINK\"",
			second: "campaign = googleads_campaign.c.id\nasset = googleads_asset.a.id\nfield_type = \"SITELINK\"\nstatus = \"PAUSED\"",
			checks: []check{{"status", "PAUSED"}},
			update: []string{"update campaignAssets status"},
		},
		"ad_group_asset": {
			base:   adGroupConfig("") + assetConfig,
			first:  "ad_group = googleads_ad_group.g.id\nasset = googleads_asset.a.id\nfield_type = \"SITELINK\"",
			second: "ad_group = googleads_ad_group.g.id\nasset = googleads_asset.a.id\nfield_type = \"SITELINK\"\nstatus = \"PAUSED\"",
			checks: []check{{"status", "PAUSED"}},
			update: []string{"update adGroupAssets status"},
		},
		"customer_asset": {
			base:   assetConfig,
			first:  "asset = googleads_asset.a.id\nfield_type = \"SITELINK\"",
			second: "asset = googleads_asset.a.id\nfield_type = \"SITELINK\"\nstatus = \"PAUSED\"",
			checks: []check{{"status", "PAUSED"}},
			update: []string{"update customerAssets status"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if tc.spec == "" {
				tc.spec = name
			}
			f := newFakeAds(t)
			i := slices.IndexFunc(specs(), func(s *spec) bool { return s.name == tc.spec })
			collection := specs()[i].collection
			address := "googleads_" + tc.spec + ".t"
			verify := resource.TestStep{ResourceName: address, ImportState: true, ImportStateVerify: true, ImportStateVerifyIgnore: []string{"deletion_protection"}}
			steps := []resource.TestStep{{
				Config: tc.base + block(tc.spec, tc.first),
				Check:  resource.TestMatchResourceAttr(address, "id", namePattern(collection)),
			}, verify}
			if tc.second != "" {
				var checks []resource.TestCheckFunc
				for _, c := range tc.checks {
					checks = append(checks, f.value(collection, c.path, c.want))
				}
				action := plancheck.ResourceActionReplace
				if tc.update != nil {
					action = plancheck.ResourceActionUpdate
				}
				checks = append(checks, func(*terraform.State) error {
					if tc.update != nil && !slices.Equal(f.mutates, tc.update) {
						return fmt.Errorf("sent %q, expected %q", f.mutates, tc.update)
					}
					return nil
				})
				steps = append(steps, resource.TestStep{
					PreConfig:        f.reset,
					Config:           tc.base + block(tc.spec, tc.second),
					ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(address, action)}},
					Check:            resource.ComposeAggregateTestCheckFunc(checks...),
				}, verify)
			}
			f.run(t, steps...)
		})
	}
}

// TestCampaignSettings goes through the bidding strategies, whose update masks
// are the part of the API that is easiest to get wrong.
func TestCampaignSettings(t *testing.T) {
	t.Parallel()
	f := newFakeAds(t)
	portfolio := "resource \"googleads_bidding_strategy\" \"p\" {\n  name = \"P\"\n  target_spend = {}\n}\n"
	step := func(arguments, mask string, checks ...resource.TestCheckFunc) resource.TestStep {
		checks = append(checks, func(*terraform.State) error {
			if want := []string{"update campaigns " + mask}; mask != "" && !slices.Equal(f.mutates, want) {
				return fmt.Errorf("sent %q, expected %q", f.mutates, want)
			}
			return nil
		})
		return resource.TestStep{PreConfig: f.reset, Config: portfolio + campaignConfig(arguments), Check: resource.ComposeAggregateTestCheckFunc(checks...)}
	}
	verify := resource.TestStep{ResourceName: "googleads_campaign.c", ImportState: true, ImportStateVerify: true, ImportStateVerifyIgnore: []string{"deletion_protection"}}
	f.run(t,
		step("maximize_conversions = {}", "",
			f.value("campaigns", "bidding_strategy_type", "MAXIMIZE_CONVERSIONS"),
			resource.TestCheckResourceAttr("googleads_campaign.c", "network_settings.target_search_network", "true"),
			resource.TestCheckResourceAttr("googleads_campaign.c", "network_settings.target_content_network", "false"),
			resource.TestCheckResourceAttr("googleads_campaign.c", "enable_ai_max", "false"),
			resource.TestCheckResourceAttr("googleads_campaign.c", "start_date_time", "2027-01-01 00:00:00"),
			resource.TestCheckNoResourceAttr("googleads_campaign.c", "end_date_time")),
		verify,
		step("maximize_conversions = { target_cpa_micros = 1000000 }", "maximize_conversions.target_cpa_micros"),
		step("maximize_conversions = {}", "maximize_conversions.target_cpa_micros", f.value("campaigns", "maximize_conversions.target_cpa_micros", nil)),
		step("maximize_conversion_value = {}", "maximize_conversion_value.target_roas",
			f.value("campaigns", "bidding_strategy_type", "MAXIMIZE_CONVERSION_VALUE"), f.value("campaigns", "maximize_conversions", nil)),
		verify,
		step("manual_cpc = {}", "manual_cpc.enhanced_cpc_enabled", f.value("campaigns", "bidding_strategy_type", "MANUAL_CPC")),
		step("bidding_strategy = googleads_bidding_strategy.p.id", "bidding_strategy",
			f.value("campaigns", "bidding_strategy_type", "TARGET_SPEND"), f.value("campaigns", "manual_cpc", nil)),
		verify,
		step(`
target_impression_share = {
  location                 = "TOP_OF_PAGE"
  location_fraction_micros = 650000
  cpc_bid_ceiling_micros   = 2000000
}`, "target_impression_share.location,target_impression_share.location_fraction_micros,target_impression_share.cpc_bid_ceiling_micros",
			f.value("campaigns", "bidding_strategy", nil)),
		verify,
		step(`
target_spend     = {}
end_date_time    = "2027-12-31 23:59:59"
enable_ai_max    = true
network_settings = { target_search_network = false }
geo_target_type_setting = { positive_geo_target_type = "PRESENCE" }
tracking_url_template = "https://tracker.example.com/?url={lpurl}"
`, "end_date_time,network_settings.target_search_network,geo_target_type_setting.positive_geo_target_type,ai_max_setting.enable_ai_max,tracking_url_template,target_spend.cpc_bid_ceiling_micros",
			f.value("campaigns", "network_settings.target_google_search", true),
			f.value("campaigns", "network_settings.target_search_network", false),
			f.value("campaigns", "geo_target_type_setting.negative_geo_target_type", "PRESENCE")),
		verify,
		// What is no longer configured is cleared, or stays as it is where Google chooses.
		step("target_spend = {}", "end_date_time,tracking_url_template",
			f.value("campaigns", "end_date_time", nil), f.value("campaigns", "network_settings.target_search_network", false)),
	)
}

func TestDeletionProtection(t *testing.T) {
	t.Parallel()
	f := newFakeAds(t)
	protected := strings.Replace(campaignConfig("maximize_conversions = {}"), "deletion_protection               = false", "", 1) + `
resource "googleads_ad_group" "g" {
  campaign            = googleads_campaign.c.id
  name                = "Shoes"
  deletion_protection = false
}`
	untouched := func(*terraform.State) error {
		if len(f.mutates) != 0 {
			return fmt.Errorf("sent %v", f.mutates)
		}
		return nil
	}
	f.run(t,
		resource.TestStep{Config: protected, Check: resource.TestCheckResourceAttr("googleads_campaign.c", "deletion_protection", "true")},
		resource.TestStep{PreConfig: f.reset, Config: protected, Destroy: true, ExpectError: regexp.MustCompile(`(?s)"Search".*deletion_protection = true`)},
		resource.TestStep{Config: protected, Check: untouched}, // not even the ad group
		resource.TestStep{
			Config:      strings.Replace(protected, `"SEARCH"`, `"DISPLAY"`, 1),
			ExpectError: regexp.MustCompile("(?s)would be\\s+replaced.*`advertising_channel_type`"),
		},
		resource.TestStep{Config: budgetConfig, ExpectError: regexp.MustCompile(`Deletion protection is enabled`)},
		resource.TestStep{Config: protected, Check: untouched},
		// Turning it off changes nothing in Google Ads.
		resource.TestStep{Config: adGroupConfig(""), Check: untouched},
	)
}

// TestGone covers objects that somebody else removed.
func TestGone(t *testing.T) {
	t.Parallel()
	f := newFakeAds(t)
	config := adGroupConfig("") + block("ad_group_criterion", "ad_group = googleads_ad_group.g.id\nkeyword = {\ntext = \"shoes\"\nmatch_type = \"EXACT\"\n}")
	actions := func(c, g, k plancheck.ResourceActionType) resource.ConfigPlanChecks {
		return resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
			plancheck.ExpectResourceAction("googleads_campaign.c", c),
			plancheck.ExpectResourceAction("googleads_ad_group.g", g),
			plancheck.ExpectResourceAction("googleads_ad_group_criterion.t", k),
		}}
	}
	remove := func(o jsonObject) { o["status"] = "REMOVED" }
	noop, create := plancheck.ResourceActionNoop, plancheck.ResourceActionCreate
	f.run(t,
		resource.TestStep{Config: config},
		resource.TestStep{PreConfig: f.change("adGroupCriteria", remove), Config: config, ConfigPlanChecks: actions(noop, noop, create)},
		// Google does not mark the ad group and the keyword of a removed campaign.
		resource.TestStep{PreConfig: f.change("campaigns", remove), Config: config, ConfigPlanChecks: actions(create, create, create)},
		resource.TestStep{PreConfig: func() {
			// The leftovers of the first campaign go before the check at the end.
			f.mu.Lock()
			defer f.mu.Unlock()
			for _, o := range f.objects {
				parent, _ := o["adGroup"].(string)
				campaign, _ := o["campaign"].(string)
				if parent != "" {
					campaign, _ = f.objects[parent]["campaign"].(string)
				}
				if campaign != "" && f.objects[campaign]["status"] == "REMOVED" {
					o["status"] = "REMOVED"
				}
			}
		}, Config: config, ConfigPlanChecks: actions(noop, noop, noop)},
	)
}

// TestDrift checks that a change made elsewhere is found and undone.
func TestDrift(t *testing.T) {
	t.Parallel()
	f := newFakeAds(t)
	keyword := "ad_group = googleads_ad_group.g.id\nkeyword = {\ntext = \"Running  Shoes\"\nmatch_type = \"EXACT\"\n}"
	config := adGroupConfig("") + block("ad_group_criterion", keyword)
	empty := resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}
	f.run(t,
		resource.TestStep{Config: config},
		// Another spelling of the same keyword is no change.
		resource.TestStep{PreConfig: f.change("adGroupCriteria", func(o jsonObject) { o["keyword"].(jsonObject)["text"] = "running shoes" }), Config: config, ConfigPlanChecks: empty},
		resource.TestStep{PreConfig: f.change("campaigns", func(o jsonObject) {
			o["status"], o["endDateTime"] = "ENABLED", "2030-01-01 23:59:59"
			o["maximizeConversions"] = jsonObject{"targetCpaMicros": "5"}
		}), Config: config, Check: resource.ComposeAggregateTestCheckFunc(
			f.value("campaigns", "status", "PAUSED"), f.value("campaigns", "end_date_time", nil), f.value("campaigns", "maximize_conversions.target_cpa_micros", nil))},
		// A campaign switched to a strategy that the provider does not know.
		resource.TestStep{PreConfig: f.change("campaigns", func(o jsonObject) {
			delete(o, "maximizeConversions")
			o["biddingStrategyType"] = "MANUAL_CPM"
		}), Config: config, Check: f.value("campaigns", "bidding_strategy_type", "MAXIMIZE_CONVERSIONS")},
	)
}

// TestBudgetNameFollowsCampaign: a budget of its own takes the name of its campaign.
func TestBudgetNameFollowsCampaign(t *testing.T) {
	t.Parallel()
	f := newFakeAds(t)
	config := strings.Replace(campaignConfig("maximize_conversions = {}"), `name          = "Daily"`, "explicitly_shared = false", 1)
	f.run(t,
		resource.TestStep{Config: config},
		resource.TestStep{
			Config:           config,
			ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}},
			Check:            resource.TestCheckResourceAttr("googleads_campaign_budget.b", "name", "Search"),
		})
}

// TestAssets covers what is special about assets: they cannot be removed, and
// keep their type.
func TestAssets(t *testing.T) {
	t.Parallel()
	f := newFakeAds(t)
	f.run(t,
		resource.TestStep{Config: assetConfig},
		resource.TestStep{
			Config:           strings.Replace(strings.Replace(assetConfig, `link_text = "Sale"`, `callout_text = "Sale"`, 1), "sitelink", "callout", 1),
			ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction("googleads_asset.a", plancheck.ResourceActionReplace)}},
		},
	)
	if len(f.objects) != 2 || slices.ContainsFunc(f.mutates, func(m string) bool { return strings.HasPrefix(m, "remove") }) {
		t.Errorf("unexpected requests: %v", f.mutates)
	}
}

// TestCustomerOfResource checks which account an object belongs to.
func TestCustomerOfResource(t *testing.T) {
	t.Parallel()
	f := newFakeAds(t)
	other := "resource \"googleads_label\" \"l\" {\n  name = \"Brand\"\n  customer_id = \"9876543210\"\n}\n"
	f.run(t,
		resource.TestStep{Config: labelConfig, Check: resource.TestCheckResourceAttr("googleads_label.l", "customer_id", testCustomer)},
		resource.TestStep{
			Config:           other,
			ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction("googleads_label.l", plancheck.ResourceActionReplace)}},
			Check:            resource.TestMatchResourceAttr("googleads_label.l", "id", regexp.MustCompile("^customers/9876543210/labels/")),
		},
		resource.TestStep{Config: "provider \"googleads\" {}\n" + other, PlanOnly: true},
		resource.TestStep{Config: "provider \"googleads\" {}\n" + labelConfig + "resource \"googleads_label\" \"m\" {\n  name = \"X\"\n}", ExpectError: regexp.MustCompile(`Missing customer ID`)},
	)
}

func TestInvalidConfigurations(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ config, want string }{
		"no bidding strategy":    {campaignConfig(""), `Set exactly one of.*none is set`},
		"two bidding strategies": {campaignConfig("maximize_conversions = {}\nmanual_cpc = {}"), "`manual_cpc` and\\s+`maximize_conversions`\\s+are\\s+set"},
		"no status":              {strings.Replace(campaignConfig("manual_cpc = {}"), `status                            = "PAUSED"`, "", 1), `"status" is required`},
		"removed":                {strings.Replace(campaignConfig("manual_cpc = {}"), `"PAUSED"`, `"REMOVED"`, 1), `"ENABLED"\s+"PAUSED"`},
		"shared without a name":  {block("campaign_budget", "amount_micros = 1"), "needs a\\s+`name`"},
		"name without sharing":   {block("campaign_budget", "amount_micros = 1\nname = \"x\"\nexplicitly_shared = false"), "Remove\\s+`name`"},
		"two amounts":            {block("campaign_budget", "name = \"x\"\namount_micros = 1\ntotal_amount_micros = 1"), `daily budget needs`},
		"positive keyword":       {block("campaign_criterion", "campaign = \"customers/1234567890/campaigns/1\"\nkeyword = {\ntext = \"x\"\nmatch_type = \"EXACT\"\n}"), `negative = true`},
		"wrong reference":        {block("campaign_label", "campaign = \"customers/1234567890/labels/1\"\nlabel = \"customers/1234567890/labels/1\""), `must be a\s+resource name such as`},
		"too few headlines": {block("ad_group_ad", "ad_group = \"customers/1234567890/adGroups/1\"\nfinal_urls = [\"https://example.com\"]\nresponsive_search_ad = {\nheadlines = [{ text = \"a\" }]\ndescriptions = [{ text = \"a\" }, { text = \"b\" }]\n}"),
			`at least 3`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			newFakeAds(t).run(t, resource.TestStep{Config: tc.config, PlanOnly: true, ExpectError: regexp.MustCompile("(?s)" + tc.want)})
		})
	}
}

func TestImportErrors(t *testing.T) {
	t.Parallel()
	f := newFakeAds(t)
	prefix := "customers/" + testCustomer + "/"
	f.objects[prefix+"assets/7"] = jsonObject{"resourceName": prefix + "assets/7", "type": "IMAGE"}
	f.objects[prefix+"labels/8"] = jsonObject{"resourceName": prefix + "labels/8", "status": "REMOVED"}
	step := func(address, id, want string) resource.TestStep {
		return resource.TestStep{Config: assetConfig + labelConfig, ResourceName: address, ImportState: true, ImportStateId: id, ExpectError: regexp.MustCompile("(?s)" + want)}
	}
	f.run(t,
		step("googleads_label.l", "123", `Expected a\s+resource name`),
		step("googleads_label.l", prefix+"campaigns/8", `Expected a\s+resource name`),
		step("googleads_label.l", prefix+"labels/8", `has been\s+removed`),
		step("googleads_label.l", prefix+"labels/9", `does not\s+exist`),
		step("googleads_asset.a", prefix+"assets/7", `type IMAGE`),
	)
}

// TestReadBackFails: an object that was created stays in the state even when
// the values that Google chose cannot be read.
func TestReadBackFails(t *testing.T) {
	t.Parallel()
	f := newFakeAds(t)
	fail := false
	f.override = func(w http.ResponseWriter, path string, _ jsonObject) bool {
		if fail && strings.HasSuffix(path, ":search") {
			refuse("internalError.INTERNAL_ERROR", "", "An internal error has occurred.").write(w)
			return true
		}
		if strings.HasSuffix(path, "labels:mutate") {
			fail = true
		}
		return false
	}
	f.run(t,
		resource.TestStep{Config: labelConfig, ExpectError: regexp.MustCompile(`An internal error has occurred`)}, // from the refresh that follows
		resource.TestStep{
			PreConfig: func() {
				f.mu.Lock()
				defer f.mu.Unlock()
				f.override = nil
			},
			Config:           labelConfig,
			ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}},
			Check:            resource.TestCheckResourceAttr("googleads_label.l", "background_color", "#FFFFFF"),
		})
}

// TestRefreshSharesQueries: a refresh of many keywords must not use up the
// daily operations.
func TestRefreshSharesQueries(t *testing.T) {
	t.Parallel()
	f := newFakeAds(t)
	config := adGroupConfig("") + `
resource "googleads_ad_group_criterion" "k" {
  count    = 30
  ad_group = googleads_ad_group.g.id
  keyword = {
    text       = "shoes ${count.index}"
    match_type = "EXACT"
  }
}`
	f.run(t,
		resource.TestStep{Config: config},
		resource.TestStep{PreConfig: f.reset, Config: config, PlanOnly: true},
	)
	f.mu.Lock()
	defer f.mu.Unlock()
	keywords := 0
	for _, q := range f.queries {
		if strings.Contains(q, "FROM ad_group_criterion") {
			keywords++
		}
	}
	// The CLI works on ten objects at a time. Without sharing, each refresh
	// would send 30 queries.
	if refreshes := 3; keywords > refreshes*15 {
		t.Errorf("%d queries for 30 keywords", keywords)
	}
	t.Logf("%d queries for the keywords", keywords)
}
