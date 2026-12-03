package sandbox_test

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/IanEff/cheap/internal/kube/kubefake"
	"github.com/IanEff/cheap/internal/login"
	"github.com/IanEff/cheap/internal/sandbox"
)

var ian = login.User{RCID: "7776", Name: "Ian"}

var listKinds = map[schema.GroupVersionResource]string{sandbox.Resource: "HeapSandboxList"}

// heapSandbox is u-7776 with kro's Ready condition set to ready.
func heapSandbox(ready string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "heap.recurse.com/v1alpha1",
		"kind":       "HeapSandbox",
		"metadata":   map[string]any{"name": "u-7776"},
	}}
	if ready != "" {
		obj.Object["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": ready}}}
	}
	return obj
}

func TestName_IsUDashTheRCID(t *testing.T) {
	t.Parallel()
	if got := sandbox.Name(ian); got != "u-7776" {
		t.Errorf("want u-7776, got %s", got)
	}
}

func TestGet_ReportsEachStateOfTheHeapSandbox(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		objects []runtime.Object
		want    sandbox.State
	}{
		{"missing when there is no HeapSandbox", nil, sandbox.Missing},
		{"making before kro sets Ready", []runtime.Object{heapSandbox("")}, sandbox.Making},
		{"making while Ready is False", []runtime.Object{heapSandbox("False")}, sandbox.Making},
		{"ready once Ready is True", []runtime.Object{heapSandbox("True")}, sandbox.Ready},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := sandbox.Get(t.Context(), kubefake.New(listKinds, tc.objects), ian)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("want state %d, got %d", tc.want, got)
			}
		})
	}
}

func TestCreate_MakesAHeapSandboxNamedForTheUser(t *testing.T) {
	t.Parallel()
	c := kubefake.New(listKinds, nil)
	if err := sandbox.Create(t.Context(), c, ian); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Dynamic.Resource(sandbox.Resource).Get(t.Context(), "u-7776", metav1.GetOptions{}); err != nil {
		t.Errorf("want HeapSandbox u-7776, got %v", err)
	}
}
