resource "googleads_label" "managed" {
  name             = "Managed by OpenTofu"
  description      = "Changes made in the Google Ads interface are undone."
  background_color = "#1A73E8"
}
