// Package apps is what a Recurser runs in their sandbox. An app is an
// app.yaml, the same file heap-k8s's apps/<name>/ holds, so keeping it is
// copying the file.
//
// cHeap keeps an app's app.yaml in a ConfigMap, cheap-<name>. It renders the
// file with heap-k8s's own chart (internal/appchart) and creates, as the
// person, only the objects that run it: Deployments, Services, Ingresses and
// volume claims. The HeapSandbox already has the rest of what the chart
// makes (quota, default limits, network policy, owners). Each object it
// creates is owned by the ConfigMap, so deleting that deletes the app.
package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/yaml"

	"github.com/IanEff/cheap/internal/appchart"
	"github.com/IanEff/cheap/internal/kube"
	"github.com/IanEff/cheap/internal/login"
)

const (
	// managedBy marks the ConfigMaps that are apps.
	managedBy = "app.kubernetes.io/managed-by"
	// appLabel names the app an object belongs to.
	appLabel = "heap.recurse.com/app"
	// hostAnnotation on an app's ConfigMap is the release name it was
	// rendered with, which is its host: <host>.k8s.cluster.recurse.com.
	hostAnnotation = "heap.recurse.com/host"
	// keptAnnotation on an app's ConfigMap is its Keep it pull request's URL.
	keptAnnotation = "heap.recurse.com/kept"
	// specKey is the ConfigMap key that holds the app.yaml.
	specKey = "app.yaml"
)

var (
	configMaps = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
	pods       = schema.GroupVersionResource{Version: "v1", Resource: "pods"}

	deployments = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	ingresses   = schema.GroupVersionResource{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses"}
)

// workloads are the kinds of the chart's objects cHeap creates in a
// sandbox, and their resources.
var workloads = map[string]schema.GroupVersionResource{
	"Deployment":            deployments,
	"Service":               {Version: "v1", Resource: "services"},
	"Ingress":               ingresses,
	"PersistentVolumeClaim": {Version: "v1", Resource: "persistentvolumeclaims"},
}

// Resources are every resource apps reads or writes, with its list kind:
// what a fake client needs to know.
var Resources = map[schema.GroupVersionResource]string{
	configMaps:                         "ConfigMapList",
	pods:                               "PodList",
	deployments:                        "DeploymentList",
	ingresses:                          "IngressList",
	workloads["Service"]:               "ServiceList",
	workloads["PersistentVolumeClaim"]: "PersistentVolumeClaimList",
}

func configMapName(app string) string { return "cheap-" + app }

// App is what the page shows about one app.
type App struct {
	Name    string    `json:"name"`
	Image   string    `json:"image"`
	Port    int64     `json:"port"`
	Public  bool      `json:"public"`
	URL     string    `json:"url"`
	Ready   bool      `json:"ready"`
	Message string    `json:"message"`
	Created time.Time `json:"created"`
	// Kept is the Keep it pull request, once there is one.
	Kept string `json:"kept"`
}

// spec is the part of an app.yaml the page shows.
type spec struct {
	Containers map[string]struct {
		Image   string           `json:"image"`
		Ports   map[string]int64 `json:"ports"`
		Access  any              `json:"access"`
		Secrets []string         `json:"secrets"`
	} `json:"containers"`
}

// Request is what the launch form asks for.
type Request struct {
	Name   string
	Image  string
	Port   int64 // 8080 if 0
	Public bool
	// Host is the app's host under k8s.cluster.recurse.com; if empty,
	// <name>-<namespace>.
	Host string
	// Secrets are Secrets in the sandbox whose every key becomes an
	// environment variable, such as a database's credentials.
	Secrets []string
}

// AppYAML is the app.yaml for req, launched by owner into ns: one container
// named after the app, owned by owner. Everything else takes the chart's
// defaults, which heap-k8s's apps/_template/app.yaml lists.
func AppYAML(owner login.User, ns string, req Request) []byte {
	port := req.Port
	if port == 0 {
		port = 8080
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Launched from cHeap by %s (%s) in %s.\n", owner.Username(), owner.Name, ns)
	b.WriteString("# The other fields, and their defaults, are in heap-k8s's apps/_template/app.yaml.\n")
	b.WriteString("owners:\n")
	fmt.Fprintf(&b, "  - %s\n", strconv.Quote(owner.Username()))
	b.WriteString("containers:\n")
	fmt.Fprintf(&b, "  %s:\n", req.Name)
	fmt.Fprintf(&b, "    image: %s\n", strconv.Quote(req.Image))
	b.WriteString("    ports:\n")
	fmt.Fprintf(&b, "      http: %d\n", port)
	if req.Public {
		b.WriteString("    access: rc_public_url\n")
	}
	if len(req.Secrets) > 0 {
		b.WriteString("    secrets:\n")
		for _, s := range req.Secrets {
			fmt.Fprintf(&b, "      - %s\n", strconv.Quote(s))
		}
	}
	return []byte(b.String())
}

// Secrets are the Secrets an app.yaml's containers load, sorted, each once.
func Secrets(appYAML []byte) ([]string, error) {
	var s spec
	if err := yaml.Unmarshal(appYAML, &s); err != nil {
		return nil, err
	}
	var out []string
	for _, c := range s.Containers {
		out = append(out, c.Secrets...)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// ErrExists is returned when the sandbox already has an app of that name.
var ErrExists = errors.New("app exists")

// Launch renders req's app.yaml with chart and creates the app in ns, as the
// person c acts for, owner. An app.yaml the chart refuses is an error saying
// why, and nothing is created.
func Launch(ctx context.Context, c *kube.Client, chart *appchart.Chart, ns string, owner login.User, req Request) error {
	appYAML := AppYAML(owner, ns, req)
	release := req.Host
	if release == "" {
		release = req.Name + "-" + ns
	}
	objs, err := chart.Render(appYAML, release, ns)
	if err != nil {
		return fmt.Errorf("heap-k8s's chart refuses this app: %w", err)
	}
	cm := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata": map[string]any{
			"name":        configMapName(req.Name),
			"namespace":   ns,
			"labels":      map[string]any{managedBy: "cheap", appLabel: req.Name},
			"annotations": map[string]any{hostAnnotation: release},
		},
		"data": map[string]any{specKey: string(appYAML)},
	}}
	cm, err = c.Dynamic.Resource(configMaps).Namespace(ns).Create(ctx, cm, metav1.CreateOptions{FieldManager: "cheap"})
	if apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("%w: you already have an app called %s", ErrExists, req.Name)
	}
	if err != nil {
		return err
	}
	owned := metav1.OwnerReference{APIVersion: "v1", Kind: "ConfigMap", Name: cm.GetName(), UID: cm.GetUID()}
	for _, obj := range objs {
		gvr, ok := workloads[obj.GetKind()]
		if !ok {
			continue
		}
		obj.SetNamespace(ns)
		labels := obj.GetLabels()
		if labels == nil {
			labels = map[string]string{}
		}
		labels[appLabel] = req.Name
		obj.SetLabels(labels)
		obj.SetOwnerReferences([]metav1.OwnerReference{owned})
		if _, err := c.Dynamic.Resource(gvr).Namespace(ns).Create(ctx, obj, metav1.CreateOptions{FieldManager: "cheap"}); err != nil {
			// Take back what was made: the ConfigMap, and with it whatever
			// it already owns.
			_ = Delete(context.WithoutCancel(ctx), c, ns, req.Name)
			return fmt.Errorf("%s %s: %w", obj.GetKind(), obj.GetName(), err)
		}
	}
	return nil
}

