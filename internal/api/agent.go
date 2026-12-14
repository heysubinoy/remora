package api

import (
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/heysubinoy/remora/internal/engine"
	"github.com/heysubinoy/remora/internal/events"
	"github.com/heysubinoy/remora/internal/protocol"
	"github.com/heysubinoy/remora/internal/store"
)

func (s *Server) agentLease(w http.ResponseWriter, r *http.Request, m *store.Machine) {
	var req protocol.LeaseRequest
	if !decode(w, r, &req) {
		return
	}
	wasOnline := online(m)
	m.OS, m.Arch, m.Hostname, m.Version = req.Facts.OS, req.Facts.Arch, req.Facts.Hostname, req.Facts.Version
	m.AutoLabels = engine.SplitLabels(joinComma(req.Facts.AutoLabels))
	if err := s.St.TouchMachine(r.Context(), m); err != nil {
		s.writeStoreErr(w, err, "machine")
		return
	}
	if !wasOnline {
		s.E.Bus.Publish(events.Event{Type: events.MachineUpdated, MachineID: m.ID})
	}
	wait := time.Duration(req.WaitSeconds) * time.Second
	if wait <= 0 || wait > 30*time.Second {
		wait = 25 * time.Second
	}
	a, err := s.E.Lease(r.Context(), m, wait)
	if err != nil {
		s.writeStoreErr(w, err, "lease")
		return
	}
	if a == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

func joinComma(xs []string) string {
	out := ""
	for i, x := range xs {
		if i > 0 {
			out += ","
		}
		out += x
	}
	return out
}

func (s *Server) agentOwned(w http.ResponseWriter, err error) bool {
	if err == nil {
		return true
	}
	if errors.Is(err, engine.ErrNotAssigned) {
		// 409 tells the agent to stop working on this job.
		writeErr(w, http.StatusConflict, err.Error())
		return false
	}
	s.writeStoreErr(w, err, "job")
	return false
}

func (s *Server) agentSource(w http.ResponseWriter, r *http.Request, m *store.Machine) {
	j, err := s.St.GetJob(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreErr(w, err, "job")
		return
	}
	if j.MachineID != m.ID || j.Status != store.JobRunning {
		writeErr(w, http.StatusConflict, engine.ErrNotAssigned.Error())
		return
	}
	b, err := s.St.GetBuild(r.Context(), j.BuildID)
	if err != nil {
		s.writeStoreErr(w, err, "build")
		return
	}
	p, err := s.St.GetPipeline(r.Context(), b.PipelineID)
	if err != nil {
		s.writeStoreErr(w, err, "pipeline")
		return
	}
	src, err := s.E.Source(p)
	if err != nil {
		s.writeStoreErr(w, err, "pipeline")
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	if err := s.E.Repos.Archive(r.Context(), src, b.SHA, w); err != nil {
		s.Log.Error("source archive", "job", j.ID, "err", err)
		// Headers may be sent already; the agent will fail on a corrupt archive.
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (s *Server) agentLogs(w http.ResponseWriter, r *http.Request, m *store.Machine) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
	if err != nil {
		writeErr(w, http.StatusRequestEntityTooLarge, "log chunk too large (max 4 MiB)")
		return
	}
	if s.agentOwned(w, s.E.AppendLog(r.Context(), r.PathValue("id"), m, data)) {
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) agentStep(w http.ResponseWriter, r *http.Request, m *store.Machine) {
	var req protocol.StepUpdate
	if !decode(w, r, &req) {
		return
	}
	if s.agentOwned(w, s.E.StepUpdate(r.Context(), r.PathValue("id"), m, req)) {
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) agentHeartbeat(w http.ResponseWriter, r *http.Request, m *store.Machine) {
	_ = s.St.TouchMachine(r.Context(), m)
	cancel, err := s.E.Heartbeat(r.Context(), r.PathValue("id"), m)
	if s.agentOwned(w, err) {
		writeJSON(w, http.StatusOK, protocol.HeartbeatResponse{Cancel: cancel})
	}
}

func (s *Server) agentComplete(w http.ResponseWriter, r *http.Request, m *store.Machine) {
	var req protocol.CompleteRequest
	if !decode(w, r, &req) {
		return
	}
	if s.agentOwned(w, s.E.Complete(r.Context(), r.PathValue("id"), m, req)) {
		w.WriteHeader(http.StatusNoContent)
	}
}
