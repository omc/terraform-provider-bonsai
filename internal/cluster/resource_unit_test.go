package cluster_test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// These tests run the provider in-process against fakeBonsaiAPI, so they
// need a Terraform CLI but no Bonsai credentials and no TF_ACC.

func clusterConfig(name, plan string) string {
	return fmt.Sprintf(`
resource "bonsai_cluster" "test" {
  name = %q

  plan = {
    slug = %q
  }

  space = {
    path = "omc/bonsai/us-east-1/common"
  }

  release = {
    slug = "opensearch-2.6.0-mt"
  }
}
`, name, plan)
}

func checkFakeClusterGone(api *fakeBonsaiAPI) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		for _, rs := range s.RootModule().Resources {
			if rs.Type != "bonsai_cluster" {
				continue
			}
			if _, ok := api.cluster(rs.Primary.ID); ok {
				return fmt.Errorf("cluster %s still exists after destroy", rs.Primary.ID)
			}
		}
		return nil
	}
}

// TestUnitClusterResource_Lifecycle covers create, read, update (name and
// plan) and delete of bonsai_cluster.
func TestUnitClusterResource_Lifecycle(t *testing.T) {
	api := newFakeBonsaiAPI(t)

	// Send provider logs to a file, so the test can confirm that tflog
	// output reaches the plugin-log sink.
	logPath := filepath.Join(t.TempDir(), "terraform.log")
	t.Setenv("TF_LOG", "DEBUG")
	t.Setenv("TF_LOG_PATH", logPath)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: api.providerFactories(),
		CheckDestroy:             checkFakeClusterGone(api),
		Steps: []resource.TestStep{
			// Create, then read back through refresh.
			{
				Config: clusterConfig("unit test", "sandbox"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("bonsai_cluster.test", "id", "unit-test-1234"),
					resource.TestCheckResourceAttr("bonsai_cluster.test", "slug", "unit-test-1234"),
					resource.TestCheckResourceAttr("bonsai_cluster.test", "name", "unit test"),
					resource.TestCheckResourceAttr("bonsai_cluster.test", "plan.slug", "sandbox"),
					resource.TestCheckResourceAttr("bonsai_cluster.test", "release.version", "2.6.0"),
					resource.TestCheckResourceAttr("bonsai_cluster.test", "space.region", "aws-us-east-1"),
					resource.TestCheckResourceAttr("bonsai_cluster.test", "state.state", "PROVISIONED"),
					resource.TestCheckResourceAttr("bonsai_cluster.test", "access.user", "fakeuser"),
					resource.TestCheckResourceAttr("bonsai_cluster.test", "access.password", "fakepass"),
					resource.TestCheckResourceAttr("bonsai_cluster.test", "access.url", "https://fakeuser:fakepass@unit-test-1234"),
				),
			},
			// Update name and plan in place.
			{
				Config: clusterConfig("unit test renamed", "standard-sm"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("bonsai_cluster.test", "id", "unit-test-1234"),
					resource.TestCheckResourceAttr("bonsai_cluster.test", "name", "unit test renamed"),
					resource.TestCheckResourceAttr("bonsai_cluster.test", "plan.slug", "standard-sm"),
					// Credentials only come back on create; update must keep them.
					resource.TestCheckResourceAttr("bonsai_cluster.test", "access.user", "fakeuser"),
					func(*terraform.State) error {
						if n := api.countRequests("PUT /clusters/unit-test-1234"); n != 1 {
							return fmt.Errorf("expected 1 update request, got %d", n)
						}
						return nil
					},
				),
			},
		},
	})

	if n := api.countRequests("DELETE /clusters/unit-test-1234"); n != 1 {
		t.Errorf("expected 1 destroy request, got %d", n)
	}

	logs, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("reading Terraform log: %s", err)
	}
	for _, want := range []string{"create request:", "set cluster state", "read state"} {
		if !strings.Contains(string(logs), want) {
			t.Errorf("provider debug log %q not found in %s", want, logPath)
		}
	}
}

// TestUnitClusterResource_CreateError checks that an API error during create
// surfaces as a Terraform diagnostic.
func TestUnitClusterResource_CreateError(t *testing.T) {
	api := newFakeBonsaiAPI(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: api.providerFactories(),
		Steps: []resource.TestStep{
			{
				Config:      clusterConfig("never created", "invalid-ref"),
				ExpectError: regexp.MustCompile(`Plan\s+'invalid-ref'\s+not\s+found`),
			},
		},
	})
}

// TestUnitClusterDataSources covers the bonsai_cluster and bonsai_clusters
// data sources.
func TestUnitClusterDataSources(t *testing.T) {
	api := newFakeBonsaiAPI(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: api.providerFactories(),
		CheckDestroy:             checkFakeClusterGone(api),
		Steps: []resource.TestStep{
			{
				Config: clusterConfig("data source", "sandbox"),
			},
			{
				Config: clusterConfig("data source", "sandbox") + `
data "bonsai_cluster" "by_slug" {
  slug = bonsai_cluster.test.id
}

data "bonsai_clusters" "all" {}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.bonsai_cluster.by_slug", "slug", "data-source-1234"),
					resource.TestCheckResourceAttr("data.bonsai_cluster.by_slug", "name", "data source"),
					resource.TestCheckResourceAttr("data.bonsai_cluster.by_slug", "plan.slug", "sandbox"),
					resource.TestCheckResourceAttr("data.bonsai_clusters.all", "clusters.#", "1"),
					resource.TestCheckResourceAttr("data.bonsai_clusters.all", "clusters.0.slug", "data-source-1234"),
				),
			},
		},
	})
}
