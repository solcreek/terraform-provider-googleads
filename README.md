<a href="https://terraform.io">
    <img src=".github/tf.svg" alt="Terraform logo" title="Terraform" align="left" height="50" />
</a>
<a href="https://opentofu.org">
    <picture>
        <source media="(prefers-color-scheme: dark)" srcset=".github/opentofu-dark.svg" />
        <img src=".github/opentofu-light.svg" alt="OpenTofu logo" title="OpenTofu" align="left" height="50" />
    </picture>
</a>


# Terraform / OpenTofu Provider for Google Ads

A provider for Google Ads accounts: campaigns and their budgets, bidding and
targeting, ad groups, ads and keywords, lists of negative keywords, conversion
actions, labels, and assets such as sitelinks. It speaks version v26 of the
Google Ads API over REST, and needs no developer token: Google ended those on
2026-09-09.

> [!NOTE]
> This is an **unofficial, community-maintained** provider. It is **not**
> affiliated with, endorsed by, or supported by Google or HashiCorp.

> [!WARNING]
> **Early development. Nothing has been verified against a live account yet.** The
> provider follows Google's documentation, and its tests check every field against
> the API schema that Google publishes, but an in-memory API cannot show how the
> real one behaves. Try it on a
> [test account](https://developers.google.com/google-ads/api/docs/best-practices/test-accounts)
> first. A mistake in a live account can cost money.

## Usage

```hcl
terraform {
  required_providers {
    googleads = {
      source = "registry.opentofu.org/solcreek/googleads"
    }
  }
}

provider "googleads" {
  customer_id                 = "1234567890"
  impersonate_service_account = "ads-iac@my-project.iam.gserviceaccount.com"
}

resource "googleads_campaign_budget" "search" {
  name          = "Search"
  amount_micros = 300000000 # 300 a day, in the currency of the account
}

resource "googleads_campaign" "shoes" {
  name                              = "Shoes"
  status                            = "PAUSED"
  advertising_channel_type          = "SEARCH"
  campaign_budget                   = googleads_campaign_budget.search.id
  contains_eu_political_advertising = "DOES_NOT_CONTAIN_EU_POLITICAL_ADVERTISING"

  maximize_conversions = {}
}

resource "googleads_ad_group" "running" {
  campaign = googleads_campaign.shoes.id
  name     = "Running shoes"
}
```

Authentication, access levels and how each resource behaves: [docs/](docs/index.md).

### Detecting drift

With `read_only = true` the provider refuses every change, so a scheduled
`tofu plan -detailed-exitcode` can report what somebody changed in the Google
Ads interface without being able to change anything itself.

## Resources

| Resource | Manages |
|----------|---------|
| `googleads_campaign` | A campaign: type, bidding, networks, schedule |
| `googleads_campaign_budget` | A budget, for one campaign or shared |
| `googleads_campaign_criterion` | A location, language, device, time or address that a campaign targets or excludes, or a negative keyword |
| `googleads_ad_group` | An ad group |
| `googleads_ad_group_ad` | A responsive search ad |
| `googleads_ad_group_criterion` | A keyword, audience or demographic group of an ad group |
| `googleads_bidding_strategy` | A portfolio bidding strategy |
| `googleads_conversion_action` | A conversion action, with the tags to install |
| `googleads_shared_set`, `googleads_shared_criterion`, `googleads_campaign_shared_set` | A list of negative keywords or placements, its entries, and the campaigns that use it |
| `googleads_customer_negative_criterion` | Something the whole account excludes |
| `googleads_label`, `googleads_campaign_label`, `googleads_ad_group_label` | A label, and what it is attached to |
| `googleads_asset` | A sitelink, callout, structured snippet or phone number |
| `googleads_customer_asset`, `googleads_campaign_asset`, `googleads_ad_group_asset` | Where an asset serves |

| Data source | Reads |
|-------------|-------|
| `googleads_search` | Anything, with a query in the Google Ads Query Language |
| `googleads_customer` | The account: currency, time zone, whether it is a test account |
| `googleads_accessible_customers` | The accounts that the credentials have direct access to |

Not covered: asset groups of Performance Max campaigns, image and video assets,
Demand Gen ads, product groups, conversion goals, audiences, experiments,
billing, and the users of an account.

## Development

```sh
make build        # compile the provider
make test         # unit and lifecycle tests against the in-memory API (needs terraform on PATH)
make test-tofu    # the same lifecycle tests through OpenTofu
make generate     # regenerate docs/ from schema, examples/ and templates/
make schema       # refresh the published API schema that the tests check against
make lint         # golangci-lint
```

Acceptance tests (`make testacc`) change a real Google Ads account. They need
`GOOGLE_ADS_ACC_CUSTOMER_ID` and credentials in the `GOOGLE_ADS_*` variables,
refuse any account that is not a test account, and create and remove objects
named `tf-acc-*`. The assets they create stay, because the API cannot remove
assets.

## License

[MPL-2.0](LICENSE). See [NOTICE](NOTICE).
