// Package keep is Keep it: the move of a sandbox app into heap-k8s, where
// Argo CD runs it for good as app-<name>.
//
// Everything a feature makes is a manifest that can go to one of two places:
// created in the sandbox with the person's token, or committed to
// apps/<name>/ with the merge bot's. Keep is the second. It gathers the
// app's files from the features that own them (apps' app.yaml; databases'
// Database for each database the app loads) and the bot commits them in one
// pull request. Data doesn't travel: a kept database starts empty.
package keep

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/IanEff/cheap/internal/appchart"
	"github.com/IanEff/cheap/internal/apps"
	"github.com/IanEff/cheap/internal/databases"
	"github.com/IanEff/cheap/internal/github"
	"github.com/IanEff/cheap/internal/kube"
	"github.com/IanEff/cheap/internal/login"
	"github.com/IanEff/cheap/internal/sandbox"
)

// Bot is what Keep needs from the merge bot; [github.Bot] is one.
type Bot interface {
	Keep(ctx context.Context, name string, files map[string][]byte, title, body string) (*github.PR, error)
}

// Refusal is an error written for the person keeping the app: its text goes
// on the page as it is.
type Refusal string

func (r Refusal) Error() string { return string(r) }

// Result is a kept app's pull request.
type Result struct {
	PR string
	// AlreadyKept is true when the app was kept before; PR is that
	// earlier pull request.
	AlreadyKept bool
	// Databases are the databases kept with the app, new and empty in
	// app-<name>.
	Databases []string
}

// Keep keeps u's app name. chart renders its app.yaml as Argo CD will, as
// apps/<name> in namespace app-<name>; if that works, the bot opens a pull
// request adding the file and merges it. Every error is a [Refusal]. When the
// merge fails, the pull request stays open for someone with write access, and
// Result names it.
func Keep(ctx context.Context, c *kube.Client, bot Bot, chart *appchart.Chart, u login.User, name string) (Result, error) {
	ns := sandbox.Name(u)
	a, err := apps.Get(ctx, c, ns, name)
	if err != nil {
		return Result{}, Refusal(kube.Message(err))
	}
	if a.Kept != "" {
		return Result{PR: a.Kept, AlreadyKept: true}, nil
	}
	appYAML, err := apps.Spec(ctx, c, ns, name)
	if err != nil {
		return Result{}, Refusal(kube.Message(err))
	}
	if _, err := chart.Render(appYAML, a.Name, "app-"+a.Name); err != nil {
		return Result{}, Refusal("heap-k8s's chart would refuse apps/" + a.Name + ": " + err.Error())
	}
	files, dbs, err := gather(ctx, c, ns, appYAML)
	if err != nil {
		return Result{}, Refusal(kube.Message(err))
	}
	title, body := pullRequest(u, a, dbs)
	pr, err := bot.Keep(ctx, a.Name, files, title, body)
	switch {
	case errors.Is(err, github.ErrAppExists):
		return Result{}, Refusal("heap-k8s already has an app called " + a.Name + ". Relaunch it under another name to keep it.")
	case pr == nil && err != nil:
		slog.Error("keep", "user", u.Username(), "app", a.Name, "err", err)
		return Result{}, Refusal("Couldn't open the pull request: " + err.Error())
	}
	if mErr := apps.MarkKept(ctx, c, ns, a.Name, pr.URL); mErr != nil {
		slog.Error("keep: mark", "user", u.Username(), "app", a.Name, "err", mErr)
	}
	if err != nil {
		slog.Error("keep: merge", "user", u.Username(), "app", a.Name, "pr", pr.URL, "err", err)
		return Result{PR: pr.URL, Databases: dbs}, Refusal("Opened " + pr.URL + " but couldn't merge it (" + err.Error() + "). Anyone with write access to heap-k8s can merge it.")
	}
	slog.Info("keep", "user", u.Username(), "app", a.Name, "pr", pr.URL, "databases", dbs)
	return Result{PR: pr.URL, Databases: dbs}, nil
}

// gather is what apps/<name>/ holds for an app: its app.yaml, and a
// database-<db>.yaml for each sandbox database whose Secret it loads. A
// Secret no feature made, cHeap can't carry; the kept app's owner makes it
// in app-<name>.
func gather(ctx context.Context, c *kube.Client, ns string, appYAML []byte) (map[string][]byte, []string, error) {
	files := map[string][]byte{"app.yaml": appYAML}
	secrets, err := apps.Secrets(appYAML)
	if err != nil {
		return nil, nil, err
	}
	var dbs []string
	for _, secret := range secrets {
		db, ok, err := databases.BySecret(ctx, c, ns, secret)
		if err != nil {
			return nil, nil, err
		}
		if ok {
			files["database-"+db.Name+".yaml"] = databases.ManifestYAML(db.Name, true)
			dbs = append(dbs, db.Name)
		}
	}
	return files, dbs, nil
}

// pullRequest is the title and body of the pull request that keeps a.
func pullRequest(u login.User, a apps.App, dbs []string) (title, body string) {
	title = "feat(apps): keep " + a.Name + " from cHeap"
	body = fmt.Sprintf("Kept from cHeap by %s (%s), from their sandbox %s.\n\n"+
		"cHeap opened this pull request and merged it as the merge bot. Argo CD deploys it as `app-%s`, "+
		"from `charts/rc-app-template`.", u.Username(), u.Name, sandbox.Name(u), a.Name)
	for _, db := range dbs {
		body += fmt.Sprintf("\n\n`database-%s.yaml` is a new, empty Postgres database, `app-%s-%s`, in place of the sandbox's. Nothing was copied from it.", db, a.Name, db)
	}
	return title, body
}
