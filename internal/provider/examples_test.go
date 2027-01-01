// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
)

// TestExamples applies the examples of all resources together, and checks that
// every resource and data source has one.
func TestExamples(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("../../examples/resources/*/resource.tf")
	if err != nil {
		t.Fatal(err)
	}
	var config strings.Builder
	for _, name := range files {
		body, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		config.Write(body)
	}
	for _, s := range specs() {
		dir := "../../examples/resources/googleads_" + s.name
		if !strings.Contains(config.String(), `resource "googleads_`+s.name+`"`) {
			t.Errorf("%s has no example", s.name)
		}
		body, err := os.ReadFile(dir + "/import.sh")
		if err != nil {
			t.Error(err)
			continue
		}
		m := regexp.MustCompile(`tofu import '?googleads_` + s.name + `\.\S+ '(.+)'\n$`).FindStringSubmatch(string(body))
		if m == nil || !namePattern(s.collection).MatchString(m[1]) {
			t.Errorf("%s: unexpected import command: %s", s.name, body)
		}
	}
	for _, name := range []string{"accessible_customers", "customer", "search"} {
		if _, err := os.Stat("../../examples/data-sources/googleads_" + name + "/data-source.tf"); err != nil {
			t.Error(err)
		}
	}
	// The test has to be able to clean up.
	unprotected := regexp.MustCompile(`resource "googleads_(campaign|ad_group|conversion_action)" "\w+" \{`).
		ReplaceAllString(config.String(), "$0\n  deletion_protection = false")
	// The testing framework cannot read a state with the keys of a for_each, so
	// the last step removes everything before the framework looks at it.
	newFakeAds(t).run(t,
		resource.TestStep{Config: unprotected, ConfigStateChecks: []statecheck.StateCheck{
			statecheck.ExpectKnownOutputValue("purchase_tag", knownvalue.StringExact("<script>/* event */</script>")),
		}},
		resource.TestStep{Config: account},
	)
}
