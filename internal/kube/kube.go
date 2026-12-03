// Package kube connects to Heap's Kubernetes API server as one Recurser at a
// time. It has no credentials of its own: [Cluster.As] makes a client that
// carries the person's own batchmate.id id token, so the cluster's RBAC and
// admission policies decide what they may do, exactly as for their kubectl.
//
// kube knows nothing of cHeap's features. HeapSandbox, apps and databases
// belong to the packages that own them.
package kube

import (
	"errors"
	"fmt"
	"net"
	"os"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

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

// Client is a connection to the cluster as one person. Tests build one from
// client-go's fakes (k8s.io/client-go/dynamic/fake, kubernetes/fake).
type Client struct {
	Dynamic dynamic.Interface
	Typed   kubernetes.Interface
}

// As returns a client that sends idToken, so the API server checks its
// owner's rights exactly as it does for their kubectl.
func (c *Cluster) As(idToken string) (*Client, error) {
	cfg := rest.CopyConfig(c.base)
	cfg.BearerToken = idToken
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	typed, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &Client{Dynamic: dyn, Typed: typed}, nil
}

// Ready reads an object's Ready condition, as kro and most controllers set
// it: whether it's True, and its message. found is false when there's no
// Ready condition yet.
func Ready(obj *unstructured.Unstructured) (ready bool, message string, found bool) {
	conds, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	for _, c := range conds {
		m, ok := c.(map[string]any)
		if !ok || m["type"] != "Ready" {
			continue
		}
		msg, _ := m["message"].(string)
		return m["status"] == "True", msg, true
	}
	return false, "", false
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
