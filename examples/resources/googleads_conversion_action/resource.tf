resource "googleads_conversion_action" "purchase" {
  name          = "Purchase"
  type          = "WEBPAGE"
  category      = "PURCHASE"
  counting_type = "MANY_PER_CLICK"

  value_settings = {
    default_value         = 0
    default_currency_code = "TWD"
  }
}

output "purchase_tag" {
  value = one([for s in googleads_conversion_action.purchase.tag_snippets : s.event_snippet if s.type == "WEBPAGE" && s.page_format == "HTML"])
}
