package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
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
}

func newServer(a *auth, k *kube) *server { return &server{auth: a, kube: k} }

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
	Err          string
	Msg          string
	Error        string
}

func (s *server) home(w http.ResponseWriter, r *http.Request) {
	d := homeData{Err: r.URL.Query().Get("err"), Msg: r.URL.Query().Get("msg")}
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
	_ = json.NewEncoder(w).Encode(map[string]any{"sandbox": exists, "sandboxReady": ready, "apps": apps})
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
