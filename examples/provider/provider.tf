terraform {
  required_providers {
    googleads = {
      source = "registry.opentofu.org/solcreek/googleads"
    }
  }
}

provider "googleads" {
  customer_id                 = "1234567890"
  login_customer_id           = "9876543210" # the manager account, if access comes from one
  impersonate_service_account = "ads-iac@my-project.iam.gserviceaccount.com"
}