// List returns the apps in ns, newest first.
func List(ctx context.Context, c *kube.Client, ns string) ([]App, error) {
	list := func(gvr schema.GroupVersionResource, selector string) ([]unstructured.Unstructured, error) {
		l, err := c.Dynamic.Resource(gvr).Namespace(ns).List(ctx, metav1.ListOptions{LabelSelector: selector})
		if err != nil {
			return nil, err
		}
		return l.Items, nil
	}
	cms, err := list(configMaps, managedBy+"=cheap")
	if err != nil {
		return nil, err
	}
	deps, err := list(deployments, appLabel)
	if err != nil {
		return nil, err
	}
	ings, err := list(ingresses, appLabel)
	if err != nil {
		return nil, err
	}
	podList, err := list(pods, "app")
	if err != nil {
		return nil, err
	}
	out := make([]App, 0, len(cms))
	for i := range cms {
		out = append(out, status(&cms[i], deps, ings, podList))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	return out, nil
}

// Get reads one app.
func Get(ctx context.Context, c *kube.Client, ns, name string) (App, error) {
	apps, err := List(ctx, c, ns)
	if err != nil {
		return App{}, err
	}
	for _, a := range apps {
		if a.Name == name {
			return a, nil
		}
	}
	return App{}, fmt.Errorf("there's no app called %s in %s", name, ns)
}

// Spec is an app's app.yaml.
func Spec(ctx context.Context, c *kube.Client, ns, name string) ([]byte, error) {
	cm, err := c.Dynamic.Resource(configMaps).Namespace(ns).Get(ctx, configMapName(name), metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	s, _, _ := unstructured.NestedString(cm.Object, "data", specKey)
	return []byte(s), nil
}

// status puts together what the page shows about the app in cm, from the
// sandbox's Deployments, Ingresses and pods.
func status(cm *unstructured.Unstructured, deps, ings, pods []unstructured.Unstructured) App {
	name := cm.GetLabels()[appLabel]
	a := App{Name: name, Created: cm.GetCreationTimestamp().Time, Kept: cm.GetAnnotations()[keptAnnotation]}
	text, _, _ := unstructured.NestedString(cm.Object, "data", specKey)
	var s spec
	_ = yaml.Unmarshal([]byte(text), &s)
	containers := make([]string, 0, len(s.Containers))
	for c := range s.Containers {
		containers = append(containers, c)
	}
	sort.Strings(containers)
	if len(containers) > 0 {
		first := s.Containers[containers[0]]
		a.Image, a.Port = first.Image, first.Ports["http"]
	}
	for _, c := range s.Containers {
		if access(c.Access, "rc_public_url") {
			a.Public = true
		}
	}
	for i := range ings {
		if ings[i].GetLabels()[appLabel] != name || !a.Public {
			continue
		}
		rules, _, _ := unstructured.NestedSlice(ings[i].Object, "spec", "rules")
		if len(rules) > 0 {
			if host, ok := rules[0].(map[string]any)["host"].(string); ok {
				a.URL = "https://" + host
			}
		}
	}
	a.Ready, a.Message = ready(name, containers, deps, pods)
	return a
}

// access reports whether an app.yaml access field, one value or a list,
// includes want.
func access(field any, want string) bool {
	switch v := field.(type) {
	case string:
		return v == want
	case []any:
		return slices.Contains(v, any(want))
	}
	return false
}

// ready reports whether every Deployment of the app has all its pods up and
// current and, if not, the most useful thing to say about why.
func ready(name string, containers []string, deps, podList []unstructured.Unstructured) (bool, string) {
	seen := 0
	for i := range deps {
		d := &deps[i]
		if d.GetLabels()[appLabel] != name {
			continue
		}
		seen++
		want, found, _ := unstructured.NestedInt64(d.Object, "spec", "replicas")
		if !found {
			want = 1
		}
		available, _, _ := unstructured.NestedInt64(d.Object, "status", "availableReplicas")
		updated, _, _ := unstructured.NestedInt64(d.Object, "status", "updatedReplicas")
		observed, _, _ := unstructured.NestedInt64(d.Object, "status", "observedGeneration")
		if available >= want && updated >= want && observed >= d.GetGeneration() {
			continue
		}
		if why := waiting(containers, podList); why != "" {
			return false, why
		}
		conds, _, _ := unstructured.NestedSlice(d.Object, "status", "conditions")
		for _, c := range conds {
			m, _ := c.(map[string]any)
			if m["type"] == "Progressing" && m["status"] == "False" {
				msg, _ := m["message"].(string)
				return false, msg
			}
		}
		return false, "starting"
	}
	if seen == 0 {
		return false, "starting"
	}
	return true, ""
}

// waiting is why the app's newest waiting container is waiting, such as
// "ImagePullBackOff", or "".
func waiting(containers []string, podList []unstructured.Unstructured) string {
	for i := range podList {
		if !slices.Contains(containers, podList[i].GetLabels()["app"]) {
			continue
		}
		var p corev1.Pod
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(podList[i].Object, &p); err != nil {
			continue
		}
		if s := waitingReason(p); s != "" {
			return s
		}
	}
	return ""
}

// MarkKept records an app's Keep it pull request on it.
func MarkKept(ctx context.Context, c *kube.Client, ns, name, prURL string) error {
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]string{keptAnnotation: prURL}}})
	if err != nil {
		return err
	}
	_, err = c.Dynamic.Resource(configMaps).Namespace(ns).Patch(ctx, configMapName(name), types.MergePatchType, patch, metav1.PatchOptions{FieldManager: "cheap"})
	return err
}

// Delete deletes an app: its ConfigMap, and the garbage collector removes
// what it owns.
func Delete(ctx context.Context, c *kube.Client, ns, name string) error {
	background := metav1.DeletePropagationBackground
	return c.Dynamic.Resource(configMaps).Namespace(ns).Delete(ctx, configMapName(name), metav1.DeleteOptions{PropagationPolicy: &background})
}

// Logs returns the last lines of the app's newest pod.
func Logs(ctx context.Context, c *kube.Client, ns, name string, lines int64) (string, error) {
	podList, err := c.Typed.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: "app=" + name})
	if err != nil {
		return "", err
	}
	if len(podList.Items) == 0 {
		return "", fmt.Errorf("no pods for %s yet", name)
	}
	newest := podList.Items[0]
	for _, p := range podList.Items[1:] {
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
