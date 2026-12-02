package cluster_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/omc/bonsai-api-go/v2/bonsai"
	"github.com/omc/terraform-provider-bonsai/internal/provider"
	"golang.org/x/time/rate"
)

// fakeBonsaiAPI is an in-memory stand-in for the Bonsai clusters API. It
// lets unit tests drive the provider through Terraform's full plan, apply,
// refresh and destroy cycle without real credentials.
type fakeBonsaiAPI struct {
	t      *testing.T
	server *httptest.Server

	mu       sync.Mutex
	clusters map[string]*bonsai.Cluster
	// requests records "METHOD /path" for each request, in order.
	requests []string
}

func newFakeBonsaiAPI(t *testing.T) *fakeBonsaiAPI {
	t.Helper()

	f := &fakeBonsaiAPI{t: t, clusters: map[string]*bonsai.Cluster{}}

	r := chi.NewRouter()
	r.Use(f.record)
	r.Get("/clusters", f.listClusters)
	r.Post("/clusters", f.createCluster)
	r.Get("/clusters/{slug}", f.getCluster)
	r.Put("/clusters/{slug}", f.updateCluster)
	r.Delete("/clusters/{slug}", f.destroyCluster)

	f.server = httptest.NewServer(r)
	t.Cleanup(f.server.Close)

	return f
}

// providerFactories returns provider factories whose Bonsai client talks to
// the fake API, with rate limits lifted so tests run quickly.
func (f *fakeBonsaiAPI) providerFactories() map[string]func() (tfprotov6.ProviderServer, error) {
	client := bonsai.NewClient(
		bonsai.WithEndpoint(f.server.URL),
		bonsai.WithCredentialPair(bonsai.CredentialPair{
			AccessKey:   bonsai.AccessKey("TerraformTestKey"),
			AccessToken: bonsai.AccessToken("TerraformTestToken"),
		}),
		bonsai.WithDefaultRateLimit(rate.NewLimiter(rate.Inf, 0)),
		bonsai.WithProvisionRateLimit(rate.NewLimiter(rate.Inf, 0)),
	)

	return map[string]func() (tfprotov6.ProviderServer, error){
		"bonsai": providerserver.NewProtocol6WithError(
			provider.New(
				provider.WithAPIClient(client),
				provider.WithVersion("0.1.0-test"),
			)(),
		),
	}
}

// cluster returns a copy of the stored cluster, if it exists.
func (f *fakeBonsaiAPI) cluster(slug string) (bonsai.Cluster, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	c, ok := f.clusters[slug]
	if !ok {
		return bonsai.Cluster{}, false
	}
	return *c, true
}

// countRequests counts recorded requests that start with prefix, such as
// "PUT /clusters/".
func (f *fakeBonsaiAPI) countRequests(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()

	n := 0
	for _, r := range f.requests {
		if strings.HasPrefix(r, prefix) {
			n++
		}
	}
	return n
}

func (f *fakeBonsaiAPI) record(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "TerraformTestKey" || pass != "TerraformTestToken" {
			f.writeJSON(w, http.StatusUnauthorized, map[string]any{"errors": []string{"unauthorized"}})
			return
		}

		f.mu.Lock()
		f.requests = append(f.requests, r.Method+" "+r.URL.Path)
		f.mu.Unlock()

		next.ServeHTTP(w, r)
	})
}

func (f *fakeBonsaiAPI) writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		f.t.Errorf("fake Bonsai API: encoding response: %s", err)
	}
}

func (f *fakeBonsaiAPI) notFound(w http.ResponseWriter, slug string) {
	f.writeJSON(w, http.StatusNotFound, map[string]any{
		"errors": []string{fmt.Sprintf("Cluster %s not found.", slug)},
		"status": http.StatusNotFound,
	})
}

func (f *fakeBonsaiAPI) listClusters(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	clusters := make([]bonsai.Cluster, 0, len(f.clusters))
	for _, c := range f.clusters {
		clusters = append(clusters, *c)
	}
	f.mu.Unlock()

	f.writeJSON(w, http.StatusOK, map[string]any{
		"clusters": clusters,
		"pagination": map[string]int{
			"page_number":   1,
			"page_size":     len(clusters),
			"total_records": len(clusters),
		},
	})
}

