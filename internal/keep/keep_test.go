package keep_test

import (
	"context"
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/IanEff/cheap/internal/appchart/appcharttest"
	"github.com/IanEff/cheap/internal/apps"
	"github.com/IanEff/cheap/internal/databases"
	"github.com/IanEff/cheap/internal/github"
	"github.com/IanEff/cheap/internal/keep"
	"github.com/IanEff/cheap/internal/kube"
	"github.com/IanEff/cheap/internal/kube/kubefake"
	"github.com/IanEff/cheap/internal/login"
)

var ian = login.User{RCID: "7776", Name: "Ian"}

// fakeBot records what Keep asks the merge bot for.
type fakeBot struct {
	committed map[string]map[string]string // app name to its files
	mergeErr  error
}

func (b *fakeBot) Keep(_ context.Context, name string, files map[string][]byte, _, _ string) (*github.PR, error) {
	if b.committed == nil {
		b.committed = map[string]map[string]string{}
	}
	b.committed[name] = map[string]string{}
	for f, data := range files {
		b.committed[name][f] = string(data)
	}
	return &github.PR{Number: 7, URL: "https://github.com/rc/heap-k8s/pull/7", Merged: b.mergeErr == nil}, b.mergeErr
}

// sandboxWith is a client whose u-7776 holds the app req, launched by Ian.
func sandboxWith(t *testing.T, req apps.Request) *kube.Client {
	t.Helper()
	kinds := maps.Clone(apps.Resources)
	maps.Copy(kinds, databases.Resources)
	c := kubefake.New(kinds, nil)
	if err := apps.Launch(t.Context(), c, appcharttest.Chart(), "u-7776", ian, req); err != nil {
		t.Fatal(err)
	}
	return c
}

var hello = apps.Request{Name: "hello", Image: "docker.io/x/hello:1", Public: true}

func TestKeep_CommitsTheAppAndMarksItKept(t *testing.T) {
	t.Parallel()
	c, bot := sandboxWith(t, hello), &fakeBot{}
	res, err := keep.Keep(t.Context(), c, bot, appcharttest.Chart(), ian, "hello")
	if err != nil {
		t.Fatal(err)
	}
	if res.PR != "https://github.com/rc/heap-k8s/pull/7" || res.AlreadyKept {
		t.Errorf("want the new PR, got %+v", res)
	}
	want := map[string]string{"app.yaml": string(apps.AppYAML(ian, "u-7776", hello))}
	if diff := cmp.Diff(want, bot.committed["hello"]); diff != "" {
		t.Errorf("want only the sandbox's own app.yaml committed: %s", diff)
	}
	a, err := apps.Get(t.Context(), c, "u-7776", "hello")
	if err != nil {
		t.Fatal(err)
	}
	if a.Kept != res.PR {
		t.Errorf("want the app marked kept by %s, got %q", res.PR, a.Kept)
	}
}

func TestKeep_RefusesAnAppTheChartWouldRefuseInHeapK8sWithoutCommittingAnything(t *testing.T) {
	t.Parallel()
	bot := &fakeBot{}
	// Fine in the sandbox at cheap-u-7776, but as apps/cheap it would take
	// the platform's cheap.k8s.cluster.recurse.com.
	c := sandboxWith(t, apps.Request{Name: "cheap", Image: "docker.io/x/cheap:1", Public: true})
	_, err := keep.Keep(t.Context(), c, bot, appcharttest.Chart(), ian, "cheap")
	var refusal keep.Refusal
	if !errors.As(err, &refusal) || !strings.Contains(err.Error(), "belongs to the platform") {
		t.Errorf("want the chart's refusal, got %v", err)
	}
	if len(bot.committed) != 0 {
		t.Errorf("want nothing committed, got %v", bot.committed)
	}
}

func TestKeep_ReturnsTheEarlierPRForAnAppAlreadyKept(t *testing.T) {
	t.Parallel()
	bot := &fakeBot{}
	c := sandboxWith(t, hello)
	if err := apps.MarkKept(t.Context(), c, "u-7776", "hello", "https://example/pr/1"); err != nil {
		t.Fatal(err)
	}
	res, err := keep.Keep(t.Context(), c, bot, appcharttest.Chart(), ian, "hello")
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
	res, err := keep.Keep(t.Context(), sandboxWith(t, hello), bot, appcharttest.Chart(), ian, "hello")
	if err == nil || !strings.Contains(err.Error(), "Anyone with write access") {
		t.Errorf("want a refusal saying who can merge it, got %v", err)
	}
	if res.PR == "" {
		t.Error("want the open PR in the result")
	}
}

func TestKeep_CarriesTheAppsDatabaseAsANewProtectedOne(t *testing.T) {
	t.Parallel()
	withDB := hello
	withDB.Secrets = []string{databases.SecretName("mydb")}
	c, bot := sandboxWith(t, withDB), &fakeBot{}
	if err := databases.Create(t.Context(), c, "u-7776", "mydb", false); err != nil {
		t.Fatal(err)
	}
	res, err := keep.Keep(t.Context(), c, bot, appcharttest.Chart(), ian, "hello")
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{"mydb"}, res.Databases); diff != "" {
		t.Errorf("databases: %s", diff)
	}
	want := string(databases.ManifestYAML("mydb", true))
	if got := bot.committed["hello"]["database-mydb.yaml"]; got != want {
		t.Errorf("want database-mydb.yaml protected, as databases.Manifest has it, got:\n%s", got)
	}
}
