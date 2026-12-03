// Package web is cHeap's page, the forms it posts and the JSON it polls. A
// handler parses the request, calls one feature package (sandbox, apps,
// keep) as the logged-in person, and writes the reply. It never calls the
// cluster itself.
package web

import (
	"context"
	"embed"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/IanEff/cheap/internal/appchart"
	"github.com/IanEff/cheap/internal/apps"
	"github.com/IanEff/cheap/internal/databases"
	"github.com/IanEff/cheap/internal/keep"
	"github.com/IanEff/cheap/internal/kube"
	"github.com/IanEff/cheap/internal/login"
	"github.com/IanEff/cheap/internal/sandbox"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

var page = template.Must(template.ParseFS(templateFS, "templates/*.html"))

// Auth is what the server needs from the login; [login.Login] is one.
type Auth interface {
	Who(r *http.Request) (login.User, string, error)
	Start(w http.ResponseWriter, r *http.Request)
	Callback(w http.ResponseWriter, r *http.Request)
	Logout(w http.ResponseWriter, r *http.Request)
}

// Cluster makes a client that acts as the holder of an id token;
// [kube.Cluster] is one.
type Cluster interface {
	As(idToken string) (*kube.Client, error)
}

// Server is cHeap's web front end.
type Server struct {
	auth    Auth
	cluster Cluster
	charts  appchart.Source // nil: no launching
	bot     keep.Bot        // nil: no Keep it
}

// NewServer returns a server that logs people in with auth, reaches the
// cluster as them through cluster, and renders apps with the chart from
// charts. With charts nil nobody can launch; with bot nil, there's no Keep
// it.
func NewServer(auth Auth, cluster Cluster, charts appchart.Source, bot keep.Bot) *Server {
	return &Server{auth: auth, cluster: cluster, charts: charts, bot: bot}
}

// Handler is every route, with cross-origin protection and cHeap's security
// headers.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	static, _ := fs.Sub(staticFS, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /login", s.auth.Start)
	mux.HandleFunc("GET /callback", s.auth.Callback)
	mux.HandleFunc("POST /logout", s.auth.Logout)
	mux.HandleFunc("GET /{$}", s.home)
	s.sandboxRoutes(mux)
	s.appRoutes(mux)
	s.databaseRoutes(mux)
	s.keepRoutes(mux)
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

// person is the logged-in Recurser, a cluster client that acts as them, and
// their sandbox's namespace.
type person struct {
	user login.User
	kube *kube.Client
	ns   string
}

// who is the logged-in person, or an error from [Auth.Who].
func (s *Server) who(r *http.Request) (person, error) {
	u, tok, err := s.auth.Who(r)
	if err != nil {
		return person{user: u}, err
	}
	c, err := s.cluster.As(tok)
	if err != nil {
		return person{user: u}, err
	}
	return person{user: u, kube: c, ns: sandbox.Name(u)}, nil
}

// signedIn runs h as the logged-in person, or sends the browser to log in.
// An /api/ request gets a 401 instead.
func (s *Server) signedIn(h func(http.ResponseWriter, *http.Request, person)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := s.who(r)
		if errors.Is(err, login.ErrNotLoggedIn) || errors.Is(err, login.ErrLoginAgain) {
			if strings.HasPrefix(r.URL.Path, "/api/") {
				http.Error(w, login.ErrLoginAgain.Error(), http.StatusUnauthorized)
				return
			}
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		h(w, r, p)
	}
}

// home is the whole page. What it shows depends on whether you're logged in
// and where your sandbox is.
type home struct {
	User      *login.User
	Sandbox   string
	State     sandbox.State
	Apps      []apps.App
	Databases []databases.Database
	CanKeep   bool
	// Err and Msg come back from a form, for the banner; Error is from
	// building this page.
	Err, Msg, Error string
}

// The sandbox states, for the template.
func (home) Missing() sandbox.State { return sandbox.Missing }
func (home) Making() sandbox.State  { return sandbox.Making }

func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	d := home{Err: r.URL.Query().Get("err"), Msg: r.URL.Query().Get("msg"), CanKeep: s.bot != nil}
	p, err := s.who(r)
	switch {
	case errors.Is(err, login.ErrNotLoggedIn):
	case errors.Is(err, login.ErrLoginAgain):
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	case err != nil:
		d.User, d.Error = &p.user, kube.Message(err)
	default:
		d.User, d.Sandbox = &p.user, p.ns
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		d.State, d.Apps, err = s.sandboxAndApps(ctx, p)
		if err == nil && d.State == sandbox.Ready {
			d.Databases, err = databases.List(ctx, p.kube, p.ns)
		}
		if err != nil {
			d.Error = kube.Message(err)
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := page.ExecuteTemplate(w, "index.html", d); err != nil {
		slog.Error("render", "err", err)
	}
}

// back sends the browser home with a message for the banner: key "msg" for
// good news, "err" for bad.
func back(w http.ResponseWriter, r *http.Request, key, text string) {
	http.Redirect(w, r, "/?"+url.Values{key: {text}}.Encode(), http.StatusSeeOther)
}
