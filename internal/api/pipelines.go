package api

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/heysubinoy/remora/internal/engine"
	"github.com/heysubinoy/remora/internal/events"
	"github.com/heysubinoy/remora/internal/pipeline"
	"github.com/heysubinoy/remora/internal/repo"
	"github.com/heysubinoy/remora/internal/secret"
	"github.com/heysubinoy/remora/internal/store"
)

var slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

type pipelineSummary struct {
	*store.Pipeline
	LastBuild *store.Build `json:"lastBuild,omitempty"`
	History   []historyDot `json:"history"`
}

type historyDot struct {
	ID     string `json:"id"`
	Number int    `json:"number"`
	Status string `json:"status"`
}

func (s *Server) listPipelines(w http.ResponseWriter, r *http.Request) {
	ps, err := s.St.ListPipelines(r.Context())
	if err != nil {
		s.writeStoreErr(w, err, "pipelines")
		return
	}
	out := make([]pipelineSummary, 0, len(ps))
	for _, p := range ps {
		bs, err := s.St.ListBuilds(r.Context(), store.BuildFilter{PipelineID: p.ID, Limit: 20})
		if err != nil {
			s.writeStoreErr(w, err, "builds")
			return
		}
		sum := pipelineSummary{Pipeline: p, History: []historyDot{}}
		if len(bs) > 0 {
			sum.LastBuild = bs[0]
		}
		for i := len(bs) - 1; i >= 0; i-- {
			sum.History = append(sum.History, historyDot{ID: bs[i].ID, Number: bs[i].Number, Status: bs[i].Status})
		}
		out = append(out, sum)
	}
	writeJSON(w, http.StatusOK, map[string]any{"pipelines": out})
}

type pipelineReq struct {
	Name         string  `json:"name"`
	Slug         string  `json:"slug"`
	RepoURL      string  `json:"repoUrl"`
	Branch       string  `json:"branch"`
	Path         string  `json:"path"`
	RepoToken    *string `json:"repoToken"`    // nil = unchanged, "" = clear
	ReportStatus *bool   `json:"reportStatus"` // nil = unchanged (on for new pipelines)
}

func (req *pipelineReq) normalize() {
	req.Name = strings.TrimSpace(req.Name)
	req.RepoURL = strings.TrimSpace(req.RepoURL)
	req.Branch = strings.TrimSpace(req.Branch)
	req.Path = strings.TrimSpace(req.Path)
	if req.Branch == "" {
		req.Branch = "main"
	}
	if req.Path == "" {
		req.Path = pipeline.DefaultPath
	}
	if req.Slug == "" {
		req.Slug = slugify(req.Name)
	}
}

func (req *pipelineReq) validate() map[string]string {
	errs := map[string]string{}
	if req.Name == "" {
		errs["name"] = "Give the pipeline a name"
	} else if len(req.Name) > 80 {
		errs["name"] = "Keep the name under 80 characters"
	}
	if !slugRe.MatchString(req.Slug) {
		errs["slug"] = "Use lowercase letters, digits and dashes"
	}
	if err := repo.ValidateURL(req.RepoURL); err != nil {
		errs["repoUrl"] = err.Error()
	}
	if err := repo.ValidateBranch(req.Branch); err != nil {
		errs["branch"] = err.Error()
	}
	if err := repo.ValidatePath(req.Path); err != nil {
		errs["path"] = err.Error()
	}
	return errs
}

