package web_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/IanEff/cheap/internal/appchart"
	"github.com/IanEff/cheap/internal/appchart/appcharttest"
	"github.com/IanEff/cheap/internal/apps"
	"github.com/IanEff/cheap/internal/kube"
	"github.com/IanEff/cheap/internal/kube/kubefake"
	"github.com/IanEff/cheap/internal/login"
	"github.com/IanEff/cheap/internal/sandbox"
	"github.com/IanEff/cheap/internal/web"
)

// fakeAuth is logged in as user, or answers err.
type fakeAuth struct {
	user login.User
	err  error
}

func (a fakeAuth) Who(*http.Request) (login.User, string, error) { return a.user, "tok", a.err }
func (fakeAuth) Start(w http.ResponseWriter, _ *http.Request)    { w.WriteHeader(http.StatusTeapot) }
func (fakeAuth) Callback(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }
func (fakeAuth) Logout(w http.ResponseWriter, _ *http.Request)   { w.WriteHeader(http.StatusTeapot) }

// fakeCluster hands every person the same fake client.
type fakeCluster struct{ c *kube.Client }

func (f fakeCluster) As(string) (*kube.Client, error) { return f.c, nil }

var ian = fakeAuth{user: login.User{RCID: "7776", Name: "Ian"}}

func listKinds() map[schema.GroupVersionResource]string {
	kinds := map[schema.GroupVersionResource]string{sandbox.Resource: "HeapSandboxList"}
	for gvr, list := range apps.Resources {
		kinds[gvr] = list
	}
	return kinds
}

// standIn is a chart source that always gives the stand-in chart.
type standIn struct{}

func (standIn) Chart(context.Context) (*appchart.Chart, error) { return appcharttest.Chart(), nil }

// readySandbox is u-7776, made and ready.
func readySandbox() runtime.Object {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "heap.recurse.com/v1alpha1",
		"kind":       "HeapSandbox",
		"metadata":   map[string]any{"name": "u-7776"},
		"status":     map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}},
	}}
}

func serve(auth web.Auth, c *kube.Client, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	web.NewServer(auth, fakeCluster{c}, standIn{}, nil).Handler().ServeHTTP(w, r)
	return w
}

func TestHome_ShowsTheLoginButtonToSomeoneNotLoggedIn(t *testing.T) {
	t.Parallel()
	w := serve(fakeAuth{err: login.ErrNotLoggedIn}, kubefake.New(listKinds(), nil), httptest.NewRequest("GET", "/", nil))
	if !strings.Contains(w.Body.String(), "Log in via Recurse") {
		t.Errorf("want the login button, got:\n%s", w.Body)
	}
}

func TestHome_OffersASandboxToSomeoneWithoutOne(t *testing.T) {
	t.Parallel()
	w := serve(ian, kubefake.New(listKinds(), nil), httptest.NewRequest("GET", "/", nil))
	if body := w.Body.String(); !strings.Contains(body, "Make my sandbox") || !strings.Contains(body, "u-7776") {
		t.Errorf("want the sandbox offer for u-7776, got:\n%s", body)
	}
}

func TestAPIApps_AnswersUnauthorizedWhenTheLoginHasExpired(t *testing.T) {
	t.Parallel()
	w := serve(fakeAuth{err: login.ErrLoginAgain}, kubefake.New(listKinds(), nil), httptest.NewRequest("GET", "/api/apps", nil))
	if w.Code != http.StatusUnauthorized {
		t.Errorf("want 401, got %d", w.Code)
	}
}

func TestLaunch_CreatesTheAppInTheUsersSandboxAndSaysSo(t *testing.T) {
	t.Parallel()
	c := kubefake.New(listKinds(), []runtime.Object{readySandbox()})
	form := url.Values{"name": {"hello"}, "image": {"docker.io/x/hello:1"}, "public": {"on"}}
	r := httptest.NewRequest("POST", "/apps", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := serve(ian, c, r)
	if loc := w.Header().Get("Location"); !strings.Contains(loc, "Launching+hello") {
		t.Errorf("want a redirect saying it's launching, got %d to %q", w.Code, loc)
	}
	list, err := apps.List(t.Context(), c, "u-7776")
	if err != nil || len(list) != 1 || list[0].Name != "hello" {
		t.Errorf("want hello in u-7776, got %v, %v", list, err)
	}
}

func TestKeep_SaysKeepItIsOffWithoutABot(t *testing.T) {
	t.Parallel()
	w := serve(ian, kubefake.New(listKinds(), []runtime.Object{readySandbox()}), httptest.NewRequest("POST", "/apps/hello/keep", nil))
	if loc := w.Header().Get("Location"); !strings.Contains(loc, "isn%27t+set+up") {
		t.Errorf("want a redirect saying Keep it isn't set up, got %q", loc)
	}
}
