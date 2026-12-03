package web

import (
	"context"
	"fmt"
	"net/http"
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
	res, err := keep.Keep(ctx, p.kube, s.bot, p.user, name)
	switch {
	case err != nil:
		back(w, r, "err", err.Error())
	case res.AlreadyKept:
		back(w, r, "msg", name+" is already kept: "+res.PR)
	default:
		back(w, r, "msg", fmt.Sprintf("Kept %s: %s is merged. Argo CD deploys app-%s within a minute or so, at https://%s.k8s.cluster.recurse.com.",
			name, res.PR, name, name))
	}
}
