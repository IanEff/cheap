package mergebot_test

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

	"github.com/IanEff/cheap/internal/mergebot"
)

// fakeGitHub answers the calls a Keep makes, and records them. It's an
// http.RoundTripper, so the bot reaches it without a network and its retry
// waits can run on synctest's fake clock.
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
	case r.Method == "GET" && p == "/contents/charts/rc-app-template/platform.yaml":
		content := base64.StdEncoding.EncodeToString([]byte("platformHosts:\n  - argocd\n  - cheap\n"))
		_ = json.NewEncoder(w).Encode(map[string]string{"content": content})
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

func (f *fakeGitHub) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	f.ServeHTTP(rec, r)
	return rec.Result(), nil
}

// newBot returns a bot for rc/heap-k8s that talks to f.
func newBot(f *fakeGitHub) *mergebot.Bot {
	bot := mergebot.New("tok", "rc/heap-k8s")
	bot.BaseURL = "https://github.test"
	bot.HTTPClient = &http.Client{Transport: f}
	return bot
}

func TestPlatformHosts_ReadsTheChartsPlatformFile(t *testing.T) {
	t.Parallel()
	got, err := newBot(&fakeGitHub{}).PlatformHosts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{"argocd", "cheap"}, got); diff != "" {
		t.Error(diff)
	}
}

func TestKeep_CommitsTheFileThenMergesAndDeletesTheBranchOnceGitHubAllows(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{mergeFail: 1}
	var pr *mergebot.PR
	var err error
	synctest.Test(t, func(t *testing.T) {
		pr, err = newBot(f).Keep(t.Context(), "hello", []byte("owners: []\n"), "t", "b")
	})
	if err != nil {
		t.Fatal(err)
	}
	want := mergebot.PR{Number: 7, URL: "https://github.com/rc/heap-k8s/pull/7", Merged: true}
	if diff := cmp.Diff(want, *pr); diff != "" {
		t.Error(diff)
	}
	if got := string(f.file); got != "owners: []\n" {
		t.Errorf("want the app.yaml committed as given, got %q", got)
	}
	if last := f.calls[len(f.calls)-1]; !strings.HasPrefix(last, "DELETE ") {
		t.Errorf("want the branch deleted last, got %s", last)
	}
}

func TestKeep_ReturnsErrAppExistsAndWritesNothingWhenTheAppIsInTheRepo(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{dirExists: true}
	_, err := newBot(f).Keep(t.Context(), "hello", nil, "t", "b")
	if !errors.Is(err, mergebot.ErrAppExists) {
		t.Fatalf("want ErrAppExists, got %v", err)
	}
	if want := []string{"GET /repos/rc/heap-k8s/contents/apps/hello"}; !slices.Equal(want, f.calls) {
		t.Errorf("want only the check, got %v", f.calls)
	}
}

func TestKeep_ReturnsTheOpenPRWithAnErrorWhenGitHubNeverAllowsTheMerge(t *testing.T) {
	t.Parallel()
	var pr *mergebot.PR
	var err error
	synctest.Test(t, func(t *testing.T) {
		pr, err = newBot(&fakeGitHub{mergeFail: -1}).Keep(t.Context(), "hello", []byte("x"), "t", "b")
	})
	if err == nil {
		t.Fatal("want an error, got nil")
	}
	if pr == nil || pr.Merged || pr.URL == "" {
		t.Errorf("want the open, unmerged PR, got %+v", pr)
	}
}
