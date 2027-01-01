resource "googleads_ad_group_criterion" "keyword" {
  for_each = {
    "running shoes"       = "PHRASE"
    "trail running shoes" = "EXACT"
  }

  ad_group = googleads_ad_group.running.id
  keyword = {
    text       = each.key
    match_type = each.value
  }
}

resource "googleads_ad_group_criterion" "not_second_hand" {
  ad_group = googleads_ad_group.running.id
  negative = true
  keyword = {
    text       = "second hand"
    match_type = "BROAD"
  }
}
