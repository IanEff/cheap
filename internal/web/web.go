// Package web is cHeap's page, the forms it posts and the JSON it polls.
// Every handler that touches the cluster does so as the logged-in person,
// through [heap.Client].
package web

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

	"github.com/IanEff/cheap/internal/heap"
	"github.com/IanEff/cheap/internal/keep"
	"github.com/IanEff/cheap/internal/login"
	"github.com/IanEff/cheap/internal/mergebot"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

var page = template.Must(template.ParseFS(templateFS, "templates/*.html"))

// Server is cHeap's web front end.
type Server struct {
	login   *login.Login
	cluster *heap.Cluster
	bot     *mergebot.Bot // nil when cHeap has no bot token: no Keep it
}

// NewServer returns a server that logs people in with l and reaches the
// cluster as them through c. With bot nil, there's no Keep it.
func NewServer(l *login.Login, c *heap.Cluster, bot *mergebot.Bot) *Server {
	return &Server{login: l, cluster: c, bot: bot}
}

// Handler is every route, with cross-origin protection and cHeap's security
// headers.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	static, _ := fs.Sub(staticFS, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /login", s.login.Start)
	mux.HandleFunc("GET /callback", s.login.Callback)
	mux.HandleFunc("POST /logout", s.login.Logout)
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

// signedIn runs h with a cluster client as the logged-in user, or sends the
// browser to log in.
func (s *Server) signedIn(h func(http.ResponseWriter, *http.Request, *heap.Client)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := s.client(r)
		if errors.Is(err, login.ErrLoginAgain) {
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

// client is a cluster client as the logged-in person, or
// [login.ErrLoginAgain].
func (s *Server) client(r *http.Request) (*heap.Client, error) {
	sess := s.login.Current(r)
	if sess == nil {
		return nil, login.ErrLoginAgain
	}
	tok, err := s.login.Token(r.Context(), sess)
	if err != nil {
		return nil, err
	}
	return s.cluster.As(sess.User(), tok)
}

type homeData struct {
	User         *heap.User
	SandboxReady bool
	HasSandbox   bool
	Apps         []heap.App
	CanKeep      bool
	Err          string
	Msg          string
	Error        string
}

func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	d := homeData{Err: r.URL.Query().Get("err"), Msg: r.URL.Query().Get("msg"), CanKeep: s.bot != nil}
	if sess := s.login.Current(r); sess != nil {
		u := sess.User()
		d.User = &u
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		c, err := s.client(r)
		if errors.Is(err, login.ErrLoginAgain) {
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		if err == nil {
			d.HasSandbox, d.SandboxReady, err = c.Sandbox(ctx)
		}
		if err == nil && d.SandboxReady {
			d.Apps, err = c.Apps(ctx)
		}
		if err != nil {
			d.Error = heap.Message(err)
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := page.ExecuteTemplate(w, "index.html", d); err != nil {
		slog.Error("render", "err", err)
	}
}

func (s *Server) apiApps(w http.ResponseWriter, r *http.Request, c *heap.Client) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	exists, ready, err := c.Sandbox(ctx)
	var apps []heap.App
	if err == nil && ready {
		apps, err = c.Apps(ctx)
	}
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": heap.Message(err)})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"sandbox": exists, "sandboxReady": ready, "apps": apps, "canKeep": s.bot != nil})
}

// back sends the browser home with a message for the banner: key "msg" for
// good news, "err" for bad.
func back(w http.ResponseWriter, r *http.Request, key, text string) {
	http.Redirect(w, r, "/?"+url.Values{key: {text}}.Encode(), http.StatusSeeOther)
}

func (s *Server) makeSandbox(w http.ResponseWriter, r *http.Request, c *heap.Client) {
	if err := c.CreateSandbox(r.Context()); err != nil {
		back(w, r, "err", heap.Message(err))
		return
	}
	slog.Info("sandbox", "user", c.User().Username())
	back(w, r, "msg", "Your sandbox "+c.User().Sandbox()+" is on its way.")
}

func (s *Server) launch(w http.ResponseWriter, r *http.Request, c *heap.Client) {
	req := heap.Launch{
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
	if err := c.Launch(r.Context(), req); err != nil {
		back(w, r, "err", heap.Message(err))
		return
	}
	slog.Info("launch", "user", c.User().Username(), "app", req.Name, "image", req.Image)
	back(w, r, "msg", "Launching "+req.Name+".")
}

func (s *Server) deleteApp(w http.ResponseWriter, r *http.Request, c *heap.Client) {
	name := r.PathValue("name")
	if err := c.DeleteApp(r.Context(), name); err != nil {
		back(w, r, "err", heap.Message(err))
		return
	}
	slog.Info("delete", "user", c.User().Username(), "app", name)
	back(w, r, "msg", "Deleted "+name+".")
}

// keep makes a sandbox app permanent: apps/<name>/app.yaml in heap-k8s, in a
// pull request the bot opens and merges. Argo CD then deploys app-<name>.
// The HeapApp is read with the user's own token, so only its owner can keep
// it; the sandbox copy keeps running until they delete it.
func (s *Server) keep(w http.ResponseWriter, r *http.Request, c *heap.Client) {
	if s.bot == nil {
		back(w, r, "err", "Keep it isn't set up on this cHeap.")
		return
	}
	u := c.User()
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	a, err := c.App(ctx, r.PathValue("name"))
	if err != nil {
		back(w, r, "err", heap.Message(err))
		return
	}
	if a.Kept != "" {
		back(w, r, "msg", a.Name+" is already kept: "+a.Kept)
		return
	}
	hosts, err := s.bot.PlatformHosts(ctx)
	if err != nil {
		slog.Error("keep", "user", u.Username(), "app", a.Name, "err", err)
		back(w, r, "err", "Couldn't read heap-k8s: "+err.Error())
		return
	}
	if why := keep.Problem(a, hosts); why != "" {
		back(w, r, "err", why)
		return
	}
	title, body := keep.PullRequest(u, a)
	pr, err := s.bot.Keep(ctx, a.Name, keep.AppYAML(u, a), title, body)
	switch {
	case errors.Is(err, mergebot.ErrAppExists):
		back(w, r, "err", "heap-k8s already has an app called "+a.Name+". Relaunch it under another name to keep it.")
		return
	case pr == nil && err != nil:
		slog.Error("keep", "user", u.Username(), "app", a.Name, "err", err)
		back(w, r, "err", "Couldn't open the pull request: "+err.Error())
		return
	}
	if mErr := c.MarkKept(ctx, a.Name, pr.URL); mErr != nil {
		slog.Error("keep: mark", "user", u.Username(), "app", a.Name, "err", mErr)
	}
	if err != nil {
		slog.Error("keep: merge", "user", u.Username(), "app", a.Name, "pr", pr.URL, "err", err)
		back(w, r, "err", "Opened "+pr.URL+" but couldn't merge it ("+err.Error()+"). Anyone with write access to heap-k8s can merge it.")
		return
	}
	slog.Info("keep", "user", u.Username(), "app", a.Name, "pr", pr.URL)
	back(w, r, "msg", fmt.Sprintf("Kept %s: %s is merged. Argo CD deploys app-%s within a minute or so, at https://%s.k8s.cluster.recurse.com.",
		a.Name, pr.URL, a.Name, a.Name))
}

func (s *Server) logs(w http.ResponseWriter, r *http.Request, c *heap.Client) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	text, err := c.Logs(ctx, r.PathValue("name"), 200)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		text = heap.Message(err)
	}
	// text/plain with nosniff: the browser never renders it as HTML.
	_, _ = w.Write([]byte(text)) //nolint:gosec // see above
}
