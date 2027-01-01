# The ID of a location, by name.
data "googleads_search" "taipei" {
  query = <<-EOT
    SELECT geo_target_constant.resource_name, geo_target_constant.canonical_name
    FROM geo_target_constant
    WHERE geo_target_constant.country_code = 'TW' AND geo_target_constant.name = 'Taipei City'
  EOT
}

output "taipei" {
  value = [for row in jsondecode(data.googleads_search.taipei.results_json) : row.geoTargetConstant.resourceName]
}

# Campaigns that are not managed here.
data "googleads_search" "campaigns" {
  query = "SELECT campaign.resource_name, campaign.name, campaign.status FROM campaign WHERE campaign.status != 'REMOVED'"
}
