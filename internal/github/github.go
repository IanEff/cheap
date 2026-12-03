// Package github is the merge bot: cHeap's one connection that acts as
// itself rather than as the logged-in person. It reads heap-k8s, and opens
// Keep it pull requests there and merges them. It merges only the pull
// requests it opened itself, each of which adds one new apps/<name>/
// directory and nothing else.
package github

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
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

// tree is the bot's branch's whole tree, recursively.
func (b *Bot) tree(ctx context.Context) ([]treeEntry, error) {
	var t struct {
		Tree      []treeEntry `json:"tree"`
		Truncated bool        `json:"truncated"`
	}
	if err := b.call(ctx, http.MethodGet, b.repoPath("/git/trees/"+url.PathEscape(b.Branch)+"?recursive=1"), nil, &t); err != nil {
		return nil, err
	}
	if t.Truncated {
		return nil, errors.New("GitHub truncated the tree")
	}
	return t.Tree, nil
}

type treeEntry struct {
	Path string `json:"path"`
	Type string `json:"type"` // blob or tree
	SHA  string `json:"sha"`
}

// DirVersion is the git tree hash of the directory dir on the bot's branch.
// It changes whenever anything in dir does.
func (b *Bot) DirVersion(ctx context.Context, dir string) (string, error) {
	entries, err := b.tree(ctx)
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if e.Path == dir && e.Type == "tree" {
			return e.SHA, nil
		}
	}
	return "", fmt.Errorf("%s has no directory %s", b.Repo, dir)
}

// Dir reads every file under dir on the bot's branch, by path relative to
// dir, and dir's version, as [Bot.DirVersion] gives it.
func (b *Bot) Dir(ctx context.Context, dir string) (string, map[string][]byte, error) {
	entries, err := b.tree(ctx)
	if err != nil {
		return "", nil, err
	}
	var version string
	files := map[string][]byte{}
	for _, e := range entries {
		switch {
		case e.Path == dir && e.Type == "tree":
			version = e.SHA
		case e.Type == "blob" && strings.HasPrefix(e.Path, dir+"/"):
			var blob struct {
				Content string `json:"content"`
			}
			if err := b.call(ctx, http.MethodGet, b.repoPath("/git/blobs/"+e.SHA), nil, &blob); err != nil {
				return "", nil, err
			}
			data, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(blob.Content, "\n", ""))
			if err != nil {
				return "", nil, fmt.Errorf("%s: %w", e.Path, err)
			}
			files[strings.TrimPrefix(e.Path, dir+"/")] = data
		}
	}
	if version == "" {
		return "", nil, fmt.Errorf("%s has no directory %s", b.Repo, dir)
	}
	return version, files, nil
}

// PR is a Keep it pull request.
type PR struct {
	Number int    `json:"number"`
	URL    string `json:"html_url"`
	Merged bool   `json:"-"`
}

// Keep adds files to a new directory apps/<name>/ on a new branch, by name
// within the directory, opens a pull request for it and merges it. If
// apps/<name> exists it returns [ErrAppExists] and changes nothing. If the
// merge fails, the pull request stays open for a person to merge, and Keep
// returns it with the error.
func (b *Bot) Keep(ctx context.Context, name string, files map[string][]byte, title, body string) (*PR, error) {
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
	// One commit per file; the merge squashes them. Without a sha, GitHub
	// refuses to overwrite: a file that appeared since the check above isn't
	// clobbered.
	for _, file := range slices.Sorted(maps.Keys(files)) {
		if err := b.call(ctx, http.MethodPut, b.repoPath("/contents/"+dir+"/"+file), map[string]string{
			"message": title,
			"content": base64.StdEncoding.EncodeToString(files[file]),
			"branch":  branch,
		}, nil); err != nil {
			return nil, err
		}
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
