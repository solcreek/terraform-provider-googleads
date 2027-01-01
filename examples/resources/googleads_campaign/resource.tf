resource "googleads_campaign" "shoes" {
  name                              = "Shoes"
  status                            = "PAUSED"
  advertising_channel_type          = "SEARCH"
  campaign_budget                   = googleads_campaign_budget.search.id
  contains_eu_political_advertising = "DOES_NOT_CONTAIN_EU_POLITICAL_ADVERTISING"

  maximize_conversions = {
    target_cpa_micros = 150000000
  }

  network_settings = {
    target_search_network  = false
    target_content_network = false
  }

  geo_target_type_setting = {
    positive_geo_target_type = "PRESENCE"
  }
}
