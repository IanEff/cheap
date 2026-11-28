package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

var page = template.Must(template.ParseFS(templateFS, "templates/*.html"))

type server struct {
	auth *auth
	kube *kube
	gh   *github // nil when cHeap has no bot token: no Keep it
}

func newServer(a *auth, k *kube, gh *github) *server { return &server{auth: a, kube: k, gh: gh} }

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	static, _ := fs.Sub(staticFS, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /login", s.auth.login)
	mux.HandleFunc("GET /callback", s.auth.callback)
	mux.HandleFunc("POST /logout", s.auth.logout)
	mux.HandleFunc("GET /{$}", s.home)
	mux.HandleFunc("GET /api/apps", s.signedIn(s.apiApps))
	mux.HandleFunc("POST /sandbox", s.signedIn(s.makeSandbox))
	mux.HandleFunc("POST /apps", s.signedIn(s.launch))
	mux.HandleFunc("POST /apps/{name}/delete", s.signedIn(s.deleteApp))
	mux.HandleFunc("POST /apps/{name}/keep", s.signedIn(s.keep))
	mux.HandleFunc("GET /apps/{name}/logs", s.signedIn(s.logs))
	// Every form posts to the same origin; a cross-site POST is refused
	// before it reaches a handler.
	return http.NewCrossOriginProtection().Handler(securityHeaders(mux))
}

func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		h.ServeHTTP(w, r)
	})
}

// signedIn runs h with a cluster session as the logged-in user, or sends the
// browser to log in.
func (s *server) signedIn(h func(http.ResponseWriter, *http.Request, *as)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := s.client(r)
		if errors.Is(err, errLoginAgain) {
			if strings.HasPrefix(r.URL.Path, "/api/") {
				http.Error(w, err.Error(), http.StatusUnauthorized)
				return
			}
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		h(w, r, c)
	}
}

// client is a cluster client as the logged-in person, or errLoginAgain.
func (s *server) client(r *http.Request) (*as, error) {
	sess := s.auth.current(r)
	if sess == nil {
		return nil, errLoginAgain
	}
	tok, err := s.auth.token(r.Context(), sess)
	if err != nil {
		return nil, err
	}
	return s.kube.as(sess.user, tok)
}

type homeData struct {
	User         *user
	SandboxReady bool
	HasSandbox   bool
	Apps         []app
	CanKeep      bool
	Err          string
	Msg          string
	Error        string
}

