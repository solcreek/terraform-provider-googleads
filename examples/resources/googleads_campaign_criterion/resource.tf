resource "googleads_campaign_criterion" "taiwan" {
  campaign = googleads_campaign.shoes.id
  location = "geoTargetConstants/2158"
}

resource "googleads_campaign_criterion" "traditional_chinese" {
  campaign = googleads_campaign.shoes.id
  language = "languageConstants/1018"
}

resource "googleads_campaign_criterion" "office" {
  campaign = googleads_campaign.shoes.id
  negative = true
  ip_block = "192.0.2.0/24"
}
