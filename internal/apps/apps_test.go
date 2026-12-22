package apps_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/IanEff/cheap/internal/appchart/appcharttest"
	"github.com/IanEff/cheap/internal/apps"
	"github.com/IanEff/cheap/internal/kube"
	"github.com/IanEff/cheap/internal/kube/kubefake"
	"github.com/IanEff/cheap/internal/login"
)

var (
	ian   = login.User{RCID: "7776", Name: "Ian"}
	hello = apps.Request{Name: "hello", Image: "docker.io/nginxinc/nginx-unprivileged:1.27-alpine", Public: true}

	deployments = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	httproutes  = schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}
	quotas      = schema.GroupVersionResource{Version: "v1", Resource: "resourcequotas"}
)

func listKinds() map[schema.GroupVersionResource]string {
	kinds := map[schema.GroupVersionResource]string{quotas: "ResourceQuotaList"}
	for gvr, list := range apps.Resources {
		kinds[gvr] = list
	}
	return kinds
}

func launched(t *testing.T, objects ...runtime.Object) *kube.Client {
	t.Helper()
	c := kubefake.New(listKinds(), objects)
	if err := apps.Launch(t.Context(), c, appcharttest.Chart(), "u-7776", ian, hello); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestAppYAML_IsOneContainerOwnedByTheLauncher(t *testing.T) {
	t.Parallel()
	want := `# Launched from cHeap by rc:7776 (Ian) in u-7776.
# The other fields, and their defaults, are in heap-k8s's apps/_template/app.yaml.
owners:
  - "rc:7776"
containers:
  hello:
    image: "docker.io/nginxinc/nginx-unprivileged:1.27-alpine"
    ports:
      http: 8080
    access: rc_public_url
`
	if diff := cmp.Diff(want, string(apps.AppYAML(ian, "u-7776", hello))); diff != "" {
		t.Error(diff)
	}
}

func TestLaunch_CreatesTheChartsWorkloadsOwnedByTheAppsConfigMap(t *testing.T) {
	t.Parallel()
	c := launched(t)
	d, err := c.Dynamic.Resource(deployments).Namespace("u-7776").Get(t.Context(), "hello", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := d.GetLabels()["heap.recurse.com/app"]; got != "hello" {
		t.Errorf("want the Deployment labelled with its app, got %q", got)
	}
	if refs := d.GetOwnerReferences(); len(refs) != 1 || refs[0].Name != "cheap-hello" {
		t.Errorf("want the Deployment owned by cheap-hello, got %v", refs)
	}
}

func TestLaunch_PublishesAPublicAppWithAnHTTPRouteOwnedByItsConfigMap(t *testing.T) {
	t.Parallel()
	c := launched(t)
	r, err := c.Dynamic.Resource(httproutes).Namespace("u-7776").Get(t.Context(), "hello", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if refs := r.GetOwnerReferences(); len(refs) != 1 || refs[0].Name != "cheap-hello" {
		t.Errorf("want the HTTPRoute owned by cheap-hello, got %v", refs)
	}
}

func TestLaunch_LeavesWhatTheHeapSandboxAlreadyHas(t *testing.T) {
	t.Parallel()
	c := launched(t)
	l, err := c.Dynamic.Resource(quotas).Namespace("u-7776").List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Items) != 0 {
		t.Errorf("want no ResourceQuota from cHeap, got %d", len(l.Items))
	}
}

func TestLaunch_CreatesNothingWhenTheChartRefusesTheApp(t *testing.T) {
	t.Parallel()
	c := kubefake.New(listKinds(), nil)
	bad := hello
	bad.Image = "nginx:latest"
	err := apps.Launch(t.Context(), c, appcharttest.Chart(), "u-7776", ian, bad)
	if err == nil || !strings.Contains(err.Error(), "chart refuses") {
		t.Fatalf("want the chart's refusal, got %v", err)
	}
	if list, _ := apps.List(t.Context(), c, "u-7776"); len(list) != 0 {
		t.Errorf("want no app, got %v", list)
	}
}

func TestLaunch_RefusesASecondAppOfTheSameName(t *testing.T) {
	t.Parallel()
	c := launched(t)
	err := apps.Launch(t.Context(), c, appcharttest.Chart(), "u-7776", ian, hello)
	if !errors.Is(err, apps.ErrExists) {
		t.Errorf("want ErrExists, got %v", err)
	}
}

// rolledOut is the Deployment hello with all its pods available.
func rolledOut(c *kube.Client, t *testing.T) {
	t.Helper()
	d, err := c.Dynamic.Resource(deployments).Namespace("u-7776").Get(t.Context(), "hello", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_ = unstructured.SetNestedField(d.Object, map[string]any{"availableReplicas": int64(1), "updatedReplicas": int64(1)}, "status")
	if _, err := c.Dynamic.Resource(deployments).Namespace("u-7776").Update(t.Context(), d, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestList_ShowsAnAppReadyAtItsURLOnceItsPodsAreUp(t *testing.T) {
	t.Parallel()
	c := launched(t)
	rolledOut(c, t)
	list, err := apps.List(t.Context(), c, "u-7776")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("want one app, got %v", list)
	}
	got := list[0]
	got.Created = got.Created.UTC().Truncate(0)
	want := apps.App{Name: "hello", Image: hello.Image, Port: 8080, Public: true, URL: "https://hello-u-7776.k8s.cluster.recurse.com", Ready: true, Created: got.Created}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Error(diff)
	}
}

func TestList_SaysWhyAnAppsPodIsWaiting(t *testing.T) {
	t.Parallel()
	pod := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Pod",
		"metadata":   map[string]any{"name": "hello-abc", "namespace": "u-7776", "labels": map[string]any{"app": "hello"}},
		"status": map[string]any{"containerStatuses": []any{map[string]any{
			"name":  "hello",
			"state": map[string]any{"waiting": map[string]any{"reason": "ImagePullBackOff"}},
		}}},
	}}
	list, err := apps.List(t.Context(), launched(t, pod), "u-7776")
	if err != nil {
		t.Fatal(err)
	}
	if list[0].Ready || list[0].Message != "ImagePullBackOff" {
		t.Errorf("want not ready, waiting on ImagePullBackOff, got %+v", list[0])
	}
}

func TestDelete_RemovesTheAppsConfigMap(t *testing.T) {
	t.Parallel()
	c := launched(t)
	if err := apps.Delete(t.Context(), c, "u-7776", "hello"); err != nil {
		t.Fatal(err)
	}
	if list, _ := apps.List(t.Context(), c, "u-7776"); len(list) != 0 {
		t.Errorf("want no apps, got %v", list)
	}
}

func TestSpec_IsTheAppYAMLItWasLaunchedWith(t *testing.T) {
	t.Parallel()
	got, err := apps.Spec(t.Context(), launched(t), "u-7776", "hello")
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(string(apps.AppYAML(ian, "u-7776", hello)), string(got)); diff != "" {
		t.Error(diff)
	}
}
