package web

import (
	"log/slog"
	"net/http"

	"github.com/IanEff/cheap/internal/kube"
	"github.com/IanEff/cheap/internal/sandbox"
)

func (s *Server) sandboxRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /sandbox", s.signedIn(s.makeSandbox))
}

func (s *Server) makeSandbox(w http.ResponseWriter, r *http.Request, p person) {
	if err := sandbox.Create(r.Context(), p.kube, p.user); err != nil {
		back(w, r, "err", kube.Message(err))
		return
	}
	slog.Info("sandbox", "user", p.user.Username())
	back(w, r, "msg", "Your sandbox "+p.ns+" is on its way.")
}
