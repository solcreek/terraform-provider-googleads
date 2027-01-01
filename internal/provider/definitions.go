// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/float64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// The field tables below follow version v26 of the API. Enum values are left out
// where this provider cannot use them; TestSpecsMatchTheAPI compares every field
// with what Google publishes.

const micros = " In micros of the account's currency: `1000000` is one unit."

func resources() []func() resource.Resource {
	var out []func() resource.Resource
	for _, s := range specs() {
		out = append(out, func() resource.Resource { return &apiResource{spec: s} })
	}
	return out
}

func specs() []*spec {
	return []*spec{
		campaignBudget(), campaign(), adGroup(), adGroupAd(), adGroupCriterion(), campaignCriterion(),
		biddingStrategy(), conversionAction(),
		sharedSet(), sharedCriterion(), campaignSharedSet(), customerNegativeCriterion(),
		label(), link("campaign_label", "campaign", "label"), link("ad_group_label", "ad_group", "label"),
		asset(), assetLink("customer"), assetLink("campaign"), assetLink("ad_group"),
	}
}

// reference is an attribute with the resource name of another object.
func reference(name, collection, noun string) field {
	return field{
		name: name,
		doc:  fmt.Sprintf("Resource name of the %s: the `id` of its resource, such as `customers/1234567890/%s/111`.", noun, collection),
		strings: []validator.String{stringvalidator.RegexMatches(namePattern(collection),
			fmt.Sprintf("must be a resource name such as `customers/1234567890/%s/111`", collection))},
	}
}

func required(f field) field  { f.required = true; return f }
func immutable(f field) field { f.immutable = true; return f }
func variant(f field) field   { f.variant = true; return f }

func status(doc string) field {
	return field{name: "status", doc: doc, values: []string{"ENABLED", "PAUSED"}, def: "ENABLED"}
}

func amount(name, doc string) field {
	return field{name: name, kind: integer, doc: doc + micros, ints: []validator.Int64{int64validator.AtLeast(1)}}
}

func targetROAS(doc string) field {
	return field{name: "target_roas", kind: float, doc: doc + " `3.5` is 350%.", floats: []validator.Float64{float64validator.Between(0.01, 1000)}}
}

func bidModifier(doc string, atLeast float64) field {
	return field{name: "bid_modifier", kind: float, computed: true, doc: doc, floats: []validator.Float64{float64validator.Between(atLeast, 10)}}
}

func matching(name, pattern, message string) []validator.String {
	return []validator.String{stringvalidator.RegexMatches(regexp.MustCompile(pattern), name+" "+message)}
}

var urls = []validator.List{listvalidator.SizeAtLeast(1)}

func tracking(prefix string) []field {
	return []field{
		{name: "tracking_url_template", api: prefix + "tracking_url_template", doc: "URL template for tracking, such as `https://tracker.example.com/?url={lpurl}`."},
		{name: "final_url_suffix", api: prefix + "final_url_suffix", doc: "Parameters to append to the landing page URL, such as `utm_source=google`."},
	}
}

// sameKeyword reports whether two spellings are one keyword: Google does not
// distinguish case, and ignores extra spaces.
func sameKeyword(a, b string) bool {
	return strings.EqualFold(strings.Join(strings.Fields(a), " "), strings.Join(strings.Fields(b), " "))
}

func keyword(doc string) field {
	return immutable(field{name: "keyword", kind: object, doc: doc, children: []field{
		{name: "text", required: true, same: sameKeyword, doc: "The keyword: at most 80 characters and 10 words.",
			strings: []validator.String{stringvalidator.UTF8LengthAtMost(80)}},
		{name: "match_type", required: true, doc: "How closely a search has to match.", values: []string{"EXACT", "PHRASE", "BROAD"}},
	}})
}

func placement(doc string) field {
	return immutable(field{name: "placement", api: "placement.url", doc: doc})
}

