#!/usr/bin/env bash
# SPDX-License-Identifier: MPL-2.0
# Regenerates internal/provider/testdata/<version>.json: what Google publishes
# about the resources this provider manages. The tests compare the provider's
# field tables with it, and the in-memory API checks requests against it.
#
#   scripts/update-api-schema.sh v26
#
# Sources: the discovery document of the API (names, types, enum values, which
# fields are immutable or read-only) and the query field reference (which fields
# can be selected). Requires curl, jq and awk.
set -euo pipefail

version="${1:?usage: $0 v26}"
resources=(campaign_budget campaign ad_group ad_group_ad ad_group_criterion campaign_criterion
  shared_set shared_criterion campaign_shared_set customer_negative_criterion label campaign_label
  ad_group_label asset campaign_asset ad_group_asset customer_asset conversion_action bidding_strategy customer)

cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

curl -fsSL "https://googleads.googleapis.com/\$discovery/rest?version=$version" -o "$tmp/discovery.json"
for r in "${resources[@]}"; do
  curl -fsSL "https://developers.google.com/google-ads/api/fields/$version/$r.md.txt" -o "$tmp/$r.md"
  # A section per field: "## campaign.name", then its description and capabilities.
  awk -v r="$r" '
    /^## / { field = (index($2, r ".") == 1) ? $2 : "" }
    field && /Selectable: True/ { print field; field = "" }
  ' "$tmp/$r.md" >> "$tmp/selectable"
done

jq -c -S --rawfile selectable "$tmp/selectable" --arg version "$version" \
  --arg prefix "GoogleAdsGoogleads$(tr v V <<<"$version")" --args '
  def short: ltrimstr($prefix) | sub("^(Resources|Common)__"; "");
  def camel: split("_") | map((.[:1] | ascii_upcase) + .[1:]) | join("");
  .schemas as $all
  | def refs: [.properties // {} | .. | objects | ."$ref"? // empty];
    def reach($todo; $seen):
      if ($todo | length) == 0 then $seen
      else ($seen + $todo | unique) as $next
        | reach(([$todo[] | $all[.] | refs[]] | unique) - $next; $next) end;
  {
    version: $version,
    revision: .revision,
    selectable: ($selectable | split("\n") | map(select(. != "")) | unique),
    schemas: (reach([$ARGS.positional[] | $prefix + "Resources__" + camel]; [])
      | map({key: short, value: ($all[.].properties // {} | map_values(
          (.description // "") as $d
          | {
              type: (if ."$ref" then null elif .format == "int64" then "int64" else .type end),
              ref: (if ."$ref" then ."$ref" | short else null end),
              items: (if .items then (.items | if ."$ref" then ."$ref" | short else .type end) else null end),
              enum: ((.enum // .items.enum // null) | if . then . - ["UNSPECIFIED", "UNKNOWN"] else null end),
              readOnly: .readOnly,
              immutable: (if $d | test("^(Required\\. )?Immutable\\.") then true else null end)
            } | with_entries(select(.value != null))))})
      | from_entries)
  }' "${resources[@]}" < "$tmp/discovery.json" > "internal/provider/testdata/$version.json"
wc -c "internal/provider/testdata/$version.json"
