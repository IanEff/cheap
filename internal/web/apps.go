package web

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/IanEff/cheap/internal/apps"
	"github.com/IanEff/cheap/internal/databases"
	"github.com/IanEff/cheap/internal/kube"
	"github.com/IanEff/cheap/internal/sandbox"
)

func (s *Server) appRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/apps", s.signedIn(s.apiApps))
	mux.HandleFunc("POST /apps", s.signedIn(s.launch))
	mux.HandleFunc("POST /apps/{name}/delete", s.signedIn(s.deleteApp))
	mux.HandleFunc("GET /apps/{name}/logs", s.signedIn(s.logs))
	mux.HandleFunc("GET /apps/{name}/app.yaml", s.signedIn(s.appYAML))
}

// sandboxAndApps is the sandbox's state and, once it's ready, its apps.
func (s *Server) sandboxAndApps(ctx context.Context, p person) (sandbox.State, []apps.App, error) {
	state, err := sandbox.Get(ctx, p.kube, p.user)
	if err != nil || state != sandbox.Ready {
		return state, nil, err
	}
	list, err := apps.List(ctx, p.kube, p.ns)
	return state, list, err
}

// apiApps is what the page polls every three seconds.
func (s *Server) apiApps(w http.ResponseWriter, r *http.Request, p person) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	state, list, err := s.sandboxAndApps(ctx, p)
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": kube.Message(err)})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"sandbox":      state != sandbox.Missing,
		"sandboxReady": state == sandbox.Ready,
		"apps":         list,
		"canKeep":      s.bot != nil,
	})
}

func (s *Server) launch(w http.ResponseWriter, r *http.Request, p person) {
	req := apps.Request{
		Name:   strings.TrimSpace(r.FormValue("name")),
		Image:  strings.TrimSpace(r.FormValue("image")),
		Public: r.FormValue("public") == "on",
		Host:   strings.TrimSpace(r.FormValue("host")),
	}
	if port := strings.TrimSpace(r.FormValue("port")); port != "" {
		n, err := strconv.ParseInt(port, 10, 64)
		if err != nil {
			back(w, r, "err", "Port must be a number.")
			return
		}
		req.Port = n
	}
	if db := r.FormValue("database"); db != "" {
		req.Secrets = []string{databases.SecretName(db)}
	}
	if req.Name == "" || req.Image == "" {
		back(w, r, "err", "An app needs a name and an image.")
		return
	}
	if s.charts == nil {
		back(w, r, "err", "This cHeap has no chart to render apps with: set CHEAP_CHART_DIR or CHEAP_GITHUB_TOKEN.")
		return
	}
	chart, err := s.charts.Chart(r.Context())
	if err != nil {
		back(w, r, "err", err.Error())
		return
	}
	if err := apps.Launch(r.Context(), p.kube, chart, p.ns, p.user, req); err != nil {
		back(w, r, "err", kube.Message(err))
		return
	}
	slog.Info("launch", "user", p.user.Username(), "app", req.Name, "image", req.Image)
	back(w, r, "msg", "Launching "+req.Name+".")
}

func (s *Server) deleteApp(w http.ResponseWriter, r *http.Request, p person) {
	name := r.PathValue("name")
	if err := apps.Delete(r.Context(), p.kube, p.ns, name); err != nil {
		back(w, r, "err", kube.Message(err))
		return
	}
	slog.Info("delete", "user", p.user.Username(), "app", name)
	back(w, r, "msg", "Deleted "+name+".")
}

// appYAML is an app's app.yaml: the file Keep it commits.
func (s *Server) appYAML(w http.ResponseWriter, r *http.Request, p person) {
	text, err := apps.Spec(r.Context(), p.kube, p.ns, r.PathValue("name"))
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		text = []byte(kube.Message(err))
	}
	_, _ = w.Write(text) //nolint:gosec // text/plain with nosniff
}

func (s *Server) logs(w http.ResponseWriter, r *http.Request, p person) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	text, err := apps.Logs(ctx, p.kube, p.ns, r.PathValue("name"), 200)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		text = kube.Message(err)
	}
	// text/plain with nosniff: the browser never renders it as HTML.
	_, _ = w.Write([]byte(text)) //nolint:gosec // see above
}