func campaignBudget() *spec {
	return &spec{
		name: "campaign_budget", collection: "campaignBudgets", noun: "campaign budget", hasStatus: true,
		doc: "A budget for one or more campaigns. Google Ads refuses to remove a budget that a campaign still uses.",
		fields: []field{
			{name: "name", computed: true, doc: "Name. Required for a shared budget. One that is not shared gets the name of its campaign.",
				strings: []validator.String{stringvalidator.LengthAtMost(255)}},
			amount("amount_micros", "Average amount to spend per day. Required with `period = \"DAILY\"`."),
			amount("total_amount_micros", "Amount to spend over the whole run of the campaign. Required with `period = \"CUSTOM_PERIOD\"`."),
			immutable(field{name: "period", def: "DAILY", values: []string{"DAILY", "CUSTOM_PERIOD"},
				doc: "What the amount is for: a day, or the time between the start and the end of the campaign."}),
			{name: "delivery_method", def: "STANDARD", values: []string{"STANDARD", "ACCELERATED"}, doc: "How fast the budget is spent."},
			immutable(field{name: "explicitly_shared", kind: boolean, def: true,
				doc: "Whether several campaigns can use the budget. Performance Max campaigns need `false`."}),
		},
		check: func(v map[string]attr.Value, diags *diag.Diagnostics) {
			if v["period"].IsUnknown() || v["explicitly_shared"].IsUnknown() {
				return
			}
			set := func(name string) bool { return !v[name].IsNull() }
			if v["period"].Equal(types.StringValue("CUSTOM_PERIOD")) {
				if !set("total_amount_micros") || set("amount_micros") {
					diags.AddError("Invalid combination of arguments", "A budget with `period = \"CUSTOM_PERIOD\"` needs `total_amount_micros`, and no `amount_micros`.")
				}
			} else if !set("amount_micros") || set("total_amount_micros") {
				diags.AddError("Invalid combination of arguments", "A daily budget needs `amount_micros`, and no `total_amount_micros`.")
			}
			if v["explicitly_shared"].Equal(types.BoolValue(false)) {
				if set("name") {
					diags.AddError("Invalid combination of arguments", "A budget with `explicitly_shared = false` takes the name of its campaign. Remove `name`.")
				}
			} else if !set("name") {
				diags.AddError("Missing name", "A shared budget needs a `name`.")
			}
		},
	}
}

func campaign() *spec {
	bids := "Set exactly one bidding strategy. "
	return &spec{
		name: "campaign", collection: "campaigns", noun: "campaign", hasStatus: true, typeField: "bidding_strategy_type",
		protected: "a removed campaign cannot be restored, and its learned bidding goes with it.",
		doc: "A campaign. The type and the bidding strategies cover Search and Display; other types can need settings that this resource does not have.\n\n" +
			"An `ENABLED` campaign with an eligible ad spends money, so `status` has no default.",
		fields: append(append([]field{
			{name: "name", required: true, doc: "Name, unique in the account."},
			{name: "status", required: true, values: []string{"ENABLED", "PAUSED"}, doc: "Whether the campaign serves ads."},
			immutable(field{name: "advertising_channel_type", required: true, doc: "Where the ads serve.",
				values: []string{"SEARCH", "DISPLAY", "SHOPPING", "HOTEL", "VIDEO", "MULTI_CHANNEL", "LOCAL", "SMART", "PERFORMANCE_MAX", "LOCAL_SERVICES", "TRAVEL", "DEMAND_GEN"}}),
			immutable(field{name: "advertising_channel_sub_type", doc: "Refinement of `advertising_channel_type`, such as `APP_CAMPAIGN`. Most campaigns have none.",
				values: []string{"SEARCH_MOBILE_APP", "DISPLAY_MOBILE_APP", "SEARCH_EXPRESS", "DISPLAY_EXPRESS", "SHOPPING_SMART_ADS", "DISPLAY_GMAIL_AD",
					"DISPLAY_SMART_CAMPAIGN", "VIDEO_ACTION", "VIDEO_NON_SKIPPABLE", "APP_CAMPAIGN", "APP_CAMPAIGN_FOR_ENGAGEMENT", "LOCAL_CAMPAIGN",
					"SHOPPING_COMPARISON_LISTING_ADS", "SMART_CAMPAIGN", "VIDEO_SEQUENCE", "APP_CAMPAIGN_FOR_PRE_REGISTRATION",
					"VIDEO_REACH_TARGET_FREQUENCY", "TRAVEL_ACTIVITIES", "YOUTUBE_AUDIO"}}),
			required(reference("campaign_budget", "campaignBudgets", "budget")),
			{name: "contains_eu_political_advertising", required: true, doc: "Your declaration whether the campaign contains political advertising aimed at the European Union.",
				values: []string{"CONTAINS_EU_POLITICAL_ADVERTISING", "DOES_NOT_CONTAIN_EU_POLITICAL_ADVERTISING"}},
			{name: "start_date_time", computed: true, strings: dateTime, doc: "When the campaign starts, as `yyyy-MM-dd 00:00:00` in the time zone of the account."},
			{name: "end_date_time", strings: dateTime, doc: "When the campaign ends, as `yyyy-MM-dd 23:59:59` in the time zone of the account. Without it, the campaign has no end."},
			{name: "network_settings", kind: object, computed: true, doc: "Networks the ads serve on.", children: []field{
				{name: "target_google_search", kind: boolean, computed: true, doc: "Google Search."},
				{name: "target_search_network", kind: boolean, computed: true, doc: "Search partners. Needs `target_google_search`."},
				{name: "target_content_network", kind: boolean, computed: true, doc: "The Google Display Network."},
			}},
			{name: "geo_target_type_setting", kind: object, computed: true, doc: "Who counts as being in a targeted or excluded location.", children: []field{
				{name: "positive_geo_target_type", computed: true, values: []string{"PRESENCE_OR_INTEREST", "SEARCH_INTEREST", "PRESENCE"},
					doc: "For targeted locations. `PRESENCE` reaches only people who are there, not those who are interested in it."},
				{name: "negative_geo_target_type", computed: true, values: []string{"PRESENCE_OR_INTEREST", "PRESENCE"}, doc: "For excluded locations."},
			}},
			{name: "enable_ai_max", api: "ai_max_setting.enable_ai_max", kind: boolean, computed: true, doc: "Whether AI Max is on, which widens the searches that the campaign matches."},
		}, tracking("")...),
			variant(func() field {
				f := reference("bidding_strategy", "biddingStrategies", "portfolio bidding strategy")
				f.doc = bids + f.doc
				return f
			}()),
			field{name: "manual_cpc", kind: object, variant: true, doc: "Bid by hand, with the bids of ad groups and keywords. `{}` is enough.", children: []field{
				{name: "enhanced_cpc_enabled", kind: boolean, def: false, doc: "Enhanced CPC. Google has deprecated it for Search and Display campaigns, where it has no effect."},
			}},
			field{name: "maximize_conversions", kind: object, variant: true, doc: "Get as many conversions as the budget allows.", children: []field{
				amount("target_cpa_micros", "Average cost per conversion to aim for."),
			}},
			field{name: "maximize_conversion_value", kind: object, variant: true, doc: "Get as much conversion value as the budget allows.", children: []field{
				targetROAS("Return on ad spend to aim for."),
			}},
			field{name: "target_spend", kind: object, variant: true, doc: "Maximize clicks within the budget.", children: []field{
				amount("cpc_bid_ceiling_micros", "Highest bid per click."),
			}},
			field{name: "target_cpa", kind: object, variant: true, doc: "Aim for a cost per conversion. Not for Search campaigns, " +
				"which use `maximize_conversions` with `target_cpa_micros`.", children: []field{
				required(amount("target_cpa_micros", "Average cost per conversion to aim for.")),
			}},
			field{name: "target_roas", kind: object, variant: true, doc: "Aim for a return on ad spend. Not for Search campaigns, " +
				"which use `maximize_conversion_value` with `target_roas`.", children: []field{
				required(targetROAS("Return on ad spend to aim for.")),
			}},
			impressionShare(),
		),
	}
}