func slugify(s string) string {
	var b strings.Builder
	dash := false
	for _, c := range strings.ToLower(s) {
		switch {
		case (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9'):
			b.WriteRune(c)
			dash = false
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 63 {
		out = out[:63]
	}
	return out
}

func writeFieldErrs(w http.ResponseWriter, errs map[string]string) {
	writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "Some fields need attention", "fields": errs})
}

func (s *Server) createPipeline(w http.ResponseWriter, r *http.Request) {
	var req pipelineReq
	if !decode(w, r, &req) {
		return
	}
	req.normalize()
	if errs := req.validate(); len(errs) > 0 {
		writeFieldErrs(w, errs)
		return
	}
	var sealed []byte
	tok := ""
	if req.RepoToken != nil {
		tok = strings.TrimSpace(*req.RepoToken)
	}
	sealed, err := s.E.Box.Seal(tok)
	if err != nil {
		s.writeStoreErr(w, err, "pipeline")
		return
	}
	p := &store.Pipeline{Name: req.Name, Slug: req.Slug, RepoURL: req.RepoURL, Branch: req.Branch, Path: req.Path, ReportStatus: req.ReportStatus == nil || *req.ReportStatus}

	// Prove we can reach the repository before saving anything.
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	probe := repo.Source{ID: "probe-" + req.Slug, URL: req.RepoURL, Token: tok, Branch: req.Branch}
	head, err := s.E.Repos.Head(ctx, probe)
	_ = s.E.Repos.Remove(probe.ID)
	if err != nil {
		writeFieldErrs(w, map[string]string{"repoUrl": "Couldn't read the repository: " + err.Error()})
		return
	}
	if err := s.St.CreatePipeline(r.Context(), p, sealed); err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeFieldErrs(w, map[string]string{"slug": "A pipeline with this name already exists"})
			return
		}
		s.writeStoreErr(w, err, "pipeline")
		return
	}
	_ = s.St.SetPipelineLastSHA(r.Context(), p.ID, head.SHA)
	p.LastSHA = head.SHA
	// Every pipeline gets a webhook secret up front, so "connect a webhook" is
	// copy-and-paste. Polling keeps working for hosts that can't send hooks.
	if sealedHook, err := s.E.Box.Seal(secret.NewToken("rmw_")); err == nil && s.St.SetWebhookSecret(r.Context(), p.ID, sealedHook) == nil {
		p.HasWebhook = true
	}
	s.E.Bus.Publish(events.Event{Type: events.PipelineUpdated, PipelineID: p.ID})
	writeJSON(w, http.StatusCreated, p)
}

func (s *Server) getPipeline(w http.ResponseWriter, r *http.Request) {
	p, err := s.St.GetPipeline(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreErr(w, err, "pipeline")
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) updatePipeline(w http.ResponseWriter, r *http.Request) {
	p, err := s.St.GetPipeline(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreErr(w, err, "pipeline")
		return
	}
	var req pipelineReq
	if !decode(w, r, &req) {
		return
	}
	req.Slug = p.Slug // slugs are stable: they appear in URLs and env vars
	if req.Name == "" {
		req.Name = p.Name
	}
	if req.RepoURL == "" {
		req.RepoURL = p.RepoURL
	}
	req.normalize()
	if errs := req.validate(); len(errs) > 0 {
		writeFieldErrs(w, errs)
		return
	}
	var sealed []byte
	clear := false
	if req.RepoToken != nil {
		if *req.RepoToken == "" {
			clear = true
		} else if sealed, err = s.E.Box.Seal(strings.TrimSpace(*req.RepoToken)); err != nil {
			s.writeStoreErr(w, err, "pipeline")
			return
		}
	}
	repoChanged := p.RepoURL != req.RepoURL || p.Branch != req.Branch
	p.Name, p.RepoURL, p.Branch, p.Path = req.Name, req.RepoURL, req.Branch, req.Path
	if req.ReportStatus != nil {
		p.ReportStatus = *req.ReportStatus
	}
	if err := s.St.UpdatePipeline(r.Context(), p, sealed, clear); err != nil {
		s.writeStoreErr(w, err, "pipeline")
		return
	}
	if repoChanged {
		_ = s.E.Repos.Remove(p.ID)
		_ = s.St.SetPipelineLastSHA(r.Context(), p.ID, "")
	}
	s.E.Bus.Publish(events.Event{Type: events.PipelineUpdated, PipelineID: p.ID})
	p, _ = s.St.GetPipeline(r.Context(), p.ID)
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) deletePipeline(w http.ResponseWriter, r *http.Request) {
	p, err := s.St.GetPipeline(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreErr(w, err, "pipeline")
		return
	}
	if err := s.St.DeletePipeline(r.Context(), p.ID); err != nil {
		s.writeStoreErr(w, err, "pipeline")
		return
	}
	_ = s.E.Repos.Remove(p.ID)
	s.E.Bus.Publish(events.Event{Type: events.PipelineUpdated, PipelineID: p.ID})
	w.WriteHeader(http.StatusNoContent)
}

// ---------- the pipeline file (GUI <-> YAML <-> Git) ----------

type fileResp struct {
	Path     string       `json:"path"`
	Exists   bool         `json:"exists"`
	Content  string       `json:"content"`
	Commit   *repo.Commit `json:"commit"`
	Analysis *analysis    `json:"analysis"`
}

func (s *Server) getPipelineFile(w http.ResponseWriter, r *http.Request) {
	p, err := s.St.GetPipeline(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreErr(w, err, "pipeline")
		return
	}
	src, err := s.E.Source(p)
	if err != nil {
		s.writeStoreErr(w, err, "pipeline")
		return
	}
	head, err := s.E.Repos.Head(r.Context(), src)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "Couldn't reach the repository: "+err.Error())
		return
	}
	resp := fileResp{Path: p.Path, Commit: head}
	data, err := s.E.Repos.ReadFile(r.Context(), src, head.SHA, p.Path)
	switch {
	case errors.Is(err, repo.ErrFileNotFound):
		resp.Content = starterPipeline
	case err != nil:
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	default:
		resp.Exists = true
		resp.Content = string(data)
	}
	resp.Analysis = s.analyze(r.Context(), []byte(resp.Content), p.ID)
	writeJSON(w, http.StatusOK, resp)
}

