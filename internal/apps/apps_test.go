package apps_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/IanEff/cheap/internal/apps"
	"github.com/IanEff/cheap/internal/kube/kubefake"
)

var listKinds = map[schema.GroupVersionResource]string{apps.Resource: "HeapAppList"}

// heapApp is a HeapApp in u-7776 made at created, with kro's status.
func heapApp(name string, public bool, created time.Time) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "heap.recurse.com/v1alpha1",
		"kind":       "HeapApp",
		"metadata": map[string]any{
			"name":              name,
			"namespace":         "u-7776",
			"creationTimestamp": created.UTC().Format(time.RFC3339),
		},
		"spec": map[string]any{"image": "docker.io/x/" + name + ":1", "public": public},
		"status": map[string]any{
			"url":        "https://" + name + "-u-7776.k8s.cluster.recurse.com",
			"conditions": []any{map[string]any{"type": "Ready", "status": "True"}},
		},
	}}
}

func TestList_ReturnsNewestFirstAndHidesAPrivateAppsURL(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	c := kubefake.New(listKinds, []runtime.Object{
		heapApp("old", true, day),
		heapApp("new", false, day.Add(time.Hour)),
	})
	got, err := apps.List(t.Context(), c, "u-7776")
	if err != nil {
		t.Fatal(err)
	}
	want := []apps.App{
		{Name: "new", Image: "docker.io/x/new:1", Ready: true, Created: day.Add(time.Hour)},
		{Name: "old", Image: "docker.io/x/old:1", Public: true, URL: "https://old-u-7776.k8s.cluster.recurse.com", Ready: true, Created: day},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Error(diff)
	}
}

func TestLaunch_CreatesAHeapAppWithOnlyTheFieldsGiven(t *testing.T) {
	t.Parallel()
	c := kubefake.New(listKinds, nil)
	req := apps.Request{Name: "hello", Image: "docker.io/x/hello:1", Public: true}
	if err := apps.Launch(t.Context(), c, "u-7776", req); err != nil {
		t.Fatal(err)
	}
	obj, err := c.Dynamic.Resource(apps.Resource).Namespace("u-7776").Get(t.Context(), "hello", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"image": "docker.io/x/hello:1", "public": true}
	if diff := cmp.Diff(want, obj.Object["spec"]); diff != "" {
		t.Error(diff)
	}
}

func TestLogs_SaysWhyAPodThatIsNotRunningHasNoLogs(t *testing.T) {
	t.Parallel()
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "hello-abc", Namespace: "u-7776", Labels: map[string]string{"app": "hello"}},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}},
		}}},
	}
	_, err := apps.Logs(t.Context(), kubefake.New(listKinds, nil, pod), "u-7776", "hello", 200)
	if err == nil || !strings.Contains(err.Error(), "ImagePullBackOff") {
		t.Errorf("want an error naming ImagePullBackOff, got %v", err)
	}
}
