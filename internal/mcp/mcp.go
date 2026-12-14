// Package mcp exposes Remora to AI agents over the Model Context Protocol
// (streamable HTTP at /mcp). Agents authenticate with a normal Remora API
// token; a read-scoped token can inspect everything but change nothing.
//
// Tools are shaped for agents, not humans: logs come back as the last N
// matching lines instead of megabytes, and failures carry the failing step
// and its error so an agent can act without a second round-trip.
package mcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/heysubinoy/remora/internal/engine"
	"github.com/heysubinoy/remora/internal/pipeline"
	"github.com/heysubinoy/remora/internal/repo"
	"github.com/heysubinoy/remora/internal/store"
	"github.com/heysubinoy/remora/internal/version"
	"github.com/modelcontextprotocol/go-sdk/auth"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Handler returns the /mcp HTTP handler.
func Handler(e *engine.Engine) http.Handler {
	srv := newServer(e)
	h := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return srv }, &sdk.StreamableHTTPOptions{Stateless: true})
	verify := func(ctx context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
		t, err := e.Store.LookupAPIToken(ctx, token)
		if err != nil {
			return nil, fmt.Errorf("%w: unknown or revoked Remora token", auth.ErrInvalidToken)
		}
		return &auth.TokenInfo{UserID: t.ID, Scopes: []string{t.Scope}, Extra: map[string]any{"name": t.Name}}, nil
	}
	return auth.RequireBearerToken(verify, &auth.RequireBearerTokenOptions{AllowMissingExpiration: true})(h)
}

type caller struct {
	name, scope string
}

func who(req *sdk.CallToolRequest) caller {
	if req == nil || req.Extra == nil || req.Extra.TokenInfo == nil {
		return caller{name: "mcp", scope: ""}
	}
	ti := req.Extra.TokenInfo
	c := caller{name: "mcp"}
	if n, ok := ti.Extra["name"].(string); ok {
		c.name = n
	}
	if len(ti.Scopes) > 0 {
		c.scope = ti.Scopes[0]
	}
	return c
}

func require(req *sdk.CallToolRequest, scope string) error {
	c := who(req)
	if !store.ScopeAllows(c.scope, scope) {
		return fmt.Errorf("token %q has %s scope; this tool needs %s — create a %s token in Remora → Settings", c.name, orNone(c.scope), scope, scope)
	}
	return nil
}

func orNone(s string) string {
	if s == "" {
		return "no"
	}
	return s
}

func ptr[T any](v T) *T { return &v }

func readOnly(name, title, desc string) *sdk.Tool {
	return &sdk.Tool{Name: name, Title: title, Description: desc, Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: ptr(false)}}
}

func mutating(name, title, desc string, destructive bool) *sdk.Tool {
	return &sdk.Tool{Name: name, Title: title, Description: desc, Annotations: &sdk.ToolAnnotations{DestructiveHint: ptr(destructive), OpenWorldHint: ptr(false)}}
}

// ---------- tool I/O types ----------

type PipelineRef struct {
	Pipeline string `json:"pipeline" jsonschema:"pipeline slug, as returned by list_pipelines"`
}

type PipelineInfo struct {
	Slug      string      `json:"slug"`
	Name      string      `json:"name"`
	Repo      string      `json:"repo"`
	Branch    string      `json:"branch"`
	Path      string      `json:"path"`
	LastBuild *BuildBrief `json:"lastBuild,omitempty"`
}

type BuildBrief struct {
	ID       string `json:"id"`
	Pipeline string `json:"pipeline"`
	Number   int    `json:"number"`
	Status   string `json:"status"`
	Trigger  string `json:"trigger"`
	Commit   string `json:"commit"`
	Message  string `json:"message"`
	Created  string `json:"created"`
	Duration string `json:"duration,omitempty"`
	Error    string `json:"error,omitempty"`
}

type JobBrief struct {
	ID         string   `json:"id"`
	Key        string   `json:"key"`
	Status     string   `json:"status"`
	Machine    string   `json:"machine,omitempty"`
	Needs      []string `json:"needs,omitempty"`
	Duration   string   `json:"duration,omitempty"`
	FailedStep string   `json:"failedStep,omitempty"`
	Error      string   `json:"error,omitempty"`
}

type BuildDetail struct {
	BuildBrief
	Jobs []JobBrief `json:"jobs"`
	URL  string     `json:"url"`
}

