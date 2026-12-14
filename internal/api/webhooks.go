package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/heysubinoy/remora/internal/engine"
	"github.com/heysubinoy/remora/internal/events"
	"github.com/heysubinoy/remora/internal/forge"
	"github.com/heysubinoy/remora/internal/secret"
	"github.com/heysubinoy/remora/internal/store"
)

const maxWebhookBody = 5 << 20 // GitHub caps payloads at 25 MB; push events are far smaller

// webhookAnswerWithin is how long a delivery waits for the build to start
// before answering 202. GitHub gives up on deliveries after 10 s.
var webhookAnswerWithin = 8 * time.Second

// Received is the last webhook delivery for a pipeline, shown in settings so
// people can see the hook working without leaving Remora.
type Received struct {
	At     time.Time `json:"at"`
	Event  string    `json:"event"`
	Status int       `json:"status"`
	Result string    `json:"result"`
}

func (s *Server) recordDelivery(pipelineID, event string, status int, result string) {
	s.hooksMu.Lock()
	s.hooks[pipelineID] = Received{At: time.Now().UTC(), Event: event, Status: status, Result: result}
	s.hooksMu.Unlock()
	s.E.Bus.Publish(events.Event{Type: events.PipelineUpdated, PipelineID: pipelineID})
}

// webhook receives push events: POST /hooks/{id}. It is unauthenticated by
// design; the shared secret (HMAC signature or token header) is the auth.
func (s *Server) webhook(w http.ResponseWriter, r *http.Request) {
	p, err := s.St.GetPipeline(r.Context(), r.PathValue("id"))
	// Exact ID only: slugs are guessable, and the 404/401 difference would
	// reveal which pipelines exist.
	if err != nil || !p.HasWebhook || p.ID != r.PathValue("id") {
		writeErr(w, http.StatusNotFound, "no webhook here")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxWebhookBody+1))
	if err != nil || len(body) > maxWebhookBody {
		writeErr(w, http.StatusRequestEntityTooLarge, "payload too large")
		return
	}
	sec, err := s.E.Box.Open(p.WebhookSecretSealed())
	if err != nil {
		s.writeStoreErr(w, err, "webhook")
		return
	}
	event := forge.EventType(r.Header)
	if err := forge.Verify(r.Header, body, sec); err != nil {
		s.Log.Warn("webhook rejected", "pipeline", p.Slug, "remote", clientIP(r))
		s.recordDelivery(p.ID, event, http.StatusUnauthorized, "rejected: the signature or token doesn't match this pipeline's secret")
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	if s.Forge != nil {
		s.Forge.LearnBaseURL(s.publicURL(r))
	}
	answer := func(code int, msg string) {
		s.recordDelivery(p.ID, event, code, msg)
		writeJSON(w, code, map[string]string{"message": msg})
	}
	var (
		work func(ctx context.Context) (*store.Build, string, error)
		what string
	)
	switch event {
	case "ping":
		answer(http.StatusOK, "pong — the webhook is connected")
		return
	case "push":
		push, err := forge.ParsePush(body)
		switch {
		case err != nil:
			answer(http.StatusAccepted, "ignored: "+err.Error())
			return
		case push.Deleted:
			answer(http.StatusAccepted, "ignored: branch "+push.Branch+" was deleted")
			return
		case push.Branch != p.Branch:
			answer(http.StatusAccepted, fmt.Sprintf("ignored push to %s; this pipeline builds %s", push.Branch, p.Branch))
			return
		}
		what = short(push.SHA)
		work = func(ctx context.Context) (*store.Build, string, error) { return s.E.Push(ctx, p, true) }
	case "pull_request":
		pr, err := forge.ParsePullRequest(body)
		switch {
		case err != nil:
			answer(http.StatusAccepted, "ignored: "+err.Error())
			return
		case !pr.Buildable():
			answer(http.StatusAccepted, fmt.Sprintf("ignored pull request #%d %s: no new commits", pr.Number, pr.Action))
			return
		}
		what = fmt.Sprintf("pull request #%d", pr.Number)
		work = func(ctx context.Context) (*store.Build, string, error) {
			return s.E.BuildPullRequest(ctx, p, engine.PullRequest{
				Number: pr.Number, Title: pr.Title, Author: pr.Author, HeadSHA: pr.HeadSHA,
				HeadBranch: pr.HeadBranch, BaseBranch: pr.BaseBranch, Fork: pr.Fork, Ref: pr.Ref,
			})
		}
	default:
		answer(http.StatusAccepted, "ignored "+event+" event; Remora acts on pushes and pull requests")
		return
	}

	// Fetching can outlast the sender's timeout, so the work runs on a context
	// that survives the request; we answer with the outcome if it arrives in
	// time and with 202 otherwise (the outcome is still recorded for settings).
	type result struct {
		b      *store.Build
		reason string
		err    error
	}
	done := make(chan result, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Minute)
		defer cancel()
		b, reason, err := work(ctx)
		switch {
		case err != nil:
			s.Log.Error("webhook", "pipeline", p.Slug, "event", event, "err", err)
			s.recordDelivery(p.ID, event, http.StatusBadGateway, "couldn't fetch the repository: "+err.Error())
		case b != nil:
			s.recordDelivery(p.ID, event, http.StatusCreated, reason)
		default:
			s.recordDelivery(p.ID, event, http.StatusOK, reason)
		}
		done <- result{b, reason, err}
	}()
	select {
	case res := <-done:
		switch {
		case res.err != nil:
			writeErr(w, http.StatusBadGateway, "couldn't fetch the repository")
		case res.b != nil:
			writeJSON(w, http.StatusCreated, map[string]any{"message": res.reason, "build": res.b.ID, "number": res.b.Number})
		default:
			writeJSON(w, http.StatusOK, map[string]string{"message": res.reason})
		}
	case <-time.After(webhookAnswerWithin):
		answer(http.StatusAccepted, "accepted; still fetching "+what)
	}
}