func (s *server) home(w http.ResponseWriter, r *http.Request) {
	d := homeData{Err: r.URL.Query().Get("err"), Msg: r.URL.Query().Get("msg"), CanKeep: s.gh != nil}
	if sess := s.auth.current(r); sess != nil {
		u := sess.user
		d.User = &u
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		c, err := s.client(r)
		if errors.Is(err, errLoginAgain) {
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		if err == nil {
			d.HasSandbox, d.SandboxReady, err = c.sandbox(ctx)
		}
		if err == nil && d.SandboxReady {
			d.Apps, err = c.apps(ctx)
		}
		if err != nil {
			d.Error = apiMessage(err)
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := page.ExecuteTemplate(w, "index.html", d); err != nil {
		slog.Error("render", "err", err)
	}
}

func (s *server) apiApps(w http.ResponseWriter, r *http.Request, c *as) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	exists, ready, err := c.sandbox(ctx)
	var apps []app
	if err == nil && ready {
		apps, err = c.apps(ctx)
	}
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": apiMessage(err)})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"sandbox": exists, "sandboxReady": ready, "apps": apps, "canKeep": s.gh != nil})
}

func back(w http.ResponseWriter, r *http.Request, key, text string) {
	http.Redirect(w, r, "/?"+url.Values{key: {text}}.Encode(), http.StatusSeeOther)
}

func (s *server) makeSandbox(w http.ResponseWriter, r *http.Request, c *as) {
	if err := c.createSandbox(r.Context()); err != nil {
		back(w, r, "err", apiMessage(err))
		return
	}
	slog.Info("sandbox", "user", c.u.Username())
	back(w, r, "msg", "Your sandbox "+c.u.Sandbox()+" is on its way.")
}

func (s *server) launch(w http.ResponseWriter, r *http.Request, c *as) {
	req := launchRequest{
		Name:   strings.TrimSpace(r.FormValue("name")),
		Image:  strings.TrimSpace(r.FormValue("image")),
		Public: r.FormValue("public") == "on",
		Host:   strings.TrimSpace(r.FormValue("host")),
	}
	if p := strings.TrimSpace(r.FormValue("port")); p != "" {
		n, err := strconv.ParseInt(p, 10, 64)
		if err != nil {
			back(w, r, "err", "Port must be a number.")
			return
		}
		req.Port = n
	}
	if req.Name == "" || req.Image == "" {
		back(w, r, "err", "An app needs a name and an image.")
		return
	}
	if err := c.launch(r.Context(), req); err != nil {
		back(w, r, "err", apiMessage(err))
		return
	}
	slog.Info("launch", "user", c.u.Username(), "app", req.Name, "image", req.Image)
	back(w, r, "msg", "Launching "+req.Name+".")
}

func (s *server) deleteApp(w http.ResponseWriter, r *http.Request, c *as) {
	name := r.PathValue("name")
	if err := c.deleteApp(r.Context(), name); err != nil {
		back(w, r, "err", apiMessage(err))
		return
	}
	slog.Info("delete", "user", c.u.Username(), "app", name)
	back(w, r, "msg", "Deleted "+name+".")
}

// keep makes a sandbox app permanent: apps/<name>/app.yaml in heap-k8s, in a
// pull request the bot opens and merges. Argo CD then deploys app-<name>.
// The HeapApp is read with the user's own token, so only its owner can keep
// it; the sandbox copy keeps running until they delete it.
func (s *server) keep(w http.ResponseWriter, r *http.Request, c *as) {
	if s.gh == nil {
		back(w, r, "err", "Keep it isn't set up on this cHeap.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	a, err := c.app(ctx, r.PathValue("name"))
	if err != nil {
		back(w, r, "err", apiMessage(err))
		return
	}
	if a.Kept != "" {
		back(w, r, "msg", a.Name+" is already kept: "+a.Kept)
		return
	}
	hosts, err := s.gh.platformHosts(ctx)
	if err != nil {
		slog.Error("keep", "user", c.u.Username(), "app", a.Name, "err", err)
		back(w, r, "err", "Couldn't read heap-k8s: "+err.Error())
		return
	}
	if why := keepCheck(a, hosts); why != "" {
		back(w, r, "err", why)
		return
	}
	title := "feat(apps): keep " + a.Name + " from cHeap"
	body := fmt.Sprintf("Kept from cHeap by %s (%s), from their sandbox %s.\n\n"+
		"cHeap opened this pull request and merged it as the merge bot. Argo CD deploys it as `app-%s`, "+
		"from `charts/rc-app-template`.", c.u.Username(), c.u.Name, c.u.Sandbox(), a.Name)
	pr, err := s.gh.keep(ctx, a.Name, appYAML(c.u, a), title, body)
	switch {
	case errors.Is(err, errExists):
		back(w, r, "err", "heap-k8s already has an app called "+a.Name+". Relaunch it under another name to keep it.")
		return
	case pr == nil && err != nil:
		slog.Error("keep", "user", c.u.Username(), "app", a.Name, "err", err)
		back(w, r, "err", "Couldn't open the pull request: "+err.Error())
		return
	}
	if mErr := c.markKept(ctx, a.Name, pr.URL); mErr != nil {
		slog.Error("keep: mark", "user", c.u.Username(), "app", a.Name, "err", mErr)
	}
	if err != nil {
		slog.Error("keep: merge", "user", c.u.Username(), "app", a.Name, "pr", pr.URL, "err", err)
		back(w, r, "err", "Opened "+pr.URL+" but couldn't merge it ("+err.Error()+"). Anyone with write access to heap-k8s can merge it.")
		return
	}
	slog.Info("keep", "user", c.u.Username(), "app", a.Name, "pr", pr.URL)
	back(w, r, "msg", fmt.Sprintf("Kept %s: %s is merged. Argo CD deploys app-%s within a minute or so, at https://%s.k8s.cluster.recurse.com.",
		a.Name, pr.URL, a.Name, a.Name))
}

func (s *server) logs(w http.ResponseWriter, r *http.Request, c *as) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	text, err := c.logs(ctx, r.PathValue("name"), 200)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		text = apiMessage(err)
	}
	_, _ = w.Write([]byte(text))
}