var dateTime = matching("", `^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$`, "must have the form `2027-01-31 23:59:59`")

func impressionShare() field {
	return field{name: "target_impression_share", kind: object, variant: true, doc: "Aim for a share of the impressions.", children: []field{
		{name: "location", required: true, values: []string{"ANYWHERE_ON_PAGE", "TOP_OF_PAGE", "ABSOLUTE_TOP_OF_PAGE"}, doc: "Where on the results page."},
		{name: "location_fraction_micros", kind: integer, required: true, doc: "Share to aim for, in millionths: `650000` is 65%.",
			ints: []validator.Int64{int64validator.Between(1, 1000000)}},
		required(amount("cpc_bid_ceiling_micros", "Highest bid per click.")),
	}}
}

func adGroup() *spec {
	return &spec{
		name: "ad_group", collection: "adGroups", noun: "ad group", parent: "campaign", hasStatus: true, under: []string{"campaign"},
		protected: "its ads, its keywords and their history go with it.",
		doc:       "An ad group of a campaign.",
		fields: append([]field{
			immutable(required(reference("campaign", "campaigns", "campaign"))),
			{name: "name", required: true, doc: "Name, unique in the campaign.", strings: []validator.String{stringvalidator.UTF8LengthAtMost(255)}},
			status("Whether the ad group serves ads."),
			immutable(field{name: "type", computed: true, doc: "Type, such as `SEARCH_STANDARD` or `DISPLAY_STANDARD`. It has to suit the type of the campaign.",
				values: []string{"SEARCH_STANDARD", "DISPLAY_STANDARD", "SHOPPING_PRODUCT_ADS", "HOTEL_ADS", "SHOPPING_SMART_ADS", "VIDEO_BUMPER",
					"VIDEO_TRUE_VIEW_IN_STREAM", "VIDEO_TRUE_VIEW_IN_DISPLAY", "VIDEO_NON_SKIPPABLE_IN_STREAM", "SEARCH_DYNAMIC_ADS",
					"SHOPPING_COMPARISON_LISTING_ADS", "PROMOTED_HOTEL_ADS", "VIDEO_RESPONSIVE", "VIDEO_EFFICIENT_REACH", "SMART_CAMPAIGN_ADS",
					"TRAVEL_ADS", "YOUTUBE_AUDIO"}}),
			func() field {
				f := amount("cpc_bid_micros", "Highest bid per click, for campaigns with manual bidding.")
				f.computed = true
				return f
			}(),
			amount("target_cpa_micros", "Cost per conversion to aim for, in place of that of the campaign."),
			targetROAS("Return on ad spend to aim for, in place of that of the campaign."),
		}, tracking("")...),
	}
}