func brief(b *store.Build) BuildBrief {
	out := BuildBrief{ID: b.ID, Pipeline: b.Pipeline, Number: b.Number, Status: b.Status, Trigger: b.Trigger, Commit: shortSHA(b.SHA), Message: b.Message, Created: b.CreatedAt.Format(time.RFC3339), Error: b.Error}
	if b.StartedAt != nil {
		end := time.Now()
		if b.FinishedAt != nil {
			end = *b.FinishedAt
		}
		out.Duration = end.Sub(*b.StartedAt).Round(time.Second).String()
	}
	return out
}

func detail(b *store.Build) BuildDetail {
	d := BuildDetail{BuildBrief: brief(b), URL: fmt.Sprintf("/builds/%s", b.ID), Jobs: []JobBrief{}}
	for _, j := range b.Jobs {
		jb := JobBrief{ID: j.ID, Key: j.Key, Status: j.Status, Machine: j.MachineName, Needs: j.Needs, Error: j.Error}
		if j.StartedAt != nil && j.FinishedAt != nil {
			jb.Duration = j.FinishedAt.Sub(*j.StartedAt).Round(time.Second).String()
		}
		for _, s := range j.StepRuns {
			if s.Status == "failed" {
				jb.FailedStep = s.Name
			}
		}
		d.Jobs = append(d.Jobs, jb)
	}
	return d
}

func shortSHA(s string) string {
	if len(s) > 10 {
		return s[:10]
	}
	return s
}

// ---------- server ----------

