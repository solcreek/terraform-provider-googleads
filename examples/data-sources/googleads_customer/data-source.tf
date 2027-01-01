data "googleads_customer" "this" {}

output "currency" {
  value = data.googleads_customer.this.currency_code
}