func adGroupAd() *spec {
	texts := func(name string, atLeast, atMost, length int, pins ...string) field {
		return field{name: name, kind: objectSet, required: true,
			doc:  fmt.Sprintf("%d to %d different texts of up to %d characters. Google combines them, so their order has no meaning.", atLeast, atMost, length),
			sets: []validator.Set{setvalidator.SizeBetween(atLeast, atMost)},
			children: []field{
				{name: "text", required: true, doc: "The text."},
				{name: "pinned_field", values: pins, doc: "Show the text only in this position."},
			}}
	}
	return &spec{
		name: "ad_group_ad", collection: "adGroupAds", noun: "ad", parent: "ad_group", hasStatus: true, under: []string{"ad_group", "campaign"},
		typeField: "ad.type", inner: "ad", innerCollection: "ads",
		doc: "A responsive search ad in an ad group. Changing its texts or URLs updates the ad in place, and Google reviews it again.",
		fields: append([]field{
			immutable(required(reference("ad_group", "adGroups", "ad group"))),
			status("Whether the ad serves."),
			{name: "final_urls", api: "ad.final_urls", kind: stringList, required: true, lists: urls, doc: "Landing page URLs."},
			{name: "responsive_search_ad", api: "ad.responsive_search_ad", kind: object, variant: true, doc: "Required, as the only kind of ad that this resource has. The texts of the ad.", children: []field{
				texts("headlines", 3, 15, 30, "HEADLINE_1", "HEADLINE_2", "HEADLINE_3"),
				texts("descriptions", 2, 4, 90, "DESCRIPTION_1", "DESCRIPTION_2"),
				{name: "path1", doc: "First part of the path shown after the domain, up to 15 characters."},
				{name: "path2", doc: "Second part of the path. Needs `path1`."},
			}},
		}, tracking("ad.")...),
	}
}

func adGroupCriterion() *spec {
	one := "Set exactly one criterion. "
	demographic := func(name, doc string, values ...string) field {
		return field{name: name, api: name + ".type", variant: true, immutable: true, doc: doc, values: values}
	}
	return &spec{
		name: "ad_group_criterion", collection: "adGroupCriteria", noun: "ad group criterion", parent: "ad_group", hasStatus: true,
		under: []string{"ad_group", "campaign"}, typeField: "type",
		doc: "A keyword, an audience or a demographic group that an ad group targets or excludes.",
		fields: append([]field{
			immutable(required(reference("ad_group", "adGroups", "ad group"))),
			immutable(field{name: "negative", kind: boolean, def: false, doc: "Exclude the criterion instead of targeting it."}),
			variant(keyword(one + "A keyword.")),
			variant(immutable(func() field {
				f := reference("user_list", "userLists", "user list")
				f.api = "user_list.user_list"
				return f
			}())),
			demographic("age_range", "Age.", "AGE_RANGE_18_24", "AGE_RANGE_25_34", "AGE_RANGE_35_44", "AGE_RANGE_45_54", "AGE_RANGE_55_64",
				"AGE_RANGE_65_UP", "AGE_RANGE_UNDETERMINED"),
			demographic("gender", "Gender.", "MALE", "FEMALE", "UNDETERMINED"),
			demographic("parental_status", "Parental status.", "PARENT", "NOT_A_PARENT", "UNDETERMINED"),
			demographic("income_range", "Household income, as a percentile: `INCOME_RANGE_90_UP` is the top 10%.", "INCOME_RANGE_0_50", "INCOME_RANGE_50_60",
				"INCOME_RANGE_60_70", "INCOME_RANGE_70_80", "INCOME_RANGE_80_90", "INCOME_RANGE_90_UP", "INCOME_RANGE_UNDETERMINED"),
			status("Whether the criterion is used."),
			amount("cpc_bid_micros", "Highest bid per click, in place of that of the ad group."),
			bidModifier("Factor for bids when the criterion matches, from `0.1` to `10`. Keywords have none.", 0.1),
			{name: "final_urls", kind: stringList, lists: urls, doc: "Landing page URLs, in place of those of the ad."},
		}, tracking("")...),
	}
}

