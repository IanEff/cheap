package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/IanEff/cheap/internal/keep"
)

func (s *Server) keepRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /apps/{name}/keep", s.signedIn(s.keep))
}

func (s *Server) keep(w http.ResponseWriter, r *http.Request, p person) {
	if s.bot == nil {
		back(w, r, "err", "Keep it isn't set up on this cHeap.")
		return
	}
	name := r.PathValue("name")
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	if s.charts == nil {
		back(w, r, "err", "This cHeap has no chart to check apps with.")
		return
	}
	chart, err := s.charts.Chart(ctx)
	if err != nil {
		back(w, r, "err", err.Error())
		return
	}
	res, err := keep.Keep(ctx, p.kube, s.bot, chart, p.user, name)
	switch {
	case err != nil:
		back(w, r, "err", err.Error())
	case res.AlreadyKept:
		back(w, r, "msg", name+" is already kept: "+res.PR)
	default:
		msg := fmt.Sprintf("Kept %s: %s is merged. Argo CD deploys app-%s within a minute or so, at https://%s.k8s.cluster.recurse.com.",
			name, res.PR, name, name)
		if len(res.Databases) > 0 {
			msg += " It gets a new, empty database for each of yours it uses (" + strings.Join(res.Databases, ", ") + "); nothing is copied from the sandbox's."
		}
		back(w, r, "msg", msg)
	}
}
