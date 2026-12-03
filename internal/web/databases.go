package web

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/IanEff/cheap/internal/databases"
	"github.com/IanEff/cheap/internal/kube"
)

func (s *Server) databaseRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/databases", s.signedIn(s.apiDatabases))
	mux.HandleFunc("POST /databases", s.signedIn(s.makeDatabase))
	mux.HandleFunc("POST /databases/{name}/delete", s.signedIn(s.deleteDatabase))
	mux.HandleFunc("POST /databases/{name}/protect", s.signedIn(s.protectDatabase(true)))
	mux.HandleFunc("POST /databases/{name}/unprotect", s.signedIn(s.protectDatabase(false)))
	mux.HandleFunc("GET /databases/{name}/connection", s.signedIn(s.connection))
}

// apiDatabases is what the page polls every three seconds.
func (s *Server) apiDatabases(w http.ResponseWriter, r *http.Request, p person) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	list, err := databases.List(ctx, p.kube, p.ns)
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": kube.Message(err)})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"databases": list})
}

func (s *Server) makeDatabase(w http.ResponseWriter, r *http.Request, p person) {
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		back(w, r, "err", "A database needs a name.")
		return
	}
	protected := r.FormValue("protected") == "on"
	if err := databases.Create(r.Context(), p.kube, p.ns, name, protected); err != nil {
		back(w, r, "err", kube.Message(err))
		return
	}
	slog.Info("database", "user", p.user.Username(), "database", name, "protected", protected)
	back(w, r, "msg", "Making the database "+name+": it's "+p.ns+"-"+name+" in Postgres, and its credentials are in the Secret "+databases.SecretName(name)+".")
}

func (s *Server) deleteDatabase(w http.ResponseWriter, r *http.Request, p person) {
	name := r.PathValue("name")
	if err := databases.Delete(r.Context(), p.kube, p.ns, name); err != nil {
		back(w, r, "err", kube.Message(err))
		return
	}
	slog.Info("database: delete", "user", p.user.Username(), "database", name)
	back(w, r, "msg", "Deleted "+name+". If it was protected, its data is still in Postgres; ask on Zulip to have it dropped.")
}

func (s *Server) protectDatabase(protected bool) func(http.ResponseWriter, *http.Request, person) {
	return func(w http.ResponseWriter, r *http.Request, p person) {
		name := r.PathValue("name")
		if err := databases.SetProtected(r.Context(), p.kube, p.ns, name, protected); err != nil {
			back(w, r, "err", kube.Message(err))
			return
		}
		if protected {
			back(w, r, "msg", name+" is protected: deleting it leaves its data in Postgres.")
			return
		}
		back(w, r, "msg", name+" isn't protected: deleting it drops its data.")
	}
}

// connection is a database's DATABASE_URL and the psql command for it, for
// the page to show on request. The URL holds the password, so the reply is
// never cached.
func (s *Server) connection(w http.ResponseWriter, r *http.Request, p person) {
	name := r.PathValue("name")
	url, err := databases.URL(r.Context(), p.kube, p.ns, name)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": kube.Message(err)})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"url": url, "psql": databases.Psql(p.ns, name)})
}
