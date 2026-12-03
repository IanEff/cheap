// Package cheap is cHeap, the launch page for Heap, RC's community
// Kubernetes cluster. A Recurser logs in through batchmate.id, makes their
// sandbox namespace, launches containers as HeapApps and watches them come
// up.
//
// cHeap has no rights in the cluster. Every Kubernetes call it makes carries
// the logged-in Recurser's own id token, so the cluster's RBAC and admission
// policies decide what each person may do, exactly as for kubectl.
package cheap

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/IanEff/cheap/internal/appchart"
	"github.com/IanEff/cheap/internal/github"
	"github.com/IanEff/cheap/internal/keep"
	"github.com/IanEff/cheap/internal/kube"
	"github.com/IanEff/cheap/internal/login"
	"github.com/IanEff/cheap/internal/web"
)

// Config is everything cHeap reads from its environment.
type Config struct {
	// URL is where browsers reach cHeap; the OIDC redirect is URL + "/callback".
	URL *url.URL
	// Listen is the address the HTTP server binds.
	Listen string
	// Issuer is the OIDC issuer, https://batchmate.id on Heap.
	Issuer       string
	ClientID     string
	ClientSecret string
	// GitHubToken is the merge bot's token. Without it there is no Keep it.
	GitHubToken string
	// GitHubRepo is heap-k8s, owner/name; GitHubAPI is GitHub's API.
	GitHubRepo string
	GitHubAPI  string
	// ChartDir, if set, is a directory holding heap-k8s's
	// charts/rc-app-template. Without it cHeap reads the chart from
	// heap-k8s through the bot.
	ChartDir string
}

// ConfigFromEnv reads cHeap's settings through getenv, which is [os.Getenv]
// in cHeap and a map in tests. The README lists each variable and its
// default.
func ConfigFromEnv(getenv func(string) string) (Config, error) {
	get := func(k, def string) string {
		if v := getenv(k); v != "" {
			return v
		}
		return def
	}
	c := Config{
		Listen:       get("CHEAP_LISTEN", ":8090"),
		Issuer:       get("CHEAP_ISSUER", "https://batchmate.id"),
		ClientID:     getenv("CHEAP_OIDC_CLIENT_ID"),
		ClientSecret: getenv("CHEAP_OIDC_CLIENT_SECRET"),
		GitHubToken:  getenv("CHEAP_GITHUB_TOKEN"),
		GitHubRepo:   get("CHEAP_GITHUB_REPO", "recursecenter/heap-k8s"),
		GitHubAPI:    get("CHEAP_GITHUB_API", "https://api.github.com"),
		ChartDir:     getenv("CHEAP_CHART_DIR"),
	}
	raw := get("CHEAP_URL", "http://localhost:8090")
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return c, fmt.Errorf("CHEAP_URL %q is not an absolute URL", raw)
	}
	c.URL = u
	if c.ClientID == "" || c.ClientSecret == "" {
		return c, errors.New("CHEAP_OIDC_CLIENT_ID and CHEAP_OIDC_CLIENT_SECRET must both be set")
	}
	return c, nil
}

// Run serves cHeap until ctx is done, then shuts the server down.
func Run(ctx context.Context, cfg Config) error {
	l, err := login.New(ctx, login.Config{
		Issuer:       cfg.Issuer,
		ClientID:     cfg.ClientID,
		ClientSecret: cfg.ClientSecret,
		URL:          cfg.URL,
	})
	if err != nil {
		return err
	}
	cluster, err := kube.FindCluster()
	if err != nil {
		return err
	}
	// Nil interfaces, never a nil pointer in one: no token, no Keep it; no
	// chart, no launching.
	var bot keep.Bot
	var charts appchart.Source
	if cfg.GitHubToken != "" {
		b := github.New(cfg.GitHubToken, cfg.GitHubRepo)
		b.BaseURL = cfg.GitHubAPI
		bot = b
		charts = &appchart.FromRepo{Repo: b, Every: 5 * time.Minute}
	}
	if cfg.ChartDir != "" {
		charts = appchart.FromDir(cfg.ChartDir)
	}
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           web.NewServer(l, cluster, charts, bot).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	slog.Info("cheap listening", "addr", cfg.Listen, "url", cfg.URL.String(), "issuer", cfg.Issuer, "keep", bot != nil, "repo", cfg.GitHubRepo, "chart", chartFrom(cfg))
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// chartFrom says where cHeap reads the chart, for the log.
func chartFrom(cfg Config) string {
	switch {
	case cfg.ChartDir != "":
		return cfg.ChartDir
	case cfg.GitHubToken != "":
		return cfg.GitHubRepo
	}
	return "none: no launching"
}
