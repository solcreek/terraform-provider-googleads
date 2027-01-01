resource "googleads_campaign_shared_set" "jobs" {
  campaign   = googleads_campaign.shoes.id
  shared_set = googleads_shared_set.jobs.id
}
