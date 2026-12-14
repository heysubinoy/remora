package api

import (
	"net/http"
	"strings"

	"github.com/heysubinoy/remora/internal/events"
	"github.com/heysubinoy/remora/internal/pipeline"
)

const maxSecretBytes = 64 << 10

// listSecrets returns names and when they changed — never values. Read scope
// is enough: the editor uses the names to warn about missing secrets.
func (s *Server) listSecrets(w http.ResponseWriter, r *http.Request) {
	p, err := s.St.GetPipeline(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreErr(w, err, "pipeline")
		return
	}
	list, err := s.St.ListSecrets(r.Context(), p.ID)
	if err != nil {
		s.writeStoreErr(w, err, "secrets")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"secrets": list})
}

type secretReq struct {
	Value string `json:"value"`
}

// putSecret creates or replaces a secret. Values are write-only: there is no
// endpoint that returns them.
func (s *Server) putSecret(w http.ResponseWriter, r *http.Request) {
	p, err := s.St.GetPipeline(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreErr(w, err, "pipeline")
		return
	}
	name := r.PathValue("name")
	if !pipeline.ValidSecretName(name) {
		writeFieldErrs(w, map[string]string{"name": "Use UPPER_SNAKE_CASE: capital letters, digits and _, not starting with a digit"})
		return
	}
	var req secretReq
	if !decode(w, r, &req) {
		return
	}
	switch {
	case strings.TrimSpace(req.Value) == "":
		writeFieldErrs(w, map[string]string{"value": "The value is empty"})
		return
	case len(req.Value) > maxSecretBytes:
		writeFieldErrs(w, map[string]string{"value": "Keep secrets under 64 KB"})
		return
	}
	sealed, err := s.E.Box.Seal(req.Value)
	if err != nil {
		s.writeStoreErr(w, err, "secret")
		return
	}
	if err := s.St.SetSecret(r.Context(), p.ID, name, sealed, actor(r)); err != nil {
		s.writeStoreErr(w, err, "secret")
		return
	}
	s.Log.Info("secret set", "pipeline", p.Slug, "name", name, "by", actor(r))
	s.E.Bus.Publish(events.Event{Type: events.PipelineUpdated, PipelineID: p.ID})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteSecret(w http.ResponseWriter, r *http.Request) {
	p, err := s.St.GetPipeline(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreErr(w, err, "pipeline")
		return
	}
	if err := s.St.DeleteSecret(r.Context(), p.ID, r.PathValue("name")); err != nil {
		s.writeStoreErr(w, err, "secret")
		return
	}
	s.Log.Info("secret deleted", "pipeline", p.Slug, "name", r.PathValue("name"), "by", actor(r))
	s.E.Bus.Publish(events.Event{Type: events.PipelineUpdated, PipelineID: p.ID})
	w.WriteHeader(http.StatusNoContent)
}
