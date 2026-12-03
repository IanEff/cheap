package cheap_test

import (
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/IanEff/cheap/internal/cheap"
)

// env is a getenv backed by a map.
func env(vars map[string]string) func(string) string {
	return func(k string) string { return vars[k] }
}

var client = map[string]string{
	"CHEAP_OIDC_CLIENT_ID":     "svc_x",
	"CHEAP_OIDC_CLIENT_SECRET": "s3cret",
}

func TestConfigFromEnv_FillsInHeapsDefaultsWhenOnlyTheClientIsSet(t *testing.T) {
	t.Parallel()
	got, err := cheap.ConfigFromEnv(env(client))
	if err != nil {
		t.Fatal(err)
	}
	want := cheap.Config{
		Listen:       ":8090",
		Issuer:       "https://batchmate.id",
		ClientID:     "svc_x",
		ClientSecret: "s3cret",
		GitHubRepo:   "recursecenter/heap-k8s",
		GitHubAPI:    "https://api.github.com",
	}
	if got.URL.String() != "http://localhost:8090" {
		t.Errorf("want URL http://localhost:8090, got %s", got.URL)
	}
	got.URL = nil
	if diff := cmp.Diff(want, got); diff != "" {
		t.Error(diff)
	}
}

func TestConfigFromEnv_RefusesAClientWithNoSecret(t *testing.T) {
	t.Parallel()
	_, err := cheap.ConfigFromEnv(env(map[string]string{"CHEAP_OIDC_CLIENT_ID": "svc_x"}))
	if err == nil || !strings.Contains(err.Error(), "CHEAP_OIDC_CLIENT_SECRET") {
		t.Fatalf("want an error naming CHEAP_OIDC_CLIENT_SECRET, got %v", err)
	}
}

func TestConfigFromEnv_RefusesAURLThatIsNotAbsolute(t *testing.T) {
	t.Parallel()
	vars := map[string]string{"CHEAP_URL": "cheap.k8s.cluster.recurse.com"}
	for k, v := range client {
		vars[k] = v
	}
	_, err := cheap.ConfigFromEnv(env(vars))
	if err == nil || !strings.Contains(err.Error(), "CHEAP_URL") {
		t.Fatalf("want an error naming CHEAP_URL, got %v", err)
	}
}
