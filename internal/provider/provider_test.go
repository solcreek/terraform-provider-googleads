// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	framework "github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/solcreek/terraform-provider-googleads/internal/googleads"
)

// TestMain serves the in-process provider under the solcreek namespace, which
// the test configurations name in required_providers, so the same tests run
// under Terraform and OpenTofu (TF_ACC_TERRAFORM_PATH=$(command -v tofu)).
func TestMain(m *testing.M) {
	if os.Getenv("TF_ACC_PROVIDER_NAMESPACE") == "" {
		_ = os.Setenv("TF_ACC_PROVIDER_NAMESPACE", "solcreek")
	}
	if os.Getenv("TF_ACC_PROVIDER_HOST") == "" && filepath.Base(os.Getenv("TF_ACC_TERRAFORM_PATH")) == "tofu" {
		_ = os.Setenv("TF_ACC_PROVIDER_HOST", "registry.opentofu.org")
	}
	// The CLI would ask HashiCorp for news at every one of its many starts.
	_ = os.Setenv("CHECKPOINT_DISABLE", "1")
	// Credentials of the person running the tests must not reach them.
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "GOOGLE_ADS_") && os.Getenv("TF_ACC") == "" {
			_ = os.Unsetenv(name)
		}
	}
	os.Exit(m.Run())
}

const header = `
terraform {
  required_providers {
    googleads = {
      source = "solcreek/googleads"
    }
  }
}
`

const account = `
provider "googleads" {
  customer_id = "1234567890"
}
`

type factories = map[string]func() (tfprotov6.ProviderServer, error)

// factories serves the provider against the fake. Only tests can point it at
// another endpoint: the provider configuration has no argument for it.
func (f *fakeAds) factories() factories {
	return serve(func(ctx context.Context, cfg googleads.Config) (*googleads.Client, error) {
		return googleads.NewForTesting(ctx, cfg, f.URL)
	})
}

func serve(newClient func(context.Context, googleads.Config) (*googleads.Client, error)) factories {
	var p framework.Provider = &googleadsProvider{version: "test", newClient: newClient}
	return factories{"googleads": providerserver.NewProtocol6WithError(p)}
}

// run applies steps against the fake, and checks that they leave nothing behind
// but assets, which cannot be removed.
func (f *fakeAds) run(t *testing.T, steps ...resource.TestStep) {
	t.Helper()
	for i := range steps {
		if steps[i].Config != "" {
			if !strings.Contains(steps[i].Config, `provider "googleads"`) {
				steps[i].Config = account + steps[i].Config
			}
			steps[i].Config = header + steps[i].Config
		}
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: f.factories(),
		Steps:                    steps,
		CheckDestroy: func(*terraform.State) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			for name, o := range f.objects {
				if o["status"] != "REMOVED" && !strings.Contains(name, "/assets/") {
					t.Errorf("left behind: %s", name)
				}
			}
			return nil
		},
	})
}

