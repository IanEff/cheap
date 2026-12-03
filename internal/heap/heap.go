// Package heap talks to Heap's Kubernetes API server as one Recurser at a
// time. It has no credentials of its own: every call carries the person's
// own batchmate.id id token, so the cluster's RBAC and admission policies
// decide what they may do, exactly as for their kubectl.
package heap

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

// User is a Recurser, known by their RC id.
type User struct {
	RCID string
	Name string
}

// Username is the Kubernetes username Heap's API server gives this user.
func (u User) Username() string { return "rc:" + u.RCID }

// Sandbox is the name of this user's HeapSandbox and of its namespace.
func (u User) Sandbox() string { return "u-" + u.RCID }

// DefaultCAFile is where the cluster CA is mounted in cHeap's pod: the
// kube-root-ca.crt ConfigMap, since the ServiceAccount token isn't mounted.
const DefaultCAFile = "/etc/cheap/kube-ca/ca.crt"

// Cluster is where the API server is and which CA to trust, nothing else.
type Cluster struct {
	base *rest.Config
}

// FindCluster finds the API server. In the cluster that's
// KUBERNETES_SERVICE_HOST, with the CA in CHEAP_KUBE_CA (default
// [DefaultCAFile]); outside, the server and CA from KUBECONFIG, whose
// credentials are dropped.
func FindCluster() (*Cluster, error) {
	var cfg *rest.Config
	if host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT"); host != "" && port != "" {
		ca := os.Getenv("CHEAP_KUBE_CA")
		if ca == "" {
			ca = DefaultCAFile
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
	return &Cluster{base: cfg}, nil
}

// Client is a connection to the cluster as one user.
type Client struct {
	user User
	dyn  dynamic.Interface
	cs   kubernetes.Interface
}

// As returns a client that is u: it sends u's own id token, so the API
// server checks u's rights exactly as it does for u's kubectl.
func (c *Cluster) As(u User, idToken string) (*Client, error) {
	cfg := rest.CopyConfig(c.base)
	cfg.BearerToken = idToken
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &Client{user: u, dyn: dyn, cs: cs}, nil
}

// User is who the client acts as.
func (c *Client) User() User { return c.user }

// App is what the page shows about one HeapApp.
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

// keptAnnotation on a sandbox HeapApp holds its Keep it pull request's URL,
// so the page knows it's kept after a restart of cHeap.
const keptAnnotation = "heap.recurse.com/kept"

// Sandbox reports whether the user's HeapSandbox exists and is Ready.
func (c *Client) Sandbox(ctx context.Context) (exists, ready bool, err error) {
	obj, err := c.dyn.Resource(heapSandboxes).Get(ctx, c.user.Sandbox(), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	r, _ := readyCondition(obj)
	return true, r, nil
}

// CreateSandbox makes the user's HeapSandbox.
func (c *Client) CreateSandbox(ctx context.Context) error {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "heap.recurse.com/v1alpha1",
		"kind":       "HeapSandbox",
		"metadata":   map[string]any{"name": c.user.Sandbox()},
		"spec":       map[string]any{"note": "made with cHeap"},
	}}
	_, err := c.dyn.Resource(heapSandboxes).Create(ctx, obj, metav1.CreateOptions{FieldManager: "cheap"})
	return err
}

// Apps lists the HeapApps in the user's sandbox, newest first.
func (c *Client) Apps(ctx context.Context) ([]App, error) {
	list, err := c.dyn.Resource(heapApps).Namespace(c.user.Sandbox()).List(ctx, metav1.ListOptions{})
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

// App reads one HeapApp in the user's sandbox.
func (c *Client) App(ctx context.Context, name string) (App, error) {
	obj, err := c.dyn.Resource(heapApps).Namespace(c.user.Sandbox()).Get(ctx, name, metav1.GetOptions{})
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
	a.Ready, a.Message = readyCondition(obj)
	if !a.Public {
		a.URL = ""
	}
	return a
}

// MarkKept records an app's Keep it pull request on its HeapApp.
func (c *Client) MarkKept(ctx context.Context, name, prURL string) error {
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]string{keptAnnotation: prURL}}})
	if err != nil {
		return err
	}
	_, err = c.dyn.Resource(heapApps).Namespace(c.user.Sandbox()).Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{FieldManager: "cheap"})
	return err
}

// Launch is what the launch form asks for.
type Launch struct {
	Name   string
	Image  string
	Port   int64
	Public bool
	Host   string
}

// Launch creates a HeapApp in the user's sandbox.
func (c *Client) Launch(ctx context.Context, req Launch) error {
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
			"namespace":   c.user.Sandbox(),
			"annotations": map[string]any{"heap.recurse.com/launched-by": "cheap"},
		},
		"spec": spec,
	}}
	_, err := c.dyn.Resource(heapApps).Namespace(c.user.Sandbox()).Create(ctx, obj, metav1.CreateOptions{FieldManager: "cheap"})
	return err
}

// DeleteApp deletes a HeapApp; kro removes what it made.
func (c *Client) DeleteApp(ctx context.Context, name string) error {
	return c.dyn.Resource(heapApps).Namespace(c.user.Sandbox()).Delete(ctx, name, metav1.DeleteOptions{})
}

// Logs returns the last lines of the app's newest pod.
func (c *Client) Logs(ctx context.Context, name string, lines int64) (string, error) {
	pods, err := c.cs.CoreV1().Pods(c.user.Sandbox()).List(ctx, metav1.ListOptions{LabelSelector: "app=" + name})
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
	rc, err := c.cs.CoreV1().Pods(c.user.Sandbox()).GetLogs(newest.Name, &corev1.PodLogOptions{TailLines: &lines}).Stream(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = rc.Close() }()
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

// Message is the part of an error worth showing a person. For a Kubernetes
// error that's its status message: the admission policies' messages are
// written to be read.
func Message(err error) string {
	var s apierrors.APIStatus
	if errors.As(err, &s) {
		return s.Status().Message
	}
	return err.Error()
}
