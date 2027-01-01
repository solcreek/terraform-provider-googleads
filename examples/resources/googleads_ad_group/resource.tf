resource "googleads_ad_group" "running" {
  campaign = googleads_campaign.shoes.id
  name     = "Running shoes"
}
