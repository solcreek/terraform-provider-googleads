resource "googleads_shared_criterion" "jobs" {
  for_each = toset(["jobs", "careers", "salary"])

  shared_set = googleads_shared_set.jobs.id
  keyword = {
    text       = each.key
    match_type = "BROAD"
  }
}