func campaignCriterion() *spec {
	minute := func(name, doc string) field {
		return field{name: name, required: true, doc: doc, values: []string{"ZERO", "FIFTEEN", "THIRTY", "FORTY_FIVE"}}
	}
	hour := func(name, doc string, from, to int64) field {
		return field{name: name, kind: smallInt, required: true, doc: doc, ints: []validator.Int64{int64validator.Between(from, to)}}
	}
	constant := func(name, api, collection, doc string) field {
		return field{name: name, api: api, variant: true, immutable: true, doc: doc,
			strings: matching("", `^`+collection+`/[0-9]+$`, "must be a resource name such as `"+collection+"/1000`")}
	}
	return &spec{
		name: "campaign_criterion", collection: "campaignCriteria", noun: "campaign criterion", parent: "campaign", hasStatus: true,
		under: []string{"campaign"}, typeField: "type",
		doc: "A location, a language, a device, a time or an address that a campaign targets or excludes, or a negative keyword. " +
			"A campaign without a location serves everywhere.",
		fields: []field{
			immutable(required(reference("campaign", "campaigns", "campaign"))),
			immutable(field{name: "negative", kind: boolean, def: false, doc: "Exclude the criterion instead of targeting it. Required for `keyword` and `ip_block`."}),
			constant("location", "location.geo_target_constant", "geoTargetConstants",
				"Set exactly one criterion. A country, region or city, such as `geoTargetConstants/2158` for Taiwan. `googleads_search` finds the IDs."),
			constant("language", "language.language_constant", "languageConstants", "A language, such as `languageConstants/1018` for Traditional Chinese."),
			variant(keyword("A negative keyword.")),
			{name: "device", api: "device.type", variant: true, immutable: true, doc: "A kind of device, to adjust bids for with `bid_modifier`.",
				values: []string{"MOBILE", "TABLET", "DESKTOP", "CONNECTED_TV", "OTHER"}},
			{name: "ad_schedule", kind: object, variant: true, immutable: true, doc: "Hours of a day, in the time zone of the account.", children: []field{
				{name: "day_of_week", required: true, doc: "Day.", values: []string{"MONDAY", "TUESDAY", "WEDNESDAY", "THURSDAY", "FRIDAY", "SATURDAY", "SUNDAY"}},
				hour("start_hour", "Hour of the start, from 0 to 23.", 0, 23),
				minute("start_minute", "Minute of the start."),
				hour("end_hour", "Hour of the end, from 0 to 24.", 0, 24),
				minute("end_minute", "Minute of the end."),
			}},
			{name: "ip_block", api: "ip_block.ip_address", variant: true, immutable: true, same: sameAddress, doc: "An IP address or a CIDR block to exclude."},
			{name: "proximity", kind: object, variant: true, immutable: true, doc: "The surroundings of a point.", children: []field{
				{name: "latitude_in_micro_degrees", api: "geo_point.latitude_in_micro_degrees", kind: smallInt, required: true, doc: "Latitude in millionths of a degree.",
					ints: []validator.Int64{int64validator.Between(-90000000, 90000000)}},
				{name: "longitude_in_micro_degrees", api: "geo_point.longitude_in_micro_degrees", kind: smallInt, required: true, doc: "Longitude in millionths of a degree.",
					ints: []validator.Int64{int64validator.Between(-180000000, 180000000)}},
				{name: "radius", kind: float, required: true, doc: "Radius."},
				{name: "radius_units", required: true, doc: "Unit of `radius`.", values: []string{"KILOMETERS", "MILES"}},
			}},
			bidModifier("Factor for bids when the criterion matches, from `0.1` to `10`. `0` opts out of a device.", 0),
		},
		check: func(v map[string]attr.Value, diags *diag.Diagnostics) {
			if v["negative"].IsUnknown() || v["negative"].Equal(types.BoolValue(true)) {
				return
			}
			for _, name := range []string{"keyword", "ip_block"} {
				if !v[name].IsNull() && !v[name].IsUnknown() {
					diags.AddError("Invalid combination of arguments", "A campaign can only exclude a `"+name+"`. Set `negative = true`.")
				}
			}
		},
	}
}

// sameAddress reports whether two spellings are one address: a single address
// is also a block of one.
func sameAddress(a, b string) bool {
	bare := func(s string) string {
		return strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(s), "/32"), "/128")
	}
	return bare(a) == bare(b)
}

