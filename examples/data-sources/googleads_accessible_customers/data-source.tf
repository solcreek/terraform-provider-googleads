data "googleads_accessible_customers" "all" {}

output "accounts" {
  value = data.googleads_accessible_customers.all.customer_ids
}
