package keep_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/IanEff/cheap/internal/apps"
	"github.com/IanEff/cheap/internal/github"
	"github.com/IanEff/cheap/internal/keep"
	"github.com/IanEff/cheap/internal/kube"
	"github.com/IanEff/cheap/internal/kube/kubefake"
	"github.com/IanEff/cheap/internal/login"
)

var ian = login.User{RCID: "7776", Name: "Ian"}

// fakeBot records what Keep asks the merge bot for.
type fakeBot struct {
	committed map[string]string // app name to app.yaml
	mergeErr  error
}

func (b *fakeBot) PlatformHosts(context.Context) ([]string, error) {
	return []string{"argocd", "cheap"}, nil
}

func (b *fakeBot) Keep(_ context.Context, name string, appYAML []byte, _, _ string) (*github.PR, error) {
	if b.committed == nil {
		b.committed = map[string]string{}
	}
	b.committed[name] = string(appYAML)
	return &github.PR{Number: 7, URL: "https://github.com/rc/heap-k8s/pull/7", Merged: b.mergeErr == nil}, b.mergeErr
}

// sandboxWith is a client whose u-7776 holds one HeapApp.
func sandboxWith(name, image, kept string) *kube.Client {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "heap.recurse.com/v1alpha1",
		"kind":       "HeapApp",
		"metadata":   map[string]any{"name": name, "namespace": "u-7776"},
		"spec":       map[string]any{"image": image, "public": true},
	}}
	if kept != "" {
		obj.SetAnnotations(map[string]string{"heap.recurse.com/kept": kept})
	}
	return kubefake.New(map[schema.GroupVersionResource]string{apps.Resource: "HeapAppList"}, []runtime.Object{obj})
}

func TestKeep_CommitsTheAppAndMarksItKept(t *testing.T) {
	t.Parallel()
	c, bot := sandboxWith("hello", "docker.io/x/hello:1", ""), &fakeBot{}
	res, err := keep.Keep(t.Context(), c, bot, ian, "hello")
	if err != nil {
		t.Fatal(err)
	}
	if res.PR != "https://github.com/rc/heap-k8s/pull/7" || res.AlreadyKept {
		t.Errorf("want the new PR, got %+v", res)
	}
	if !strings.Contains(bot.committed["hello"], `- "rc:7776"`) {
		t.Errorf("want app.yaml owned by rc:7776, got:\n%s", bot.committed["hello"])
	}
	a, err := apps.Get(t.Context(), c, "u-7776", "hello")
	if err != nil {
		t.Fatal(err)
	}
	if a.Kept != res.PR {
		t.Errorf("want the app marked kept by %s, got %q", res.PR, a.Kept)
	}
}

func TestKeep_RefusesAnAppTheChartWouldRefuseWithoutCommittingAnything(t *testing.T) {
	t.Parallel()
	bot := &fakeBot{}
	_, err := keep.Keep(t.Context(), sandboxWith("hello", "docker.io/x/hello:latest", ""), bot, ian, "hello")
	var refusal keep.Refusal
	if !errors.As(err, &refusal) || !strings.Contains(err.Error(), ":latest") {
		t.Errorf("want a refusal about :latest, got %v", err)
	}
	if len(bot.committed) != 0 {
		t.Errorf("want nothing committed, got %v", bot.committed)
	}
}

func TestKeep_ReturnsTheEarlierPRForAnAppAlreadyKept(t *testing.T) {
	t.Parallel()
	bot := &fakeBot{}
	res, err := keep.Keep(t.Context(), sandboxWith("hello", "docker.io/x/hello:1", "https://example/pr/1"), bot, ian, "hello")
	if err != nil {
		t.Fatal(err)
	}
	if !res.AlreadyKept || res.PR != "https://example/pr/1" || len(bot.committed) != 0 {
		t.Errorf("want the earlier PR and no commit, got %+v and %v", res, bot.committed)
	}
}

func TestKeep_NamesTheOpenPRWhenTheMergeFails(t *testing.T) {
	t.Parallel()
	bot := &fakeBot{mergeErr: errors.New("not mergeable")}
	res, err := keep.Keep(t.Context(), sandboxWith("hello", "docker.io/x/hello:1", ""), bot, ian, "hello")
	if err == nil || !strings.Contains(err.Error(), "Anyone with write access") {
		t.Errorf("want a refusal saying who can merge it, got %v", err)
	}
	if res.PR == "" {
		t.Error("want the open PR in the result")
	}
}