const starterPipeline = `version: 1

# Build on every push to the tracked branch.
on:
  push: {}

jobs:
  test:
    steps:
      - name: Run tests
        run: echo "replace me with your test command"
`

type putFileReq struct {
	BaseSHA string `json:"baseSha"`
	Content string `json:"content"`
	Message string `json:"message"`
	Trigger bool   `json:"trigger"` // start a build from the new commit
}

func (s *Server) putPipelineFile(w http.ResponseWriter, r *http.Request) {
	p, err := s.St.GetPipeline(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreErr(w, err, "pipeline")
		return
	}
	var req putFileReq
	if !decode(w, r, &req) {
		return
	}
	if _, problems := pipeline.Parse([]byte(req.Content)); problems.HasErrors() {
		writeJSON(w, http.StatusUnprocessableEntity, apiError{Error: "The pipeline has errors — fix them before committing", Problems: problems})
		return
	}
	msg := strings.TrimSpace(req.Message)
	if msg == "" {
		msg = "Update " + p.Path + " from Remora"
	}
	src, err := s.E.Source(p)
	if err != nil {
		s.writeStoreErr(w, err, "pipeline")
		return
	}
	commit, err := s.E.Repos.CommitFile(r.Context(), src, req.BaseSHA, p.Path, []byte(req.Content), msg, actor(r), "")
	if errors.Is(err, repo.ErrConflict) {
		writeErr(w, http.StatusConflict, "Someone pushed to "+p.Branch+" since you opened the editor. Reload to get their changes, then re-apply yours.")
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadGateway, "Commit failed: "+err.Error())
		return
	}
	// Our own commit shouldn't also be picked up by the push poller.
	_ = s.St.SetPipelineLastSHA(r.Context(), p.ID, commit.SHA)
	resp := map[string]any{"commit": commit}
	if req.Trigger {
		b, err := s.E.Trigger(r.Context(), p, engine.TriggerOpts{Trigger: "manual", Actor: actor(r), Commit: commit})
		if err != nil {
			resp["triggerError"] = err.Error()
		} else {
			resp["build"] = b
		}
	}
	s.E.Bus.Publish(events.Event{Type: events.PipelineUpdated, PipelineID: p.ID})
	writeJSON(w, http.StatusOK, resp)
}

// analysis is what the editor renders: problems plus the parsed graph.
type analysis struct {
	Problems pipeline.Problems  `json:"problems"`
	Pipeline *pipeline.Pipeline `json:"pipeline,omitempty"`
}

type validateReq struct {
	Content  string `json:"content"`
	Pipeline string `json:"pipeline,omitempty"` // id or slug: adds checks against its secrets
}

func (s *Server) validate(w http.ResponseWriter, r *http.Request) {
	var req validateReq
	if !decode(w, r, &req) {
		return
	}
	pipelineID := ""
	if req.Pipeline != "" {
		if p, err := s.St.GetPipeline(r.Context(), req.Pipeline); err == nil {
			pipelineID = p.ID
		}
	}
	writeJSON(w, http.StatusOK, s.analyze(r.Context(), []byte(req.Content), pipelineID))
}

