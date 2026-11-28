// Command cheap is cHeap, the launch page for Heap, RC's community Kubernetes
// cluster. A Recurser logs in through batchmate.id, makes their sandbox
// namespace, launches containers as HeapApps and watches them come up.
//
// cHeap has no rights in the cluster. Every Kubernetes call it makes carries
// the logged-in Recurser's own id token, so the cluster's RBAC and admission
// policies decide what each person may do, exactly as for kubectl.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// config is everything cHeap reads from its environment.
type config struct {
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
}

func loadConfig() (config, error) {
	get := func(k, def string) string {
		if v := os.Getenv(k); v != "" {
			return v
		}
		return def
	}
	c := config{
		Listen:       get("CHEAP_LISTEN", ":8090"),
		Issuer:       get("CHEAP_ISSUER", "https://batchmate.id"),
		ClientID:     os.Getenv("CHEAP_OIDC_CLIENT_ID"),
		ClientSecret: os.Getenv("CHEAP_OIDC_CLIENT_SECRET"),
		GitHubToken:  os.Getenv("CHEAP_GITHUB_TOKEN"),
		GitHubRepo:   get("CHEAP_GITHUB_REPO", "recursecenter/heap-k8s"),
		GitHubAPI:    get("CHEAP_GITHUB_API", "https://api.github.com"),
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

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if err := run(); err != nil {
		slog.Error("cheap stopped", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	auth, err := newAuth(ctx, cfg)
	if err != nil {
		return err
	}
	kube, err := newKube()
	if err != nil {
		return err
	}
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           newServer(auth, kube, newGitHub(cfg)).routes(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	slog.Info("cheap listening", "addr", cfg.Listen, "url", cfg.URL.String(), "issuer", cfg.Issuer, "keep", cfg.GitHubToken != "", "repo", cfg.GitHubRepo)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
