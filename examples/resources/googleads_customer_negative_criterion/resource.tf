resource "googleads_customer_negative_criterion" "competitor" {
  placement = "competitor.example.com"
}

resource "googleads_customer_negative_criterion" "profanity" {
  content_label = "PROFANITY"
}