// ---------- settings (admin) ----------

type webhookInfo struct {
	Enabled      bool            `json:"enabled"`
	URL          string          `json:"url"`
	Secret       string          `json:"secret,omitempty"`
	Forge        *forge.Forge    `json:"forge"`
	SetupURL     string          `json:"setupUrl,omitempty"`
	ReportStatus bool            `json:"reportStatus"`
	HasRepoToken bool            `json:"hasRepoToken"`
	LastReceived *Received       `json:"lastReceived,omitempty"`
	LastStatus   *forge.Delivery `json:"lastStatus,omitempty"`
}

func (s *Server) webhookInfo(r *http.Request, p *store.Pipeline) (webhookInfo, error) {
	info := webhookInfo{
		Enabled: p.HasWebhook, URL: s.publicURL(r) + "/hooks/" + p.ID,
		ReportStatus: p.ReportStatus, HasRepoToken: p.HasToken,
	}
	if p.HasWebhook {
		sec, err := s.E.Box.Open(p.WebhookSecretSealed())
		if err != nil {
			return info, err
		}
		info.Secret = sec
	}
	if f, ok := forge.Detect(p.RepoURL); ok {
		info.Forge = &f
		switch f.Kind {
		case forge.GitHub:
			info.SetupURL = "https://" + f.Host + "/" + f.Repo + "/settings/hooks/new"
		case forge.GitLab:
			info.SetupURL = "https://" + f.Host + "/" + f.Repo + "/-/hooks"
		}
	}
	s.hooksMu.Lock()
	if rc, ok := s.hooks[p.ID]; ok {
		info.LastReceived = &rc
	}
	s.hooksMu.Unlock()
	if s.Forge != nil {
		s.Forge.LearnBaseURL(s.publicURL(r))
		if d, ok := s.Forge.LastDelivery(p.ID); ok {
			info.LastStatus = &d
		}
	}
	return info, nil
}

func (s *Server) getWebhook(w http.ResponseWriter, r *http.Request) {
	p, err := s.St.GetPipeline(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreErr(w, err, "pipeline")
		return
	}
	info, err := s.webhookInfo(r, p)
	if err != nil {
		s.writeStoreErr(w, err, "webhook")
		return
	}
	writeJSON(w, http.StatusOK, info)
}

// rotateWebhook enables the webhook with a fresh secret (the old one stops
// working immediately).
func (s *Server) rotateWebhook(w http.ResponseWriter, r *http.Request) {
	s.setWebhook(w, r, true)
}

func (s *Server) disableWebhook(w http.ResponseWriter, r *http.Request) {
	s.setWebhook(w, r, false)
}

func (s *Server) setWebhook(w http.ResponseWriter, r *http.Request, enable bool) {
	p, err := s.St.GetPipeline(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreErr(w, err, "pipeline")
		return
	}
	var sealed []byte
	if enable {
		if sealed, err = s.E.Box.Seal(secret.NewToken("rmw_")); err != nil {
			s.writeStoreErr(w, err, "webhook")
			return
		}
	}
	if err := s.St.SetWebhookSecret(r.Context(), p.ID, sealed); err != nil {
		s.writeStoreErr(w, err, "pipeline")
		return
	}
	s.E.Bus.Publish(events.Event{Type: events.PipelineUpdated, PipelineID: p.ID})
	s.getWebhook(w, r)
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
