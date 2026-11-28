package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

var (
	heapApps      = schema.GroupVersionResource{Group: "heap.recurse.com", Version: "v1alpha1", Resource: "heapapps"}
	heapSandboxes = schema.GroupVersionResource{Group: "heap.recurse.com", Version: "v1alpha1", Resource: "heapsandboxes"}
)

// kube makes Kubernetes clients that carry one person's own id token each.
// cHeap has no credentials of its own: base knows where the API server is and
// which CA to trust, nothing else.
type kube struct {
	base *rest.Config
}

// defaultKubeCA is where the cluster CA is mounted in cHeap's pod: the
// kube-root-ca.crt ConfigMap, since the ServiceAccount token isn't mounted.
const defaultKubeCA = "/etc/cheap/kube-ca/ca.crt"

// newKube finds the API server. In the cluster that's KUBERNETES_SERVICE_HOST
// with the CA in CHEAP_KUBE_CA; outside, the server and CA from KUBECONFIG,
// whose credentials are dropped.
func newKube() (*kube, error) {
	var cfg *rest.Config
	if host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT"); host != "" && port != "" {
		ca := os.Getenv("CHEAP_KUBE_CA")
		if ca == "" {
			ca = defaultKubeCA
		}
		cfg = &rest.Config{
			Host:            "https://" + net.JoinHostPort(host, port),
			TLSClientConfig: rest.TLSClientConfig{CAFile: ca},
		}
	} else {
		rules := clientcmd.NewDefaultClientConfigLoadingRules()
		kc, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, nil).ClientConfig()
		if err != nil {
			return nil, fmt.Errorf("not in a cluster and no usable KUBECONFIG: %w", err)
		}
		cfg = rest.AnonymousClientConfig(kc)
	}
	cfg.UserAgent = "cheap"
	return &kube{base: cfg}, nil
}

// as is a session with the cluster as u.
type as struct {
	u   user
	dyn dynamic.Interface
	cs  kubernetes.Interface
}

// as is a client that is u: it sends u's own id token, so the API server
// checks u's rights exactly as it does for u's kubectl.
func (k *kube) as(u user, idToken string) (*as, error) {
	cfg := rest.CopyConfig(k.base)
	cfg.BearerToken = idToken
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &as{u: u, dyn: dyn, cs: cs}, nil
}

// app is what the page shows about one HeapApp.
type app struct {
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

// keptAnnotation on a sandbox HeapApp holds its Keep it pull request's URL,
// so the page knows it's kept after a restart of cHeap.
const keptAnnotation = "heap.recurse.com/kept"

// sandbox reports whether the user's HeapSandbox exists and is Ready.
func (c *as) sandbox(ctx context.Context) (exists, ready bool, err error) {
	obj, err := c.dyn.Resource(heapSandboxes).Get(ctx, c.u.Sandbox(), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	r, _ := readyCondition(obj)
	return true, r, nil
}

func (c *as) createSandbox(ctx context.Context) error {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "heap.recurse.com/v1alpha1",
		"kind":       "HeapSandbox",
		"metadata":   map[string]any{"name": c.u.Sandbox()},
		"spec":       map[string]any{"note": "made with cHeap"},
	}}
	_, err := c.dyn.Resource(heapSandboxes).Create(ctx, obj, metav1.CreateOptions{FieldManager: "cheap"})
	return err
}

func (c *as) apps(ctx context.Context) ([]app, error) {
	list, err := c.dyn.Resource(heapApps).Namespace(c.u.Sandbox()).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]app, 0, len(list.Items))
	for i := range list.Items {
		out = append(out, appFrom(&list.Items[i]))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	return out, nil
}

// app reads one HeapApp in the user's sandbox.
func (c *as) app(ctx context.Context, name string) (app, error) {
	obj, err := c.dyn.Resource(heapApps).Namespace(c.u.Sandbox()).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return app{}, err
	}
	return appFrom(obj), nil
}

func appFrom(obj *unstructured.Unstructured) app {
	a := app{Name: obj.GetName(), Created: obj.GetCreationTimestamp().Time, Kept: obj.GetAnnotations()[keptAnnotation]}
	a.Image, _, _ = unstructured.NestedString(obj.Object, "spec", "image")
	a.Port, _, _ = unstructured.NestedInt64(obj.Object, "spec", "port")
	a.Public, _, _ = unstructured.NestedBool(obj.Object, "spec", "public")
	a.URL, _, _ = unstructured.NestedString(obj.Object, "status", "url")
	a.State, _, _ = unstructured.NestedString(obj.Object, "status", "state")
	a.Ready, a.Message = readyCondition(obj)
	if !a.Public {
		a.URL = ""
	}
	return a
}

// markKept records an app's Keep it pull request on its HeapApp, as the user.
func (c *as) markKept(ctx context.Context, name, prURL string) error {
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]string{keptAnnotation: prURL}}})
	if err != nil {
		return err
	}
	_, err = c.dyn.Resource(heapApps).Namespace(c.u.Sandbox()).Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{FieldManager: "cheap"})
	return err
}

// launchRequest is the launch form.
type launchRequest struct {
	Name   string
	Image  string
	Port   int64
	Public bool
	Host   string
}

func (c *as) launch(ctx context.Context, req launchRequest) error {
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
			"namespace":   c.u.Sandbox(),
			"annotations": map[string]any{"heap.recurse.com/launched-by": "cheap"},
		},
		"spec": spec,
	}}
	_, err := c.dyn.Resource(heapApps).Namespace(c.u.Sandbox()).Create(ctx, obj, metav1.CreateOptions{FieldManager: "cheap"})
	return err
}

func (c *as) deleteApp(ctx context.Context, name string) error {
	return c.dyn.Resource(heapApps).Namespace(c.u.Sandbox()).Delete(ctx, name, metav1.DeleteOptions{})
}

// logs returns the last lines of the app's newest pod.
func (c *as) logs(ctx context.Context, name string, lines int64) (string, error) {
	pods, err := c.cs.CoreV1().Pods(c.u.Sandbox()).List(ctx, metav1.ListOptions{LabelSelector: "app=" + name})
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
	rc, err := c.cs.CoreV1().Pods(c.u.Sandbox()).GetLogs(newest.Name, &corev1.PodLogOptions{TailLines: &lines}).Stream(ctx)
	if err != nil {
		return "", err
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, 256<<10))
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

// readyCondition reads kro's Ready condition.
func readyCondition(obj *unstructured.Unstructured) (bool, string) {
	conds, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	for _, c := range conds {
		m, ok := c.(map[string]any)
		if !ok || m["type"] != "Ready" {
			continue
		}
		msg, _ := m["message"].(string)
		return m["status"] == "True", msg
	}
	return false, "waiting for kro"
}

// apiMessage is the part of a Kubernetes error worth showing a person: the
// admission policies' messages are written to be read.
func apiMessage(err error) string {
	var s apierrors.APIStatus
	if errors.As(err, &s) {
		return s.Status().Message
	}
	return err.Error()
}