// analyze parses a pipeline and adds fleet-aware warnings: a job whose
// runs-on labels no machine has would wait forever, and (when the pipeline is
// known) a secret that isn't set would fail the build.
func (s *Server) analyze(ctx context.Context, src []byte, pipelineID string) *analysis {
	pl, problems := pipeline.Parse(src)
	a := &analysis{Problems: problems}
	if problems == nil {
		a.Problems = pipeline.Problems{}
	}
	if pl == nil || problems.HasErrors() {
		return a
	}
	a.Pipeline = pl
	if pipelineID != "" {
		if have, err := s.St.ListSecrets(ctx, pipelineID); err == nil {
			set := map[string]bool{}
			for _, sec := range have {
				set[sec.Name] = true
			}
			for _, j := range pl.Jobs {
				for _, name := range j.Secrets {
					if !set[name] {
						a.Problems = append(a.Problems, pipeline.Problem{
							Line: j.Line, Column: 3, Path: "jobs." + j.Key + ".secrets", Severity: pipeline.SeverityWarning,
							Message: "secret " + name + " isn't set for this pipeline — builds will fail until you add it in Settings → Secrets",
						})
					}
				}
			}
		}
	}
	machines, err := s.St.ListMachines(ctx)
	if err != nil {
		return a
	}
	for _, j := range pl.Jobs {
		if len(j.RunsOn) == 0 {
			continue
		}
		matched := false
		for _, m := range machines {
			have := map[string]bool{}
			for _, l := range m.AllLabels() {
				have[l] = true
			}
			if store.LabelsMatch(j.RunsOn, have) {
				matched = true
				break
			}
		}
		if !matched {
			a.Problems = append(a.Problems, pipeline.Problem{
				Line: j.Line, Column: 3, Path: "jobs." + j.Key + ".runs-on", Severity: pipeline.SeverityWarning,
				Message: "no machine has all of [" + strings.Join(j.RunsOn, ", ") + "] — this job will wait until one joins",
			})
		}
	}
	return a
}

// ---------- builds ----------

type triggerReq struct {
	SHA string `json:"sha"`
}

func (s *Server) triggerBuild(w http.ResponseWriter, r *http.Request) {
	p, err := s.St.GetPipeline(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreErr(w, err, "pipeline")
		return
	}
	var req triggerReq
	if r.ContentLength > 0 && !decode(w, r, &req) {
		return
	}
	trigger := "manual"
	if bearer(r) != "" {
		trigger = "api"
	}
	b, err := s.E.Trigger(r.Context(), p, engine.TriggerOpts{Trigger: trigger, Actor: actor(r), SHA: req.SHA})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, b)
}

func (s *Server) listBuilds(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := store.BuildFilter{Status: q.Get("status")}
	if ref := q.Get("pipeline"); ref != "" {
		p, err := s.St.GetPipeline(r.Context(), ref)
		if err != nil {
			s.writeStoreErr(w, err, "pipeline")
			return
		}
		f.PipelineID = p.ID
	}
	f.Limit, _ = strconv.Atoi(q.Get("limit"))
	f.Before, _ = strconv.ParseInt(q.Get("before"), 10, 64)
	bs, err := s.St.ListBuilds(r.Context(), f)
	if err != nil {
		s.writeStoreErr(w, err, "builds")
		return
	}
	if bs == nil {
		bs = []*store.Build{}
	}
	resp := map[string]any{"builds": bs}
	if len(bs) > 0 && len(bs) == effectiveLimit(f.Limit) {
		resp["next"] = bs[len(bs)-1].CreatedAt.UnixMilli()
	}
	writeJSON(w, http.StatusOK, resp)
}

func effectiveLimit(l int) int {
	if l <= 0 || l > 200 {
		return 50
	}
	return l
}

func (s *Server) getBuild(w http.ResponseWriter, r *http.Request) {
	b, err := s.St.GetBuild(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreErr(w, err, "build")
		return
	}
	writeJSON(w, http.StatusOK, buildResp{Build: b, YAML: b.YAML})
}

type buildResp struct {
	*store.Build
	YAML string `json:"yaml"`
}

func (s *Server) cancelBuild(w http.ResponseWriter, r *http.Request) {
	if err := s.E.Cancel(r.Context(), r.PathValue("id"), actor(r)); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.writeStoreErr(w, err, "build")
			return
		}
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) retryBuild(w http.ResponseWriter, r *http.Request) {
	b, err := s.E.Retry(r.Context(), r.PathValue("id"), actor(r))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.writeStoreErr(w, err, "build")
			return
		}
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, b)
}

func (s *Server) approveJob(w http.ResponseWriter, r *http.Request) {
	if err := s.E.Approve(r.Context(), r.PathValue("id"), actor(r)); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.writeStoreErr(w, err, "job")
			return
		}
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
