// Package kubefake builds a [kube.Client] on client-go's fakes, for tests of
// the feature packages.
package kubefake

import (
	"fmt"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"github.com/IanEff/cheap/internal/kube"
)

// New returns a client whose dynamic side lists the custom kinds in
// listKinds (resource to list kind, such as heapapps to HeapAppList) and
// holds objects, and whose typed side holds typed.
//
// Each object is filed under the resource listKinds names for its kind. The
// fake's own guess from the kind is wrong for some: HeapSandbox would be
// heapsandboxs.
func New(listKinds map[schema.GroupVersionResource]string, objects []runtime.Object, typed ...runtime.Object) *kube.Client {
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds)
	for _, obj := range objects {
		gvk := obj.GetObjectKind().GroupVersionKind()
		m, err := meta.Accessor(obj)
		if err != nil {
			panic(err)
		}
		gvr, ok := resourceFor(listKinds, gvk)
		if !ok {
			panic(fmt.Sprintf("kubefake: no resource in listKinds for %s", gvk))
		}
		if err := dyn.Tracker().Create(gvr, obj, m.GetNamespace()); err != nil {
			panic(err)
		}
	}
	return &kube.Client{Dynamic: dyn, Typed: k8sfake.NewClientset(typed...)}
}

func resourceFor(listKinds map[schema.GroupVersionResource]string, gvk schema.GroupVersionKind) (schema.GroupVersionResource, bool) {
	for gvr, list := range listKinds {
		if gvr.GroupVersion() == gvk.GroupVersion() && list == gvk.Kind+"List" {
			return gvr, true
		}
	}
	return schema.GroupVersionResource{}, false
}
