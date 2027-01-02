# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- The Go package `googleads`, the client that the provider uses, can be
  imported by other programs. `AuthError` tells a failure to sign in from one
  of the network. Nothing changes for users of the provider.
- `Client.GenerateRecommendations` in that package: what Google suggests for a
  campaign before it exists.
- `Client.GenerateKeywordIdeas` and `Client.GenerateKeywordHistoricalMetrics` in
  that package: keywords and their search volumes. They need Basic access.
- `Client.MutateTogether` in that package: several changes in one request, all
  of them or none, or only a check by Google that they would work.

### Changed

- When a create is interrupted after it was sent, or Google's answer to it cannot be read,
  the error says that the object may exist and to look for it before applying again.
  It no longer says so when Google was never reached.
- The error for a method that Explorer access does not cover says so, and where to
  apply for Basic access.

## [0.1.0] - 2027-01-01

First release. **Nothing in it has been verified against a live Google Ads
account.** It follows the documentation of version v26 of the Google Ads API, and
its tests check every request against the schema that Google publishes. Try it on
a test account first.

### Added

- Provider configuration: Application Default Credentials, keyless service
  account impersonation, a service account key, an OAuth client with a refresh
  token, or an access token; `login_customer_id` for access through a manager
  account; and `read_only`, which refuses every change.
- Resources for campaigns (`googleads_campaign`, `googleads_campaign_budget`,
  `googleads_campaign_criterion`, `googleads_bidding_strategy`), ad groups
  (`googleads_ad_group`, `googleads_ad_group_ad`,
  `googleads_ad_group_criterion`), conversions (`googleads_conversion_action`),
  exclusions (`googleads_shared_set`, `googleads_shared_criterion`,
  `googleads_campaign_shared_set`, `googleads_customer_negative_criterion`),
  labels (`googleads_label`, `googleads_campaign_label`,
  `googleads_ad_group_label`) and assets (`googleads_asset`,
  `googleads_customer_asset`, `googleads_campaign_asset`,
  `googleads_ad_group_asset`).
- Data sources `googleads_search`, `googleads_customer` and
  `googleads_accessible_customers`.
