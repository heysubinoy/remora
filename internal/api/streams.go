package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/heysubinoy/remora/internal/store"
)

func (s *Server) getJobLog(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.St.GetJob(r.Context(), id); err != nil {
		s.writeStoreErr(w, err, "job")
		return
	}
	offset, _ := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	data, err := s.E.Logs.Read(id, offset)
	if err != nil {
		s.writeStoreErr(w, err, "log")
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Log-Offset", strconv.FormatInt(offset+int64(len(data)), 10))
	_, _ = w.Write(data)
}

// sse prepares a Server-Sent Events response.
func sse(w http.ResponseWriter) (func(event string, data []byte), bool) {
	fl, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported")
		return nil, false
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no") // nginx: don't buffer
	w.WriteHeader(http.StatusOK)
	fl.Flush()
	return func(event string, data []byte) {
		if event != "" {
			fmt.Fprintf(w, "event: %s\n", event)
		}
		fmt.Fprintf(w, "data: %s\n\n", data)
		fl.Flush()
	}, true
}

// streamJobLog sends the log so far, then live output, then "end" once the
// job has finished. Chunks carry byte offsets so the client can resume.
func (s *Server) streamJobLog(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	job, err := s.St.GetJob(r.Context(), id)
	if err != nil {
		s.writeStoreErr(w, err, "job")
		return
	}
	offset, _ := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	ch, cancel := s.E.Logs.Subscribe(id) // subscribe first: nothing slips between read and live
	defer cancel()
	data, err := s.E.Logs.Read(id, offset)
	if err != nil {
		s.writeStoreErr(w, err, "log")
		return
	}
	send, ok := sse(w)
	if !ok {
		return
	}
	type chunk struct {
		Offset int64  `json:"offset"`
		Data   string `json:"data"`
	}
	emit := func(off int64, b []byte) {
		payload, _ := json.Marshal(chunk{Offset: off, Data: string(b)})
		send("log", payload)
	}
	if len(data) > 0 {
		emit(offset, data)
	}
	sent := offset + int64(len(data))
	if store.JobTerminal(job.Status) {
		send("end", []byte(`{}`))
		return
	}

	check := time.NewTicker(2 * time.Second)
	defer check.Stop()
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case c := <-ch:
			end := c.Offset + int64(len(c.Data))
			if end <= sent {
				continue
			}
			if c.Offset < sent {
				c.Data = c.Data[sent-c.Offset:]
				c.Offset = sent
			}
			if c.Offset > sent {
				// Dropped chunks (slow client): fill the gap from disk.
				gap, _ := s.E.Logs.Read(id, sent)
				emit(sent, gap)
				sent += int64(len(gap))
				continue
			}
			emit(c.Offset, c.Data)
			sent = end
		case <-check.C:
			j, err := s.St.GetJob(r.Context(), id)
			if err == nil && store.JobTerminal(j.Status) {
				if rest, _ := s.E.Logs.Read(id, sent); len(rest) > 0 {
					emit(sent, rest)
				}
				send("end", []byte(`{}`))
				return
			}
		case <-ping.C:
			_, _ = fmt.Fprint(w, ": ping\n\n")
			w.(http.Flusher).Flush()
		}
	}
}

// streamEvents pushes state-change notifications to the UI.
func (s *Server) streamEvents(w http.ResponseWriter, r *http.Request) {
	ch, cancel := s.E.Bus.Subscribe()
	defer cancel()
	send, ok := sse(w)
	if !ok {
		return
	}
	send("hello", []byte(`{}`))
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case e := <-ch:
			b, _ := json.Marshal(e)
			send("change", b)
		case <-ping.C:
			_, _ = fmt.Fprint(w, ": ping\n\n")
			w.(http.Flusher).Flush()
		}
	}
}