func newServer(e *engine.Engine) *sdk.Server {
	s := sdk.NewServer(&sdk.Implementation{Name: "remora", Title: "Remora CI", Version: version.Version}, &sdk.ServerOptions{
		Instructions: "Remora is a self-hosted build server. Pipelines are remora.yml files in Git repos; builds run jobs on machines. " +
			"Typical loop: list_pipelines → trigger_build → get_build (poll until status is success/failed) → on failure, tail_logs for the failed job. " +
			"To change a pipeline: get_pipeline_file → validate_pipeline → commit_pipeline (needs write scope; commits to the repo).",
	})

	sdk.AddTool(s, readOnly("list_pipelines", "List pipelines", "List every pipeline with its repository and latest build status."),
		func(ctx context.Context, req *sdk.CallToolRequest, _ struct{}) (*sdk.CallToolResult, struct {
			Pipelines []PipelineInfo `json:"pipelines"`
		}, error) {
			var out struct {
				Pipelines []PipelineInfo `json:"pipelines"`
			}
			ps, err := e.Store.ListPipelines(ctx)
			if err != nil {
				return nil, out, err
			}
			out.Pipelines = []PipelineInfo{}
			for _, p := range ps {
				pi := PipelineInfo{Slug: p.Slug, Name: p.Name, Repo: p.RepoURL, Branch: p.Branch, Path: p.Path}
				if bs, _ := e.Store.ListBuilds(ctx, store.BuildFilter{PipelineID: p.ID, Limit: 1}); len(bs) > 0 {
					b := brief(bs[0])
					pi.LastBuild = &b
				}
				out.Pipelines = append(out.Pipelines, pi)
			}
			return nil, out, nil
		})

	type listBuildsIn struct {
		Pipeline string `json:"pipeline,omitempty" jsonschema:"only builds of this pipeline slug"`
		Status   string `json:"status,omitempty" jsonschema:"one of queued, running, blocked, success, failed, cancelled, or active"`
		Limit    int    `json:"limit,omitempty" jsonschema:"max builds to return (default 10, max 50)"`
	}
	sdk.AddTool(s, readOnly("list_builds", "List builds", "Recent builds, newest first. Filter by pipeline or status."),
		func(ctx context.Context, req *sdk.CallToolRequest, in listBuildsIn) (*sdk.CallToolResult, struct {
			Builds []BuildBrief `json:"builds"`
		}, error) {
			var out struct {
				Builds []BuildBrief `json:"builds"`
			}
			f := store.BuildFilter{Status: in.Status, Limit: in.Limit}
			if f.Limit <= 0 {
				f.Limit = 10
			}
			if f.Limit > 50 {
				f.Limit = 50
			}
			if in.Pipeline != "" {
				p, err := e.Store.GetPipeline(ctx, in.Pipeline)
				if err != nil {
					return nil, out, fmt.Errorf("pipeline %q not found", in.Pipeline)
				}
				f.PipelineID = p.ID
			}
			bs, err := e.Store.ListBuilds(ctx, f)
			if err != nil {
				return nil, out, err
			}
			out.Builds = []BuildBrief{}
			for _, b := range bs {
				out.Builds = append(out.Builds, brief(b))
			}
			return nil, out, nil
		})

	type buildRef struct {
		Build    string `json:"build,omitempty" jsonschema:"build id"`
		Pipeline string `json:"pipeline,omitempty" jsonschema:"pipeline slug (with number, instead of build id)"`
		Number   int    `json:"number,omitempty" jsonschema:"build number within the pipeline"`
	}
	resolve := func(ctx context.Context, r buildRef) (*store.Build, error) {
		switch {
		case r.Build != "":
			return e.Store.GetBuild(ctx, r.Build)
		case r.Pipeline != "" && r.Number > 0:
			return e.Store.GetBuildByNumber(ctx, r.Pipeline, r.Number)
		case r.Pipeline != "":
			bs, err := e.Store.ListBuilds(ctx, store.BuildFilter{Limit: 1, PipelineID: mustPipelineID(ctx, e, r.Pipeline)})
			if err != nil || len(bs) == 0 {
				return nil, fmt.Errorf("no builds for pipeline %q", r.Pipeline)
			}
			return e.Store.GetBuild(ctx, bs[0].ID)
		}
		return nil, errors.New("pass a build id, or a pipeline slug (and optionally a number)")
	}

	sdk.AddTool(s, readOnly("get_build", "Get build", "A build with every job's status, machine, duration and — for failures — the failing step and error. Pass build id, or pipeline (+ number; latest if omitted)."),
		func(ctx context.Context, req *sdk.CallToolRequest, in buildRef) (*sdk.CallToolResult, BuildDetail, error) {
			b, err := resolve(ctx, in)
			if err != nil {
				return nil, BuildDetail{}, err
			}
			return nil, detail(b), nil
		})

	type tailIn struct {
		Job      string `json:"job" jsonschema:"job id from get_build"`
		Lines    int    `json:"lines,omitempty" jsonschema:"how many lines from the end (default 80, max 500)"`
		Contains string `json:"contains,omitempty" jsonschema:"only lines containing this text, case-insensitive (e.g. error, FAIL)"`
	}
	sdk.AddTool(s, readOnly("tail_logs", "Tail job logs", "The last N lines of a job's output, optionally filtered. Use contains=\"error\" to find failures quickly."),
		func(ctx context.Context, req *sdk.CallToolRequest, in tailIn) (*sdk.CallToolResult, struct {
			Job    string   `json:"job"`
			Status string   `json:"status"`
			Lines  []string `json:"lines"`
		}, error) {
			var out struct {
				Job    string   `json:"job"`
				Status string   `json:"status"`
				Lines  []string `json:"lines"`
			}
			j, err := e.Store.GetJob(ctx, in.Job)
			if err != nil {
				return nil, out, fmt.Errorf("job %q not found", in.Job)
			}
			n := in.Lines
			if n <= 0 {
				n = 80
			}
			if n > 500 {
				n = 500
			}
			lines, err := e.Logs.Tail(j.ID, n, in.Contains)
			if err != nil {
				return nil, out, err
			}
			out.Job, out.Status, out.Lines = j.Key, j.Status, lines
			if out.Lines == nil {
				out.Lines = []string{}
			}
			return nil, out, nil
		})

	type triggerIn struct {
		Pipeline string `json:"pipeline" jsonschema:"pipeline slug"`
		SHA      string `json:"sha,omitempty" jsonschema:"full commit sha to build (default: branch head)"`
	}
	sdk.AddTool(s, mutating("trigger_build", "Trigger build", "Start a build of a pipeline at the branch head (or a given commit). Needs write scope.", false),
		func(ctx context.Context, req *sdk.CallToolRequest, in triggerIn) (*sdk.CallToolResult, BuildDetail, error) {
			if err := require(req, store.ScopeWrite); err != nil {
				return nil, BuildDetail{}, err
			}
			p, err := e.Store.GetPipeline(ctx, in.Pipeline)
			if err != nil {
				return nil, BuildDetail{}, fmt.Errorf("pipeline %q not found", in.Pipeline)
			}
			b, err := e.Trigger(ctx, p, engine.TriggerOpts{Trigger: "mcp", Actor: who(req).name, SHA: in.SHA})
			if err != nil {
				return nil, BuildDetail{}, err
			}
			return nil, detail(b), nil
		})

	sdk.AddTool(s, mutating("cancel_build", "Cancel build", "Stop a running build. Needs write scope.", true),
		func(ctx context.Context, req *sdk.CallToolRequest, in buildRef) (*sdk.CallToolResult, BuildDetail, error) {
			if err := require(req, store.ScopeWrite); err != nil {
				return nil, BuildDetail{}, err
			}
			b, err := resolve(ctx, in)
			if err != nil {
				return nil, BuildDetail{}, err
			}
			if err := e.Cancel(ctx, b.ID, who(req).name); err != nil {
				return nil, BuildDetail{}, err
			}
			b, _ = e.Store.GetBuild(ctx, b.ID)
			return nil, detail(b), nil
		})

	sdk.AddTool(s, mutating("retry_build", "Retry build", "Run a build again from the same commit and pipeline definition. Needs write scope.", false),
		func(ctx context.Context, req *sdk.CallToolRequest, in buildRef) (*sdk.CallToolResult, BuildDetail, error) {
			if err := require(req, store.ScopeWrite); err != nil {
				return nil, BuildDetail{}, err
			}
			b, err := resolve(ctx, in)
			if err != nil {
				return nil, BuildDetail{}, err
			}
			nb, err := e.Retry(ctx, b.ID, who(req).name)
			if err != nil {
				return nil, BuildDetail{}, err
			}
			return nil, detail(nb), nil
		})

	type MachineInfo struct {
		Name    string   `json:"name"`
		Kind    string   `json:"kind"`
		Online  bool     `json:"online"`
		Paused  bool     `json:"paused"`
		Labels  []string `json:"labels"`
		Running []string `json:"running"`
	}
	sdk.AddTool(s, readOnly("list_machines", "List machines", "Machines that run jobs: online state, labels (what runs-on matches), and what each is running."),
		func(ctx context.Context, req *sdk.CallToolRequest, _ struct{}) (*sdk.CallToolResult, struct {
			Machines []MachineInfo `json:"machines"`
		}, error) {
			var out struct {
				Machines []MachineInfo `json:"machines"`
			}
			ms, err := e.Store.ListMachines(ctx)
			if err != nil {
				return nil, out, err
			}
			running, _ := e.Store.RunningJobsByMachine(ctx)
			out.Machines = []MachineInfo{}
			for _, m := range ms {
				mi := MachineInfo{Name: m.Name, Kind: m.Kind, Paused: m.Paused, Labels: m.AllLabels(), Running: []string{}}
				window := 45 * time.Second
				if m.Kind == store.MachineSSH {
					window = 150 * time.Second
				}
				mi.Online = m.LastSeenAt != nil && time.Since(*m.LastSeenAt) < window
				for _, r := range running[m.ID] {
					mi.Running = append(mi.Running, fmt.Sprintf("%s #%d / %s", r.Pipeline, r.Number, r.JobName))
				}
				out.Machines = append(out.Machines, mi)
			}
			return nil, out, nil
		})

	type fileOut struct {
		Path    string `json:"path"`
		Exists  bool   `json:"exists"`
		BaseSHA string `json:"baseSha" jsonschema:"pass this to commit_pipeline"`
		Content string `json:"content"`
	}
	sdk.AddTool(s, readOnly("get_pipeline_file", "Read pipeline file", "The current remora.yml from the pipeline's branch, plus the commit it was read at."),
		func(ctx context.Context, req *sdk.CallToolRequest, in PipelineRef) (*sdk.CallToolResult, fileOut, error) {
			p, err := e.Store.GetPipeline(ctx, in.Pipeline)
			if err != nil {
				return nil, fileOut{}, fmt.Errorf("pipeline %q not found", in.Pipeline)
			}
			src, err := e.Source(p)
			if err != nil {
				return nil, fileOut{}, err
			}
			head, err := e.Repos.Head(ctx, src)
			if err != nil {
				return nil, fileOut{}, err
			}
			out := fileOut{Path: p.Path, BaseSHA: head.SHA}
			data, err := e.Repos.ReadFile(ctx, src, head.SHA, p.Path)
			if err == nil {
				out.Exists, out.Content = true, string(data)
			} else if !errors.Is(err, repo.ErrFileNotFound) {
				return nil, out, err
			}
			return nil, out, nil
		})

	type validateIn struct {
		Content string `json:"content" jsonschema:"full remora.yml content"`
	}
	sdk.AddTool(s, readOnly("validate_pipeline", "Validate pipeline", "Check a remora.yml without committing it. Returns problems with line numbers and the job graph in dependency order."),
		func(ctx context.Context, req *sdk.CallToolRequest, in validateIn) (*sdk.CallToolResult, struct {
			Valid    bool              `json:"valid"`
			Problems pipeline.Problems `json:"problems"`
			Stages   [][]string        `json:"stages,omitempty"`
		}, error) {
			var out struct {
				Valid    bool              `json:"valid"`
				Problems pipeline.Problems `json:"problems"`
				Stages   [][]string        `json:"stages,omitempty"`
			}
			pl, problems := pipeline.Parse([]byte(in.Content))
			out.Valid, out.Problems = !problems.HasErrors(), problems
			if out.Problems == nil {
				out.Problems = pipeline.Problems{}
			}
			if out.Valid {
				for _, st := range pl.Stages() {
					var keys []string
					for _, j := range st {
						keys = append(keys, j.Key)
					}
					out.Stages = append(out.Stages, keys)
				}
			}
			return nil, out, nil
		})

	type commitIn struct {
		Pipeline string `json:"pipeline" jsonschema:"pipeline slug"`
		Content  string `json:"content" jsonschema:"full new remora.yml content"`
		BaseSHA  string `json:"baseSha" jsonschema:"baseSha from get_pipeline_file; the commit fails if the branch moved"`
		Message  string `json:"message" jsonschema:"commit message explaining the change"`
		Trigger  bool   `json:"trigger,omitempty" jsonschema:"start a build from the new commit"`
	}
	sdk.AddTool(s, mutating("commit_pipeline", "Commit pipeline change", "Validate and commit a new remora.yml to the pipeline's branch (a real Git commit). Refuses invalid files and stale baseSha. Needs write scope.", false),
		func(ctx context.Context, req *sdk.CallToolRequest, in commitIn) (*sdk.CallToolResult, struct {
			Commit string       `json:"commit"`
			Build  *BuildDetail `json:"build,omitempty"`
		}, error) {
			var out struct {
				Commit string       `json:"commit"`
				Build  *BuildDetail `json:"build,omitempty"`
			}
			if err := require(req, store.ScopeWrite); err != nil {
				return nil, out, err
			}
			if strings.TrimSpace(in.Message) == "" {
				return nil, out, errors.New("message is required: say what changed and why")
			}
			if _, problems := pipeline.Parse([]byte(in.Content)); problems.HasErrors() {
				return nil, out, fmt.Errorf("not committed — %v", problems.Err())
			}
			p, err := e.Store.GetPipeline(ctx, in.Pipeline)
			if err != nil {
				return nil, out, fmt.Errorf("pipeline %q not found", in.Pipeline)
			}
			src, err := e.Source(p)
			if err != nil {
				return nil, out, err
			}
			c, err := e.Repos.CommitFile(ctx, src, in.BaseSHA, p.Path, []byte(in.Content), in.Message+"\n\nCommitted via Remora MCP by "+who(req).name, who(req).name, "")
			if err != nil {
				return nil, out, err
			}
			_ = e.Store.SetPipelineLastSHA(ctx, p.ID, c.SHA)
			out.Commit = c.SHA
			if in.Trigger {
				b, err := e.Trigger(ctx, p, engine.TriggerOpts{Trigger: "mcp", Actor: who(req).name, Commit: c})
				if err != nil {
					return nil, out, fmt.Errorf("committed %s but the build failed to start: %w", shortSHA(c.SHA), err)
				}
				d := detail(b)
				out.Build = &d
			}
			return nil, out, nil
		})

	return s
}

func mustPipelineID(ctx context.Context, e *engine.Engine, ref string) string {
	p, err := e.Store.GetPipeline(ctx, ref)
	if err != nil {
		return "-" // matches nothing
	}
	return p.ID
}