func biddingStrategy() *spec {
	limits := func(fields ...field) []field {
		return append(fields, amount("cpc_bid_ceiling_micros", "Highest bid per click."), amount("cpc_bid_floor_micros", "Lowest bid per click."))
	}
	return &spec{
		name: "bidding_strategy", collection: "biddingStrategies", noun: "bidding strategy", hasStatus: true, typeField: "type",
		doc: "A portfolio bidding strategy, which several campaigns can share. Google Ads refuses to remove one that a campaign still uses.",
		fields: []field{
			{name: "name", required: true, doc: "Name, unique in the account.", strings: []validator.String{stringvalidator.LengthAtMost(255)}},
			{name: "maximize_conversions", kind: object, variant: true, doc: "Set exactly one strategy. Get as many conversions as the budgets allow.",
				children: limits(amount("target_cpa_micros", "Average cost per conversion to aim for. Without it, Google ignores the limits of the bid on Search campaigns."))},
			{name: "maximize_conversion_value", kind: object, variant: true, doc: "Get as much conversion value as the budgets allow.",
				children: limits(targetROAS("Return on ad spend to aim for. Without it, Google ignores the limits of the bid on Search campaigns."))},
			{name: "target_cpa", kind: object, variant: true, doc: "Aim for a cost per conversion.",
				children: limits(required(amount("target_cpa_micros", "Average cost per conversion to aim for.")))},
			{name: "target_roas", kind: object, variant: true, doc: "Aim for a return on ad spend.",
				children: limits(required(targetROAS("Return on ad spend to aim for.")))},
			{name: "target_spend", kind: object, variant: true, doc: "Maximize clicks within the budgets.", children: []field{
				amount("cpc_bid_ceiling_micros", "Highest bid per click."),
			}},
			impressionShare(),
		},
	}
}

func conversionAction() *spec {
	days := func(name, doc string) field {
		return field{name: name, kind: integer, computed: true, doc: doc, ints: []validator.Int64{int64validator.AtLeast(1)}}
	}
	return &spec{
		name: "conversion_action", collection: "conversionActions", noun: "conversion action", hasStatus: true,
		protected: "bidding strategies learn from it, and its conversions stop being counted.",
		doc:       "A conversion action: something valuable that people do after an ad, such as a purchase or a sign-up.",
		fields: []field{
			{name: "name", required: true, doc: "Name, unique in the account."},
			immutable(field{name: "type", required: true, doc: "Where conversions come from, such as `WEBPAGE` for a tag on a website, `UPLOAD_CLICKS` for imported " +
				"clicks, `UPLOAD_CALLS`, `AD_CALL` or `WEBSITE_CALL`. The types that other products create can be imported but not created.",
				strings: matching("", `^[A-Z][A-Z0-9_]+$`, "must be a type such as `WEBPAGE`")}),
			{name: "category", required: true, doc: "What people do.",
				values: []string{"DEFAULT", "PAGE_VIEW", "PURCHASE", "SIGNUP", "DOWNLOAD", "ADD_TO_CART", "BEGIN_CHECKOUT", "SUBSCRIBE_PAID", "PHONE_CALL_LEAD",
					"IMPORTED_LEAD", "SUBMIT_LEAD_FORM", "BOOK_APPOINTMENT", "REQUEST_QUOTE", "GET_DIRECTIONS", "OUTBOUND_CLICK", "CONTACT", "ENGAGEMENT",
					"STORE_VISIT", "STORE_SALE", "QUALIFIED_LEAD", "CONVERTED_LEAD", "YOUTUBE_FOLLOW_ON_VIEWS", "MESSAGE_LEAD", "IN_APP_AD_REVENUE"}},
			{name: "status", def: "ENABLED", values: []string{"ENABLED", "HIDDEN"}, doc: "`HIDDEN` keeps counting conversions, but leaves them out of most reports."},
			{name: "counting_type", computed: true, values: []string{"ONE_PER_CLICK", "MANY_PER_CLICK"}, doc: "Whether several conversions after one click all count."},
			{name: "primary_for_goal", kind: boolean, computed: true, doc: "Whether campaigns can bid for it. Otherwise it is only observed."},
			days("click_through_lookback_window_days", "How many days after a click a conversion counts."),
			days("view_through_lookback_window_days", "How many days after an impression without a click a conversion counts."),
			{name: "phone_call_duration_seconds", kind: integer, computed: true, doc: "How long a call has to last to count, in seconds.",
				ints: []validator.Int64{int64validator.Between(1, 10000)}},
			{name: "attribution_model", api: "attribution_model_settings.attribution_model", computed: true, doc: "How credit is shared among the clicks before a conversion.",
				values: []string{"EXTERNAL", "GOOGLE_ADS_LAST_CLICK", "GOOGLE_SEARCH_ATTRIBUTION_FIRST_CLICK", "GOOGLE_SEARCH_ATTRIBUTION_LINEAR",
					"GOOGLE_SEARCH_ATTRIBUTION_TIME_DECAY", "GOOGLE_SEARCH_ATTRIBUTION_POSITION_BASED", "GOOGLE_SEARCH_ATTRIBUTION_DATA_DRIVEN"}},
			{name: "value_settings", kind: object, computed: true, doc: "What a conversion is worth.", children: []field{
				{name: "default_value", kind: float, computed: true, doc: "Value of a conversion that comes without one."},
				{name: "default_currency_code", computed: true, doc: "Currency of a conversion that comes without one, such as `TWD`."},
				{name: "always_use_default_value", kind: boolean, computed: true, doc: "Ignore the values that conversions come with."},
			}},
			{name: "tag_snippets", kind: objectList, readOnly: true, doc: "The tags to install on the website, for the types that have any.", children: []field{
				{name: "type", readOnly: true, doc: "What the tag tracks."},
				{name: "page_format", readOnly: true, doc: "`HTML` or `AMP`."},
				{name: "global_site_tag", readOnly: true, doc: "The Google tag, for every page."},
				{name: "event_snippet", readOnly: true, doc: "The snippet for the page or the event that is the conversion."},
			}},
		},
	}
}