func TestProviderConfiguration(t *testing.T) {
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(t.TempDir(), "missing.json"))
	notAKey := filepath.Join(t.TempDir(), "user.json")
	if err := os.WriteFile(notAKey, []byte(`{"type":"authorized_user"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ config, want string }{
		"no credentials":   {``, `(?i)application default credentials`},
		"two kinds":        {`access_token = "x"` + "\n" + `credentials_file = "x"`, `(?s)only\s+one|cannot\s+be\s+combined|one\s+of`},
		"half a client":    {`client_id = "x"`, `client_secret`},
		"not a key":        {`credentials_file = "` + notAKey + `"`, `service\s+account\s+key`},
		"customer":         {`customer_id = "123-456-7890"`, `ten\s+digits`},
		"login customer":   {`login_customer_id = "123"`, `ten\s+digits`},
		"unknown argument": {`developer_token = "x"`, `(?i)unsupported argument`},
	} {
		t.Run(name, func(t *testing.T) {
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: serve(googleads.New),
				Steps: []resource.TestStep{{
					Config:      header + "provider \"googleads\" {\n" + tc.config + "\n}\ndata \"googleads_accessible_customers\" \"all\" {}\n",
					ExpectError: regexp.MustCompile(tc.want),
				}},
			})
		})
	}
}

// TestProviderEnvironment checks which settings win.
func TestProviderEnvironment(t *testing.T) {
	t.Setenv("GOOGLE_ADS_CUSTOMER_ID", "1111111111")
	t.Setenv("GOOGLE_ADS_LOGIN_CUSTOMER_ID", "2222222222")
	t.Setenv("GOOGLE_ADS_JSON_KEY_FILE_PATH", "key.json")
	t.Setenv("GOOGLE_ADS_REFRESH_TOKEN", "from-env")
	f := newFakeAds(t)
	var got googleads.Config
	capture := serve(func(ctx context.Context, cfg googleads.Config) (*googleads.Client, error) {
		got = cfg
		return googleads.NewForTesting(ctx, cfg, f.URL)
	})
	use := func(arguments string) googleads.Config {
		resource.UnitTest(t, resource.TestCase{ProtoV6ProviderFactories: capture, Steps: []resource.TestStep{{
			Config: header + "provider \"googleads\" {\n" + arguments + "\n}\ndata \"googleads_accessible_customers\" \"all\" {}\n",
		}}})
		return got
	}
	// A token in the configuration is used alone, whatever the environment holds.
	if c := use(`access_token = "token"`); c.Auth != (googleads.AuthConfig{AccessToken: "token"}) || c.CustomerID != "1111111111" || c.LoginCustomerID != "2222222222" {
		t.Errorf("unexpected configuration: %+v", c)
	}
	// The secret half of an OAuth client can stay in the environment.
	c := use("client_id = \"id\"\nclient_secret = \"secret\"\ncustomer_id = \"3333333333\"")
	if c.Auth != (googleads.AuthConfig{ClientID: "id", ClientSecret: "secret", RefreshToken: "from-env"}) || c.CustomerID != "3333333333" {
		t.Errorf("unexpected configuration: %+v", c)
	}
}

func TestReadOnlyRefusesWrites(t *testing.T) {
	t.Parallel()
	f := newFakeAds(t)
	f.run(t, resource.TestStep{
		Config: `
provider "googleads" {
  customer_id = "1234567890"
  read_only   = true
}
data "googleads_accessible_customers" "all" {}
resource "googleads_label" "l" {
  name = "Brand"
}
`,
		ExpectError: regexp.MustCompile("read_only = true"),
	})
	if len(f.mutates) != 0 {
		t.Errorf("sent %v", f.mutates)
	}
}

func TestDataSources(t *testing.T) {
	t.Parallel()
	f := newFakeAds(t)
	f.run(t,
		resource.TestStep{
			Config: `
data "googleads_accessible_customers" "all" {}
data "googleads_customer" "this" {}
data "googleads_search" "time" {
  customer_id = "1234567890"
  query       = "SELECT customer.time_zone FROM customer"
}
output "zone" {
  value = jsondecode(data.googleads_search.time.results_json)[0].customer.timeZone
}
`,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("data.googleads_accessible_customers.all", "customer_ids.0", testCustomer),
				resource.TestCheckResourceAttr("data.googleads_accessible_customers.all", "customer_ids.#", "2"),
				resource.TestCheckResourceAttr("data.googleads_customer.this", "id", "customers/"+testCustomer),
				resource.TestCheckResourceAttr("data.googleads_customer.this", "customer_id", testCustomer),
				resource.TestCheckResourceAttr("data.googleads_customer.this", "currency_code", "TWD"),
				resource.TestCheckResourceAttr("data.googleads_customer.this", "manager", "false"),
				resource.TestCheckResourceAttr("data.googleads_customer.this", "test_account", "true"),
				resource.TestCheckNoResourceAttr("data.googleads_customer.this", "final_url_suffix"),
				resource.TestCheckOutput("zone", "Asia/Taipei"),
			),
		},
		resource.TestStep{
			Config:      `data "googleads_search" "bad" { query = "SELECT campaign.nope FROM campaign" }`,
			ExpectError: regexp.MustCompile(`(?s)Unrecognized\s+field.*queryError\.UNRECOGNIZED_FIELD`),
		},
		resource.TestStep{
			Config:      "provider \"googleads\" {}\ndata \"googleads_customer\" \"this\" {}",
			ExpectError: regexp.MustCompile(`Missing customer ID`),
		},
	)
}

// TestPermissionErrorIsReadable checks an error on its way to the user.
func TestPermissionErrorIsReadable(t *testing.T) {
	t.Parallel()
	f := newFakeAds(t)
	f.override = func(w http.ResponseWriter, _ string, _ jsonObject) bool {
		(&fakeError{status: 403, code: "authorizationError.USER_PERMISSION_DENIED", message: "User doesn't have permission to access customer."}).write(w)
		return true
	}
	f.run(t, resource.TestStep{
		Config:      `data "googleads_customer" "this" {}`,
		ExpectError: regexp.MustCompile(`(?s)HTTP 403.*doesn't\s+have\s+permission.*login_customer_id.*test-request`),
	})
}
