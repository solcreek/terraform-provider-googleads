resource "googleads_campaign_asset" "size_guide" {
  campaign   = googleads_campaign.shoes.id
  asset      = googleads_asset.size_guide.id
  field_type = "SITELINK"
}
