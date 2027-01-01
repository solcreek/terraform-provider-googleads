resource "googleads_asset" "size_guide" {
  final_urls = ["https://example.com/sizes"]
  sitelink = {
    link_text    = "Size Guide"
    description1 = "Measure your foot at home"
    description2 = "And find the right pair"
  }
}

resource "googleads_asset" "free_returns" {
  callout = {
    callout_text = "Free Returns"
  }
}

resource "googleads_asset" "brands" {
  structured_snippet = {
    header = "Brands"
    values = ["Example One", "Example Two", "Example Three"]
  }
}
