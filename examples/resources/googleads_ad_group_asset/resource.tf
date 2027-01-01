resource "googleads_ad_group_asset" "brands" {
  ad_group   = googleads_ad_group.running.id
  asset      = googleads_asset.brands.id
  field_type = "STRUCTURED_SNIPPET"
}