func sharedSet() *spec {
	return &spec{
		name: "shared_set", collection: "sharedSets", noun: "shared set", hasStatus: true,
		doc: "A list that campaigns can share, such as one of negative keywords. Fill it with `googleads_shared_criterion`, and use it with " +
			"`googleads_campaign_shared_set` or `googleads_customer_negative_criterion`.",
		fields: []field{
			{name: "name", required: true, doc: "Name, unique among the sets of the same type.", strings: []validator.String{stringvalidator.LengthAtMost(255)}},
			immutable(field{name: "type", required: true, doc: "What the list holds. Campaigns use `NEGATIVE_KEYWORDS`; `ACCOUNT_LEVEL_NEGATIVE_KEYWORDS` is for the whole account.",
				values: []string{"NEGATIVE_KEYWORDS", "NEGATIVE_PLACEMENTS", "ACCOUNT_LEVEL_NEGATIVE_KEYWORDS"}}),
		},
	}
}

func sharedCriterion() *spec {
	return &spec{
		name: "shared_criterion", collection: "sharedCriteria", noun: "shared criterion", parent: "shared_set", under: []string{"shared_set"}, typeField: "type",
		doc: "An entry of a shared set.",
		fields: []field{
			immutable(required(reference("shared_set", "sharedSets", "shared set"))),
			variant(keyword("Set either this or `placement`. A keyword, for a list of negative keywords.")),
			variant(placement("URL of a website, for a list of negative placements.")),
		},
	}
}

func campaignSharedSet() *spec {
	s := link("campaign_shared_set", "campaign", "shared_set")
	s.hasStatus = true
	return s
}

func customerNegativeCriterion() *spec {
	return &spec{
		name: "customer_negative_criterion", collection: "customerNegativeCriteria", noun: "account exclusion", typeField: "type",
		doc: "Something that no campaign of the account serves on or for.",
		fields: []field{
			variant(immutable(func() field {
				f := reference("negative_keyword_list", "sharedSets", "shared set of type `ACCOUNT_LEVEL_NEGATIVE_KEYWORDS`")
				f.doc, f.api = "Set exactly one exclusion. "+f.doc, "negative_keyword_list.shared_set"
				return f
			}())),
			variant(placement("URL of a website.")),
			{name: "ip_block", api: "ip_block.ip_address", variant: true, immutable: true, same: sameAddress, doc: "An IP address or a CIDR block."},
			{name: "youtube_channel", api: "youtube_channel.channel_id", variant: true, immutable: true, doc: "ID of a YouTube channel."},
			{name: "mobile_application", api: "mobile_application.app_id", variant: true, immutable: true,
				doc: "An app, such as `1-476943146` in the App Store or `2-com.example.app` in Google Play."},
			{name: "content_label", api: "content_label.type", variant: true, immutable: true, doc: "A kind of content, such as `TRAGEDY` or `PROFANITY`.",
				strings: matching("", `^[A-Z][A-Z_]+$`, "must be a content label such as `PROFANITY`")},
		},
	}
}

func label() *spec {
	return &spec{
		name: "label", collection: "labels", noun: "label", hasStatus: true,
		doc: "A label. Attach it with `googleads_campaign_label` and `googleads_ad_group_label`.",
		fields: []field{
			{name: "name", required: true, doc: "Name, unique in the account.", strings: []validator.String{stringvalidator.UTF8LengthAtMost(80)}},
			{name: "description", api: "text_label.description", doc: "Description.", strings: []validator.String{stringvalidator.UTF8LengthAtMost(200)}},
			{name: "background_color", api: "text_label.background_color", computed: true, same: strings.EqualFold, doc: "Color, such as `#1a73e8`.",
				strings: matching("", `^#([a-fA-F0-9]{6}|[a-fA-F0-9]{3})$`, "must be a color such as `#1a73e8`")},
		},
	}
}

