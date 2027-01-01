resource "googleads_ad_group_label" "managed" {
  ad_group = googleads_ad_group.running.id
  label    = googleads_label.managed.id
}
