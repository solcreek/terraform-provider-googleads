resource "googleads_campaign_label" "managed" {
  campaign = googleads_campaign.shoes.id
  label    = googleads_label.managed.id
}
