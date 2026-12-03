package github_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/google/go-cmp/cmp"

	"github.com/IanEff/cheap/internal/github"
)

// fakeGitHub answers the calls a Keep makes, and records them. It's an
// http.RoundTripper, so the bot reaches it without a network and its retry
// waits can run on synctest's fake clock.
type fakeGitHub struct {
	mu        sync.Mutex
	calls     []string
	dirExists bool
	mergeFail int               // 405s before the merge succeeds; -1 always fails
	files     map[string]string // committed, by name in apps/hello/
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
	case r.Method == "GET" && p == "/git/trees/main" && r.URL.Query().Get("recursive") == "1":
		_, _ = w.Write([]byte(`{"truncated":false,"tree":[
			{"path":"charts","type":"tree","sha":"t0"},
			{"path":"charts/rc-app-template","type":"tree","sha":"t1"},
			{"path":"charts/rc-app-template/Chart.yaml","type":"blob","sha":"b1"},
			{"path":"charts/rc-app-template/templates","type":"tree","sha":"t2"},
			{"path":"charts/rc-app-template/templates/service.yaml","type":"blob","sha":"b2"},
			{"path":"charts/project/Chart.yaml","type":"blob","sha":"b3"}]}`))
	case r.Method == "GET" && strings.HasPrefix(p, "/git/blobs/"):
		content := map[string]string{"b1": "name: rc-app-template\n", "b2": "kind: Service\n"}[strings.TrimPrefix(p, "/git/blobs/")]
		_ = json.NewEncoder(w).Encode(map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(content)), "encoding": "base64"})
	case r.Method == "GET" && p == "/git/ref/heads/main":
		_, _ = w.Write([]byte(`{"object":{"sha":"abc"}}`))
	case r.Method == "POST" && p == "/git/refs":
		w.WriteHeader(http.StatusCreated)
	case r.Method == "PUT" && strings.HasPrefix(p, "/contents/apps/hello/"):
		var in struct{ Content, Branch string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		data, _ := base64.StdEncoding.DecodeString(in.Content)
		if f.files == nil {
			f.files = map[string]string{}
		}
		f.files[strings.TrimPrefix(p, "/contents/apps/hello/")] = string(data)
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

func (f *fakeGitHub) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	f.ServeHTTP(rec, r)
	return rec.Result(), nil
}

// newBot returns a bot for rc/heap-k8s that talks to f.
func newBot(f *fakeGitHub) *github.Bot {
	bot := github.New("tok", "rc/heap-k8s")
	bot.BaseURL = "https://github.test"
	bot.HTTPClient = &http.Client{Transport: f}
	return bot
}

func TestDir_ReadsEveryFileUnderTheDirectoryAndItsTreeHash(t *testing.T) {
	t.Parallel()
	version, files, err := newBot(&fakeGitHub{}).Dir(t.Context(), "charts/rc-app-template")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"Chart.yaml": "name: rc-app-template\n", "templates/service.yaml": "kind: Service\n"}
	got := map[string]string{}
	for name, data := range files {
		got[name] = string(data)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Error(diff)
	}
	if version != "t1" {
		t.Errorf("want the directory's tree hash t1, got %q", version)
	}
}

func TestDirVersion_IsTheDirectorysTreeHash(t *testing.T) {
	t.Parallel()
	got, err := newBot(&fakeGitHub{}).DirVersion(t.Context(), "charts/rc-app-template")
	if err != nil || got != "t1" {
		t.Errorf("want t1, got %q, %v", got, err)
	}
}

func TestKeep_CommitsEveryFileThenMergesAndDeletesTheBranchOnceGitHubAllows(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{mergeFail: 1}
	var pr *github.PR
	var err error
	synctest.Test(t, func(t *testing.T) {
		files := map[string][]byte{"app.yaml": []byte("owners: []\n"), "database-db.yaml": []byte("kind: Database\n")}
		pr, err = newBot(f).Keep(t.Context(), "hello", files, "t", "b")
	})
	if err != nil {
		t.Fatal(err)
	}
	want := github.PR{Number: 7, URL: "https://github.com/rc/heap-k8s/pull/7", Merged: true}
	if diff := cmp.Diff(want, *pr); diff != "" {
		t.Error(diff)
	}
	if diff := cmp.Diff(map[string]string{"app.yaml": "owners: []\n", "database-db.yaml": "kind: Database\n"}, f.files); diff != "" {
		t.Errorf("want every file committed as given: %s", diff)
	}
	if last := f.calls[len(f.calls)-1]; !strings.HasPrefix(last, "DELETE ") {
		t.Errorf("want the branch deleted last, got %s", last)
	}
}

func TestKeep_ReturnsErrAppExistsAndWritesNothingWhenTheAppIsInTheRepo(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{dirExists: true}
	_, err := newBot(f).Keep(t.Context(), "hello", map[string][]byte{"app.yaml": nil}, "t", "b")
	if !errors.Is(err, github.ErrAppExists) {
		t.Fatalf("want ErrAppExists, got %v", err)
	}
	if want := []string{"GET /repos/rc/heap-k8s/contents/apps/hello"}; !slices.Equal(want, f.calls) {
		t.Errorf("want only the check, got %v", f.calls)
	}
}

func TestKeep_ReturnsTheOpenPRWithAnErrorWhenGitHubNeverAllowsTheMerge(t *testing.T) {
	t.Parallel()
	var pr *github.PR
	var err error
	synctest.Test(t, func(t *testing.T) {
		pr, err = newBot(&fakeGitHub{mergeFail: -1}).Keep(t.Context(), "hello", map[string][]byte{"app.yaml": []byte("x")}, "t", "b")
	})
	if err == nil {
		t.Fatal("want an error, got nil")
	}
	if pr == nil || pr.Merged || pr.URL == "" {
		t.Errorf("want the open, unmerged PR, got %+v", pr)
	}
}
