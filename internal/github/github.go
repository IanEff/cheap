// Package github is the merge bot: cHeap's one connection that acts as
// itself rather than as the logged-in person. It reads heap-k8s, and opens
// Keep it pull requests there and merges them. It merges only the pull
// requests it opened itself, each of which adds one new apps/<name>/ and
// nothing else.
package github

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

// Bot is a GitHub API client for one repository. [New] fills in the fields
// for GitHub itself; a test points BaseURL and HTTPClient at a fake.
type Bot struct {
	// BaseURL is GitHub's API, https://api.github.com.
	BaseURL string
	// Repo is owner/name: recursecenter/heap-k8s on Heap.
	Repo string
	// Branch is the branch Argo CD deploys, main.
	Branch     string
	Token      string
	HTTPClient *http.Client
}

// New returns a bot for repo on github.com, acting with token.
func New(token, repo string) *Bot {
	return &Bot{
		BaseURL:    "https://api.github.com",
		Repo:       repo,
		Branch:     "main",
		Token:      token,
		HTTPClient: &http.Client{Timeout: 20 * time.Second},
	}
}

// ErrAppExists is returned when apps/<name> is already in the repository.
var ErrAppExists = errors.New("app exists")

// APIError is a GitHub API error, with GitHub's own message.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string { return fmt.Sprintf("GitHub: %d %s", e.Status, e.Message) }

func isStatus(err error, status int) bool {
	var e *APIError
	return errors.As(err, &e) && e.Status == status
}

// call sends one API request. in, when not nil, is sent as JSON; out, when not
// nil, receives the JSON reply.
func (b *Bot) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		j, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(j)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(b.BaseURL, "/")+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+b.Token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "cheap")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := b.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &e)
		return &APIError{Status: resp.StatusCode, Message: e.Message}
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

func (b *Bot) repoPath(p string) string { return "/repos/" + b.Repo + p }

// file returns a file's contents on the bot's branch.
func (b *Bot) file(ctx context.Context, path string) ([]byte, error) {
	var f struct {
		Content string `json:"content"`
	}
	if err := b.call(ctx, http.MethodGet, b.repoPath("/contents/"+path+"?ref="+url.QueryEscape(b.Branch)), nil, &f); err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(strings.ReplaceAll(f.Content, "\n", ""))
}

// PlatformHosts are the names under the ingress domain that an app's
// directory can't take, read from charts/rc-app-template/platform.yaml so
// cHeap refuses exactly what the chart would.
func (b *Bot) PlatformHosts(ctx context.Context) ([]string, error) {
	data, err := b.file(ctx, "charts/rc-app-template/platform.yaml")
	if err != nil {
		return nil, err
	}
	var p struct {
		PlatformHosts []string `json:"platformHosts"`
	}
	if err := yaml.Unmarshal(data, &p); err != nil {
		return nil, fmt.Errorf("charts/rc-app-template/platform.yaml: %w", err)
	}
	return p.PlatformHosts, nil
}

// PR is a Keep it pull request.
type PR struct {
	Number int    `json:"number"`
	URL    string `json:"html_url"`
	Merged bool   `json:"-"`
}

// Keep adds apps/<name>/app.yaml on a new branch, opens a pull request for it
// and merges it. If apps/<name> exists it returns [ErrAppExists] and changes
// nothing. If the merge fails, the pull request stays open for a person to
// merge, and Keep returns it with the error.
func (b *Bot) Keep(ctx context.Context, name string, appYAML []byte, title, body string) (*PR, error) {
	dir := "apps/" + name
	switch err := b.call(ctx, http.MethodGet, b.repoPath("/contents/"+dir+"?ref="+url.QueryEscape(b.Branch)), nil, nil); {
	case err == nil:
		return nil, ErrAppExists
	case !isStatus(err, http.StatusNotFound):
		return nil, err
	}

	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := b.call(ctx, http.MethodGet, b.repoPath("/git/ref/heads/"+b.Branch), nil, &ref); err != nil {
		return nil, err
	}
	// The time keeps a retry after a failed attempt from colliding with
	// that attempt's branch.
	branch := fmt.Sprintf("cheap/keep-%s-%d", name, time.Now().Unix())
	if err := b.call(ctx, http.MethodPost, b.repoPath("/git/refs"),
		map[string]string{"ref": "refs/heads/" + branch, "sha": ref.Object.SHA}, nil); err != nil {
		return nil, err
	}
	// Without a sha, GitHub refuses to overwrite: a file that appeared since
	// the check above isn't clobbered.
	if err := b.call(ctx, http.MethodPut, b.repoPath("/contents/"+dir+"/app.yaml"), map[string]string{
		"message": title,
		"content": base64.StdEncoding.EncodeToString(appYAML),
		"branch":  branch,
	}, nil); err != nil {
		return nil, err
	}
	pr := &PR{}
	if err := b.call(ctx, http.MethodPost, b.repoPath("/pulls"), map[string]string{
		"title": title, "head": branch, "base": b.Branch, "body": body,
	}, pr); err != nil {
		return nil, err
	}
	return pr, b.merge(ctx, pr, branch)
}

// merge squash-merges pr and deletes its branch. GitHub works out whether a
// new pull request can merge in the background, and refuses a merge until it
// has, so merge tries for about ten seconds.
func (b *Bot) merge(ctx context.Context, pr *PR, branch string) error {
	var err error
	for try := 0; try < 6; try++ {
		if try > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(2 * time.Second):
			}
		}
		err = b.call(ctx, http.MethodPut, b.repoPath(fmt.Sprintf("/pulls/%d/merge", pr.Number)),
			map[string]string{"merge_method": "squash"}, nil)
		if err == nil {
			pr.Merged = true
			_ = b.call(ctx, http.MethodDelete, b.repoPath("/git/refs/heads/"+branch), nil, nil)
			return nil
		}
		if !isStatus(err, http.StatusMethodNotAllowed) && !isStatus(err, http.StatusConflict) {
			return err
		}
	}
	return err
}
