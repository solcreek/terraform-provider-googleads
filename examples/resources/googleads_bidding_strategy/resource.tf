resource "googleads_bidding_strategy" "sales" {
  name = "Sales"
  target_roas = {
    target_roas            = 4
    cpc_bid_ceiling_micros = 50000000
  }
}
