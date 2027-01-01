resource "googleads_ad_group_ad" "running" {
  ad_group   = googleads_ad_group.running.id
  final_urls = ["https://example.com/running"]

  responsive_search_ad = {
    headlines = [
      { text = "Running Shoes", pinned_field = "HEADLINE_1" },
      { text = "Free Returns for 30 Days" },
      { text = "Find Your Size Today" },
    ]
    descriptions = [
      { text = "Light shoes for road and trail. Order before noon, and we ship the same day." },
      { text = "Not sure which pair fits? Compare models and sizes with our guide." },
    ]
    path1 = "running"
  }
}
