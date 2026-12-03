// Package apps is what a Recurser runs in their sandbox: launch, list,
// delete, logs. An app is a HeapApp, a kro kind in heap-k8s's
// platform/heapapp that makes a Deployment, a Service and, when it's public,
// an Ingress with a certificate.
package apps

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/IanEff/cheap/internal/kube"
)

// Resource is the HeapApp kind.
var Resource = schema.GroupVersionResource{Group: "heap.recurse.com", Version: "v1alpha1", Resource: "heapapps"}

// App is what the page shows about one app.
type App struct {
	Name    string    `json:"name"`
	Image   string    `json:"image"`
	Port    int64     `json:"port"`
	Public  bool      `json:"public"`
	URL     string    `json:"url"`
	Ready   bool      `json:"ready"`
	State   string    `json:"state"`
	Message string    `json:"message"`
	Created time.Time `json:"created"`
	// Kept is the Keep it pull request, once there is one.
	Kept string `json:"kept"`
}

// keptAnnotation on a HeapApp holds its Keep it pull request's URL, so the
// page knows it's kept after a restart of cHeap.
const keptAnnotation = "heap.recurse.com/kept"

// List returns the apps in namespace ns, newest first.
func List(ctx context.Context, c *kube.Client, ns string) ([]App, error) {
	list, err := c.Dynamic.Resource(Resource).Namespace(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]App, 0, len(list.Items))
	for i := range list.Items {
		out = append(out, appFrom(&list.Items[i]))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	return out, nil
}

// Get reads one app.
func Get(ctx context.Context, c *kube.Client, ns, name string) (App, error) {
	obj, err := c.Dynamic.Resource(Resource).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return App{}, err
	}
	return appFrom(obj), nil
}

func appFrom(obj *unstructured.Unstructured) App {
	a := App{Name: obj.GetName(), Created: obj.GetCreationTimestamp().Time, Kept: obj.GetAnnotations()[keptAnnotation]}
	a.Image, _, _ = unstructured.NestedString(obj.Object, "spec", "image")
	a.Port, _, _ = unstructured.NestedInt64(obj.Object, "spec", "port")
	a.Public, _, _ = unstructured.NestedBool(obj.Object, "spec", "public")
	a.URL, _, _ = unstructured.NestedString(obj.Object, "status", "url")
	a.State, _, _ = unstructured.NestedString(obj.Object, "status", "state")
	var found bool
	a.Ready, a.Message, found = kube.Ready(obj)
	if !found {
		a.Message = "waiting for kro"
	}
	if !a.Public {
		a.URL = ""
	}
	return a
}

// MarkKept records an app's Keep it pull request on it.
func MarkKept(ctx context.Context, c *kube.Client, ns, name, prURL string) error {
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]string{keptAnnotation: prURL}}})
	if err != nil {
		return err
	}
	_, err = c.Dynamic.Resource(Resource).Namespace(ns).Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{FieldManager: "cheap"})
	return err
}

// Request is what the launch form asks for.
type Request struct {
	Name   string
	Image  string
	Port   int64
	Public bool
	Host   string
}

// Launch creates an app in namespace ns.
func Launch(ctx context.Context, c *kube.Client, ns string, req Request) error {
	spec := map[string]any{"image": req.Image, "public": req.Public}
	if req.Port != 0 {
		spec["port"] = req.Port
	}
	if req.Host != "" {
		spec["host"] = req.Host
	}
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "heap.recurse.com/v1alpha1",
		"kind":       "HeapApp",
		"metadata": map[string]any{
			"name":        req.Name,
			"namespace":   ns,
			"annotations": map[string]any{"heap.recurse.com/launched-by": "cheap"},
		},
		"spec": spec,
	}}
	_, err := c.Dynamic.Resource(Resource).Namespace(ns).Create(ctx, obj, metav1.CreateOptions{FieldManager: "cheap"})
	return err
}

// Delete deletes an app; kro removes what it made.
func Delete(ctx context.Context, c *kube.Client, ns, name string) error {
	return c.Dynamic.Resource(Resource).Namespace(ns).Delete(ctx, name, metav1.DeleteOptions{})
}

// Logs returns the last lines of the app's newest pod.
func Logs(ctx context.Context, c *kube.Client, ns, name string, lines int64) (string, error) {
	pods, err := c.Typed.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: "app=" + name})
	if err != nil {
		return "", err
	}
	if len(pods.Items) == 0 {
		return "", fmt.Errorf("no pods for %s yet", name)
	}
	newest := pods.Items[0]
	for _, p := range pods.Items[1:] {
		if p.CreationTimestamp.After(newest.CreationTimestamp.Time) {
			newest = p
		}
	}
	if s := waitingReason(newest); s != "" {
		return "", fmt.Errorf("pod %s isn't running: %s", newest.Name, s)
	}
	stream, err := c.Typed.CoreV1().Pods(ns).GetLogs(newest.Name, &corev1.PodLogOptions{TailLines: &lines}).Stream(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = stream.Close() }()
	b, err := io.ReadAll(io.LimitReader(stream, 256<<10))
	return string(b), err
}

func waitingReason(p corev1.Pod) string {
	for _, s := range p.Status.ContainerStatuses {
		if s.State.Waiting != nil {
			return strings.TrimSpace(s.State.Waiting.Reason + " " + s.State.Waiting.Message)
		}
	}
	return ""
}
