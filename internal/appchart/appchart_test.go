package appchart_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/IanEff/cheap/internal/appchart"
	"github.com/IanEff/cheap/internal/appchart/appcharttest"
)

const hello = `owners: ["rc:7776"]
containers:
  hello:
    image: docker.io/nginxinc/nginx-unprivileged:1.27-alpine
    ports: {http: 8080}
    access: rc_public_url
`

func kinds(t *testing.T, c *appchart.Chart, appYAML, release string) map[string]string {
	t.Helper()
	objs, err := c.Render([]byte(appYAML), release, "u-7776")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, o := range objs {
		got[o.GetKind()] = o.GetName()
	}
	return got
}

func TestRender_MakesEveryObjectTheChartDoes(t *testing.T) {
	t.Parallel()
	got := kinds(t, appcharttest.Chart(), hello, "hello-u-7776")
	for _, kind := range []string{"Deployment", "Service", "HTTPRoute", "ResourceQuota"} {
		if _, ok := got[kind]; !ok {
			t.Errorf("want a %s, got %v", kind, got)
		}
	}
}

func TestRender_RefusesWhatTheChartsSchemaRefuses(t *testing.T) {
	t.Parallel()
	latest := strings.Replace(hello, "1.27-alpine", "latest", 1)
	_, err := appcharttest.Chart().Render([]byte(latest), "hello-u-7776", "u-7776")
	if err == nil || !strings.Contains(err.Error(), "/containers/hello/image") {
		t.Errorf("want an error naming the image field, got %v", err)
	}
}

func TestRender_RefusesWhatTheChartsTemplatesFail(t *testing.T) {
	t.Parallel()
	_, err := appcharttest.Chart().Render([]byte(hello), "cheap", "app-cheap")
	if err == nil || !strings.Contains(err.Error(), "belongs to the platform") {
		t.Errorf("want the chart's own refusal, got %v", err)
	}
}

// fakeRepo is heap-k8s's chart directory at some version.
type fakeRepo struct {
	version string
	reads   int
}

func (r *fakeRepo) DirVersion(context.Context, string) (string, error) { return r.version, nil }

func (r *fakeRepo) Dir(context.Context, string) (string, map[string][]byte, error) {
	r.reads++
	files := map[string][]byte{}
	for name, data := range appcharttest.Files {
		files[name] = []byte(data)
	}
	return r.version, files, nil
}

func TestFromRepo_ReadsTheChartAgainOnlyWhenItsVersionChanges(t *testing.T) {
	t.Parallel()
	repo := &fakeRepo{version: "a"}
	src := &appchart.FromRepo{Repo: repo, Every: 0}
	for range 3 {
		if _, err := src.Chart(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if repo.reads != 1 {
		t.Errorf("want one read while the version stays put, got %d", repo.reads)
	}
	repo.version = "b"
	if _, err := src.Chart(t.Context()); err != nil {
		t.Fatal(err)
	}
	if repo.reads != 2 {
		t.Errorf("want a second read after the version changed, got %d", repo.reads)
	}
}

func TestFromRepo_DoesNotAskAgainWithinEvery(t *testing.T) {
	t.Parallel()
	repo := &fakeRepo{version: "a"}
	src := &appchart.FromRepo{Repo: repo, Every: time.Hour}
	_, _ = src.Chart(t.Context())
	repo.version = "b"
	_, _ = src.Chart(t.Context())
	if repo.reads != 1 {
		t.Errorf("want the cached chart within the hour, got %d reads", repo.reads)
	}
}

// TestFromDir_RendersHeapK8sOwnChart runs against a real
// charts/rc-app-template when CHEAP_CHART_DIR names one. heap-k8s is private,
// so CI has none and skips it.
func TestFromDir_RendersHeapK8sOwnChart(t *testing.T) {
	t.Parallel()
	dir := os.Getenv("CHEAP_CHART_DIR")
	if dir == "" {
		t.Skip("CHEAP_CHART_DIR isn't set")
	}
	c, err := appchart.FromDir(dir).Chart(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got := kinds(t, c, hello, "hello-u-7776")
	if got["Deployment"] != "hello" || got["HTTPRoute"] != "hello" || got["Service"] != "hello" {
		t.Errorf("want Deployment, Service and HTTPRoute hello, got %v", got)
	}
}
