resource "googleads_campaign_budget" "search" {
  name          = "Search"
  amount_micros = 300000000 # 300 a day, in the currency of the account
}
