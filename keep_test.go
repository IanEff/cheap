package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

var ian = user{RCID: "7776", Name: "Ian"}

func TestKeepCheck(t *testing.T) {
	hosts := []string{"argocd", "cheap"}
	ok := app{Name: "hello", Image: "docker.io/nginxinc/nginx-unprivileged:1.27-alpine"}
	if why := keepCheck(ok, hosts); why != "" {
		t.Fatalf("hello refused: %s", why)
	}
	for _, tc := range []struct {
		name string
		a    app
		want string
	}{
		{"digit first", app{Name: "1hello", Image: ok.Image}, "can't be an app's name"},
		{"too long", app{Name: strings.Repeat("a", 33), Image: ok.Image}, "can't be an app's name"},
		{"platform host", app{Name: "cheap", Image: ok.Image}, "belongs to the platform"},
		{"no registry", app{Name: "hello", Image: "nginx:1.27"}, "has a part missing"},
		{"no tag", app{Name: "hello", Image: "docker.io/library/nginx"}, "has a part missing"},
		{"latest", app{Name: "hello", Image: "docker.io/library/nginx:latest"}, ":latest"},
	} {
		if why := keepCheck(tc.a, hosts); !strings.Contains(why, tc.want) {
			t.Errorf("%s: got %q, want it to say %q", tc.name, why, tc.want)
		}
	}
}

func TestAppYAML(t *testing.T) {
	got := string(appYAML(ian, app{Name: "hello", Image: "docker.io/nginxinc/nginx-unprivileged:1.27-alpine", Public: true}))
	want := `# Kept from cHeap by rc:7776 (Ian), from u-7776/hello.
# The other fields, and their defaults, are in apps/_template/app.yaml.
owners:
  - "rc:7776"
containers:
  hello:
    image: "docker.io/nginxinc/nginx-unprivileged:1.27-alpine"
    ports:
      http: 8080
    access: rc_public_url
`
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	private := string(appYAML(ian, app{Name: "worker", Image: "ghcr.io/x/y:1", Port: 9000}))
	if strings.Contains(private, "access") || !strings.Contains(private, "http: 9000") {
		t.Errorf("private app on 9000:\n%s", private)
	}
}

// fakeGitHub answers the calls keep makes, and records them.
type fakeGitHub struct {
	mu        sync.Mutex
	calls     []string
	dirExists bool
	mergeFail int // 405s before the merge succeeds; -1 always fails
	file      []byte
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	if r.Header.Get("Authorization") != "Bearer tok" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	p := strings.TrimPrefix(r.URL.Path, "/repos/rc/heap-k8s")
	switch {
	case r.Method == "GET" && p == "/contents/apps/hello":
		if f.dirExists {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"Not Found"}`))
	case r.Method == "GET" && p == "/git/ref/heads/main":
		_, _ = w.Write([]byte(`{"object":{"sha":"abc"}}`))
	case r.Method == "POST" && p == "/git/refs":
		w.WriteHeader(http.StatusCreated)
	case r.Method == "PUT" && p == "/contents/apps/hello/app.yaml":
		var in struct{ Content, Branch string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.file, _ = base64.StdEncoding.DecodeString(in.Content)
		w.WriteHeader(http.StatusCreated)
	case r.Method == "POST" && p == "/pulls":
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"number":7,"html_url":"https://github.com/rc/heap-k8s/pull/7"}`))
	case r.Method == "PUT" && p == "/pulls/7/merge":
		if f.mergeFail != 0 {
			if f.mergeFail > 0 {
				f.mergeFail--
			}
			w.WriteHeader(http.StatusMethodNotAllowed)
			_, _ = w.Write([]byte(`{"message":"Pull Request is not mergeable"}`))
			return
		}
		_, _ = w.Write([]byte(`{"merged":true}`))
	case r.Method == "DELETE" && strings.HasPrefix(p, "/git/refs/heads/cheap/keep-hello-"):
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusTeapot)
	}
}

func newFake(t *testing.T, f *fakeGitHub) *github {
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return &github{api: srv.URL, repo: "rc/heap-k8s", base: "main", token: "tok", http: srv.Client()}
}

func TestKeepOpensAndMerges(t *testing.T) {
	f := &fakeGitHub{mergeFail: 1}
	g := newFake(t, f)
	pr, err := g.keep(context.Background(), "hello", []byte("owners: []\n"), "t", "b")
	if err != nil {
		t.Fatal(err)
	}
	if !pr.Merged || pr.Number != 7 || string(f.file) != "owners: []\n" {
		t.Errorf("pr %+v, file %q", pr, f.file)
	}
	last := f.calls[len(f.calls)-1]
	if !strings.HasPrefix(last, "DELETE ") {
		t.Errorf("branch not deleted after merge; last call %s", last)
	}
}

func TestKeepRefusesExistingApp(t *testing.T) {
	f := &fakeGitHub{dirExists: true}
	g := newFake(t, f)
	if _, err := g.keep(context.Background(), "hello", nil, "t", "b"); !errors.Is(err, errExists) {
		t.Fatalf("got %v, want errExists", err)
	}
	if len(f.calls) != 1 {
		t.Errorf("made %d calls, want only the check: %v", len(f.calls), f.calls)
	}
}

func TestKeepLeavesPROpenWhenMergeFails(t *testing.T) {
	if testing.Short() {
		t.Skip("waits through the merge retries")
	}
	f := &fakeGitHub{mergeFail: -1}
	g := newFake(t, f)
	pr, err := g.keep(context.Background(), "hello", []byte("x"), "t", "b")
	if err == nil || pr == nil || pr.Merged || pr.URL == "" {
		t.Fatalf("pr %+v, err %v: want the open PR and an error", pr, err)
	}
}
