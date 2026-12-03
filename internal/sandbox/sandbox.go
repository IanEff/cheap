// Package sandbox is a Recurser's own namespace on Heap: a HeapSandbox,
// defined in heap-k8s's platform/heapapp, which kro turns into the namespace,
// its owner's edit RoleBinding, and a small app's quota, default limits and
// network policy. Nothing in it is in git or backed up.
package sandbox

import (
	"context"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/IanEff/cheap/internal/kube"
	"github.com/IanEff/cheap/internal/login"
)

// Resource is the HeapSandbox kind.
var Resource = schema.GroupVersionResource{Group: "heap.recurse.com", Version: "v1alpha1", Resource: "heapsandboxes"}

// Name is the name of u's HeapSandbox and of its namespace. heap-k8s's
// admission policy refuses any other name for u's sandbox.
func Name(u login.User) string { return "u-" + u.RCID }

// State is where a sandbox is in its life.
type State int

const (
	// Missing means u has no sandbox yet.
	Missing State = iota
	// Making means the HeapSandbox exists and kro hasn't finished.
	Making
	// Ready means the namespace and everything in it are there.
	Ready
)

// Get reports the state of u's sandbox.
func Get(ctx context.Context, c *kube.Client, u login.User) (State, error) {
	obj, err := c.Dynamic.Resource(Resource).Get(ctx, Name(u), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return Missing, nil
	}
	if err != nil {
		return Missing, err
	}
	if ready, _, _ := kube.Ready(obj); ready {
		return Ready, nil
	}
	return Making, nil
}

// Create asks for u's sandbox. kro makes it in a second or two.
func Create(ctx context.Context, c *kube.Client, u login.User) error {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "heap.recurse.com/v1alpha1",
		"kind":       "HeapSandbox",
		"metadata":   map[string]any{"name": Name(u)},
		"spec":       map[string]any{"note": "made with cHeap"},
	}}
	_, err := c.Dynamic.Resource(Resource).Create(ctx, obj, metav1.CreateOptions{FieldManager: "cheap"})
	return err
}
