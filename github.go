package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"sigs.k8s.io/yaml"
)

// github opens Keep it pull requests on heap-k8s and merges them, as the bot
// account whose token it holds. It is the merge bot for now: it merges only
// the pull requests it opened itself, each of which adds one new
// apps/<name>/app.yaml and nothing else.
type github struct {
	api   string // https://api.github.com
	repo  string // owner/name
	base  string // the branch Argo CD deploys, main
	token string
	http  *http.Client
}

func newGitHub(cfg config) *github {
	if cfg.GitHubToken == "" {
		return nil
	}
	return &github{
		api:   strings.TrimSuffix(cfg.GitHubAPI, "/"),
		repo:  cfg.GitHubRepo,
		base:  "main",
		token: cfg.GitHubToken,
		http:  &http.Client{Timeout: 20 * time.Second},
	}
}

// errExists is returned when apps/<name> is already in heap-k8s.
var errExists = errors.New("exists")

// ghError is a GitHub API error, with GitHub's own message.
type ghError struct {
	Status  int
	Message string
}

func (e *ghError) Error() string { return fmt.Sprintf("GitHub: %d %s", e.Status, e.Message) }

func isStatus(err error, status int) bool {
	var e *ghError
	return errors.As(err, &e) && e.Status == status
}

// call sends one API request. in, when not nil, is sent as JSON; out, when not
// nil, receives the JSON reply.
func (g *github) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, g.api+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+g.token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "cheap")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(b, &e)
		return &ghError{Status: resp.StatusCode, Message: e.Message}
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

// file returns a file's contents on the base branch.
func (g *github) file(ctx context.Context, path string) ([]byte, error) {
	var f struct {
		Content string `json:"content"`
	}
	if err := g.call(ctx, http.MethodGet, "/repos/"+g.repo+"/contents/"+path+"?ref="+url.QueryEscape(g.base), nil, &f); err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(strings.ReplaceAll(f.Content, "\n", ""))
}

// platformHosts are the names under the ingress domain that an app's
// directory can't take, read from charts/rc-app-template/platform.yaml so
// cHeap refuses exactly what the chart would.
func (g *github) platformHosts(ctx context.Context) ([]string, error) {
	b, err := g.file(ctx, "charts/rc-app-template/platform.yaml")
	if err != nil {
		return nil, err
	}
	var p struct {
		PlatformHosts []string `json:"platformHosts"`
	}
	if err := yaml.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("charts/rc-app-template/platform.yaml: %w", err)
	}
	return p.PlatformHosts, nil
}

// keptPR is a Keep it pull request.
type keptPR struct {
	Number int    `json:"number"`
	URL    string `json:"html_url"`
	Merged bool   `json:"-"`
}

// keep adds apps/<name>/app.yaml on a new branch, opens a pull request for it
// and merges it. If the merge fails, the pull request stays open for a person
// to merge, and keep returns it with the error.
func (g *github) keep(ctx context.Context, name string, appYAML []byte, title, body string) (*keptPR, error) {
	dir := "apps/" + name
	switch err := g.call(ctx, http.MethodGet, "/repos/"+g.repo+"/contents/"+dir+"?ref="+url.QueryEscape(g.base), nil, nil); {
	case err == nil:
		return nil, errExists
	case !isStatus(err, http.StatusNotFound):
		return nil, err
	}

	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := g.call(ctx, http.MethodGet, "/repos/"+g.repo+"/git/ref/heads/"+g.base, nil, &ref); err != nil {
		return nil, err
	}
	// The time keeps a retry after a failed attempt from colliding with
	// that attempt's branch.
	branch := fmt.Sprintf("cheap/keep-%s-%d", name, time.Now().Unix())
	if err := g.call(ctx, http.MethodPost, "/repos/"+g.repo+"/git/refs",
		map[string]string{"ref": "refs/heads/" + branch, "sha": ref.Object.SHA}, nil); err != nil {
		return nil, err
	}
	// Without a sha, GitHub refuses to overwrite: a file that appeared since
	// the check above isn't clobbered.
	if err := g.call(ctx, http.MethodPut, "/repos/"+g.repo+"/contents/"+dir+"/app.yaml", map[string]string{
		"message": title,
		"content": base64.StdEncoding.EncodeToString(appYAML),
		"branch":  branch,
	}, nil); err != nil {
		return nil, err
	}
	pr := &keptPR{}
	if err := g.call(ctx, http.MethodPost, "/repos/"+g.repo+"/pulls", map[string]string{
		"title": title, "head": branch, "base": g.base, "body": body,
	}, pr); err != nil {
		return nil, err
	}

	// GitHub works out whether a new pull request can merge in the
	// background, and refuses a merge until it has.
	var err error
	for try := 0; try < 6; try++ {
		if try > 0 {
			select {
			case <-ctx.Done():
				return pr, ctx.Err()
			case <-time.After(2 * time.Second):
			}
		}
		err = g.call(ctx, http.MethodPut, fmt.Sprintf("/repos/%s/pulls/%d/merge", g.repo, pr.Number),
			map[string]string{"merge_method": "squash"}, nil)
		if err == nil {
			pr.Merged = true
			_ = g.call(ctx, http.MethodDelete, "/repos/"+g.repo+"/git/refs/heads/"+branch, nil, nil)
			return pr, nil
		}
		if !isStatus(err, http.StatusMethodNotAllowed) && !isStatus(err, http.StatusConflict) {
			break
		}
	}
	return pr, err
}