var targets = map[string]struct{ collection, noun string }{
	"campaign":   {"campaigns", "campaign"},
	"ad_group":   {"adGroups", "ad group"},
	"label":      {"labels", "label"},
	"shared_set": {"sharedSets", "shared set"},
	"asset":      {"assets", "asset"},
}

// link is a resource that only connects two others.
func link(name, from, to string) *spec {
	s := &spec{
		name: name, noun: strings.ReplaceAll(name, "_", " ") + " link", parent: from, under: []string{from, to},
		doc: fmt.Sprintf("Attaches a %s to one %s. Others that are attached stay.", targets[to].noun, targets[from].noun),
		fields: []field{
			immutable(required(reference(from, targets[from].collection, targets[from].noun))),
			immutable(required(reference(to, targets[to].collection, targets[to].noun))),
		},
	}
	if from == "ad_group" {
		s.under = append(s.under, "campaign")
	}
	s.collection = targets[from].collection[:len(targets[from].collection)-1] + strings.ToUpper(targets[to].collection[:1]) + targets[to].collection[1:]
	return s
}

func asset() *spec {
	dates := []field{
		{name: "start_date", strings: date, doc: "First day it can serve, as `yyyy-MM-dd`."},
		{name: "end_date", strings: date, doc: "Last day it serves, as `yyyy-MM-dd`."},
	}
	return &spec{
		name: "asset", collection: "assets", noun: "asset", typeField: "type", permanent: true, fixedType: true,
		doc: "A sitelink, callout, structured snippet or phone number to show with ads. It serves where it is linked, with " +
			"`googleads_customer_asset`, `googleads_campaign_asset` or `googleads_ad_group_asset`.\n\n" +
			"The Google Ads API cannot remove assets. Destroying this resource leaves the asset in the account, where it serves nowhere once the links are gone.",
		fields: append([]field{
			{name: "sitelink", api: "sitelink_asset", kind: object, variant: true, doc: "Set exactly one kind of asset. A link to a page of the website. Needs `final_urls`.",
				children: append([]field{
					{name: "link_text", required: true, doc: "Text of the link, up to 25 characters."},
					{name: "description1", doc: "First line of the description, up to 35 characters. Needs `description2`."},
					{name: "description2", doc: "Second line of the description, up to 35 characters. Needs `description1`."},
				}, dates...)},
			{name: "callout", api: "callout_asset", kind: object, variant: true, doc: "A short text, such as `Free shipping`.",
				children: append([]field{{name: "callout_text", required: true, doc: "The text, up to 25 characters."}}, dates...)},
			{name: "structured_snippet", api: "structured_snippet_asset", kind: object, variant: true, doc: "A list under a heading.", children: []field{
				{name: "header", required: true, doc: "One of [Google's headers](https://developers.google.com/google-ads/api/data/structured-snippet-headers), such as `Brands`."},
				{name: "values", kind: stringList, required: true, lists: []validator.List{listvalidator.SizeBetween(3, 10)}, doc: "3 to 10 values of up to 25 characters."},
			}},
			{name: "call", api: "call_asset", kind: object, variant: true, doc: "A phone number.", children: []field{
				{name: "country_code", required: true, same: strings.EqualFold, doc: "Country of the number, such as `TW`."},
				{name: "phone_number", required: true, doc: "The number."},
			}},
			{name: "final_urls", kind: stringList, lists: urls, doc: "Landing page URLs, for a sitelink."},
		}, tracking("")...),
	}
}

var date = matching("", `^\d{4}-\d{2}-\d{2}$`, "must have the form `2027-01-31`")

func assetLink(to string) *spec {
	s := &spec{
		name: to + "_asset", noun: "asset link", hasStatus: true, parent: to,
		collection: targets[to].collection,
		fields: []field{
			immutable(required(reference("asset", "assets", "asset"))),
			immutable(field{name: "field_type", required: true, doc: "What the asset is used as: `SITELINK`, `CALLOUT`, `STRUCTURED_SNIPPET`, `CALL`, or another type that suits it.",
				strings: matching("", `^[A-Z][A-Z_]+$`, "must be a field type such as `SITELINK`")}),
			status("Whether the asset serves here."),
		},
	}
	if to == "customer" {
		s.collection, s.parent = "customerAssets", "asset"
		s.doc = "Links an asset to the whole account: it can serve with every campaign."
		return s
	}
	s.under = []string{to}
	if to == "ad_group" {
		s.under = append(s.under, "campaign")
	}
	s.collection = s.collection[:len(s.collection)-1] + "Assets"
	s.doc = fmt.Sprintf("Links an asset to one %s.", targets[to].noun)
	s.fields = append([]field{immutable(required(reference(to, targets[to].collection, targets[to].noun)))}, s.fields...)
	return s
}
