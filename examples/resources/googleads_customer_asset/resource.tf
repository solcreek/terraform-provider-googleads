resource "googleads_customer_asset" "free_returns" {
  asset      = googleads_asset.free_returns.id
  field_type = "CALLOUT"
}
