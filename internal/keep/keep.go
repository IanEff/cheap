// Package keep is Keep it: the move of a sandbox app into heap-k8s, where
// Argo CD runs it for good as app-<name>. A sandbox app is an app.yaml, so
// keeping it commits the same file. Keep reads the app with the person's own
// token, so only its owner can keep it, and commits it with the merge bot's,
// which is the one thing cHeap does as itself.
package keep

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/IanEff/cheap/internal/appchart"
	"github.com/IanEff/cheap/internal/apps"
	"github.com/IanEff/cheap/internal/github"
	"github.com/IanEff/cheap/internal/kube"
	"github.com/IanEff/cheap/internal/login"
	"github.com/IanEff/cheap/internal/sandbox"
)

// Bot is what Keep needs from the merge bot; [github.Bot] is one.
type Bot interface {
	Keep(ctx context.Context, name string, appYAML []byte, title, body string) (*github.PR, error)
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
	title, body := pullRequest(u, a)
	pr, err := bot.Keep(ctx, a.Name, appYAML, title, body)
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
		return Result{PR: pr.URL}, Refusal("Opened " + pr.URL + " but couldn't merge it (" + err.Error() + "). Anyone with write access to heap-k8s can merge it.")
	}
	slog.Info("keep", "user", u.Username(), "app", a.Name, "pr", pr.URL)
	return Result{PR: pr.URL}, nil
}

// pullRequest is the title and body of the pull request that keeps a.
func pullRequest(u login.User, a apps.App) (title, body string) {
	title = "feat(apps): keep " + a.Name + " from cHeap"
	body = fmt.Sprintf("Kept from cHeap by %s (%s), from their sandbox %s.\n\n"+
		"cHeap opened this pull request and merged it as the merge bot. Argo CD deploys it as `app-%s`, "+
		"from `charts/rc-app-template`.", u.Username(), u.Name, sandbox.Name(u), a.Name)
	return title, body
}