func (f *fakeBonsaiAPI) createCluster(w http.ResponseWriter, r *http.Request) {
	var opts bonsai.ClusterCreateOpts
	if err := json.NewDecoder(r.Body).Decode(&opts); err != nil {
		f.writeJSON(w, http.StatusBadRequest, map[string]any{"errors": []string{err.Error()}})
		return
	}

	if opts.Plan == "invalid-ref" {
		f.writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
			"errors": []string{"Plan 'invalid-ref' not found. Please use the /plans endpoint for a list of available plans."},
			"status": http.StatusUnprocessableEntity,
		})
		return
	}

	slug := strings.ReplaceAll(strings.ToLower(opts.Name), " ", "-") + "-1234"
	c := &bonsai.Cluster{
		Slug: slug,
		Name: opts.Name,
		URI:  f.server.URL + "/clusters/" + slug,
		Plan: bonsai.Plan{
			Slug: opts.Plan,
			URI:  f.server.URL + "/plans/" + opts.Plan,
		},
		Release: bonsai.Release{
			Slug:        opts.Release,
			ServiceType: "opensearch",
			PackageName: "opensearch",
			Version:     "2.6.0",
			URI:         f.server.URL + "/releases/" + opts.Release,
		},
		Space: bonsai.Space{
			Path:   opts.Space,
			Region: "aws-us-east-1",
			URI:    f.server.URL + "/spaces/" + opts.Space,
		},
		Stats: bonsai.ClusterStats{Docs: 0, ShardsUsed: 0, DataBytesUsed: 0},
		// The real API returns credentials only in the create response.
		Access: bonsai.ClusterAccess{Host: slug, Port: 443, Scheme: "https"},
		State:  bonsai.ClusterStateProvisioned,
	}

	f.mu.Lock()
	f.clusters[slug] = c
	f.mu.Unlock()

	f.writeJSON(w, http.StatusAccepted, bonsai.ClustersResultCreate{
		Message: "Your cluster is being provisioned.",
		Monitor: f.server.URL + "/clusters/" + slug,
		Access: bonsai.ClusterAccess{
			Host:     slug,
			Port:     443,
			Scheme:   "https",
			Username: "fakeuser",
			Password: "fakepass",
			URL:      "https://fakeuser:fakepass@" + slug,
		},
	})
}

func (f *fakeBonsaiAPI) getCluster(w http.ResponseWriter, r *http.Request) {
	slug := chi.URLParam(r, "slug")

	c, ok := f.cluster(slug)
	if !ok {
		f.notFound(w, slug)
		return
	}

	f.writeJSON(w, http.StatusOK, map[string]any{"cluster": c})
}

func (f *fakeBonsaiAPI) updateCluster(w http.ResponseWriter, r *http.Request) {
	slug := chi.URLParam(r, "slug")

	var opts bonsai.ClusterUpdateOpts
	if err := json.NewDecoder(r.Body).Decode(&opts); err != nil {
		f.writeJSON(w, http.StatusBadRequest, map[string]any{"errors": []string{err.Error()}})
		return
	}

	f.mu.Lock()
	c, ok := f.clusters[slug]
	if ok {
		c.Name = opts.Name
		if opts.Plan != "" {
			c.Plan.Slug = opts.Plan
			c.Plan.URI = f.server.URL + "/plans/" + opts.Plan
		}
	}
	f.mu.Unlock()

	if !ok {
		f.notFound(w, slug)
		return
	}

	f.writeJSON(w, http.StatusAccepted, bonsai.ClustersResultUpdate{
		Message: "Your cluster is being updated.",
		Monitor: f.server.URL + "/clusters/" + slug,
	})
}

func (f *fakeBonsaiAPI) destroyCluster(w http.ResponseWriter, r *http.Request) {
	slug := chi.URLParam(r, "slug")

	f.mu.Lock()
	_, ok := f.clusters[slug]
	delete(f.clusters, slug)
	f.mu.Unlock()

	if !ok {
		f.notFound(w, slug)
		return
	}

	f.writeJSON(w, http.StatusAccepted, bonsai.ClustersResultDestroy{
		Message: "Your cluster is being deprovisioned.",
		Monitor: f.server.URL + "/clusters/" + slug,
	})
}
