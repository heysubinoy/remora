// Package pipeline defines the remora.yml format: parsing, validation and
// dependency ordering. It is the single source of truth for the format —
// the API, the MCP server and the web editor all validate through it.
package pipeline

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// DefaultPath is where Remora looks for a pipeline inside a repository.
const DefaultPath = "remora.yml"

// Pipeline is a parsed remora.yml.
type Pipeline struct {
	Version int               `json:"version"`
	Name    string            `json:"name,omitempty"`
	On      Triggers          `json:"on"`
	Env     map[string]string `json:"env,omitempty"`
	Jobs    []*Job            `json:"jobs"` // in file order
}

// Triggers decide when builds start automatically. Manual and API/MCP
// triggers are always allowed.
type Triggers struct {
	Push        *PushTrigger `json:"push,omitempty"`
	PullRequest *PushTrigger `json:"pullRequest,omitempty"` // Branches = target (base) branches
}

type PushTrigger struct {
	Branches []string `json:"branches,omitempty"` // empty = the pipeline's tracked branch
}

// Job is a unit of work scheduled onto exactly one machine.
type Job struct {
	Key      string            `json:"key"`
	Name     string            `json:"name,omitempty"`
	RunsOn   []string          `json:"runsOn,omitempty"` // labels the machine must all have; empty = any
	Needs    []string          `json:"needs,omitempty"`
	Image    string            `json:"image,omitempty"` // run steps inside this container image
	Env      map[string]string `json:"env,omitempty"`
	If       string            `json:"if,omitempty"`
	Approval bool              `json:"approval,omitempty"`
	Timeout  time.Duration     `json:"timeout,omitempty"`
	Secrets  []string          `json:"secrets,omitempty"` // pipeline secrets exposed as env vars
	Steps    []Step            `json:"steps"`
	Line     int               `json:"line"`    // line of the job key, for editor linking
	EndLine  int               `json:"endLine"` // last line belonging to the job
}

// DisplayName is what the UI shows for a job.
func (j *Job) DisplayName() string {
	if j.Name != "" {
		return j.Name
	}
	return j.Key
}

type Step struct {
	Name    string            `json:"name,omitempty"`
	Run     string            `json:"run"`
	Env     map[string]string `json:"env,omitempty"`
	Timeout time.Duration     `json:"timeout,omitempty"`
}

// Label returns the step name, or the first line of its command.
func (s Step) Label() string {
	if s.Name != "" {
		return s.Name
	}
	first, _, _ := strings.Cut(strings.TrimSpace(s.Run), "\n")
	if len(first) > 60 {
		first = first[:57] + "..."
	}
	return first
}

// Severity of a validation problem.
type Severity string

const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
)

// Problem is a validation finding tied to a location in the file.
type Problem struct {
	Line     int      `json:"line"`
	Column   int      `json:"column"`
	Path     string   `json:"path"`
	Message  string   `json:"message"`
	Severity Severity `json:"severity"`
}

func (p Problem) String() string {
	return fmt.Sprintf("line %d: %s", p.Line, p.Message)
}

// Problems is a list of findings.
type Problems []Problem

// HasErrors reports whether any problem is an error (not a warning).
func (ps Problems) HasErrors() bool {
	for _, p := range ps {
		if p.Severity == SeverityError {
			return true
		}
	}
	return false
}

// Err returns the problems as an error, or nil if there are no errors.
func (ps Problems) Err() error {
	if !ps.HasErrors() {
		return nil
	}
	var msgs []string
	for _, p := range ps {
		if p.Severity == SeverityError {
			msgs = append(msgs, p.String())
		}
	}
	return fmt.Errorf("invalid pipeline: %s", strings.Join(msgs, "; "))
}

var (
	jobKeyRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	secretNameRe = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,127}$`)
	yamlErrRe    = regexp.MustCompile(`^yaml: line (\d+): (.*)$`)
)

// Parse parses and validates a remora.yml. It always returns every problem it
// finds; the pipeline is usable only when problems.HasErrors() is false.
func Parse(src []byte) (*Pipeline, Problems) {
	p := &parser{}
	pl := p.parse(src)
	if pl != nil && !p.problems.HasErrors() {
		p.validateGraph(pl)
	}
	sort.SliceStable(p.problems, func(i, j int) bool { return p.problems[i].Line < p.problems[j].Line })
	return pl, p.problems
}

type parser struct {
	problems Problems
}

func (p *parser) errorf(n *yaml.Node, path, format string, args ...any) {
	p.add(n, path, SeverityError, format, args...)
}

func (p *parser) warnf(n *yaml.Node, path, format string, args ...any) {
	p.add(n, path, SeverityWarning, format, args...)
}

func (p *parser) add(n *yaml.Node, path string, sev Severity, format string, args ...any) {
	line, col := 1, 1
	if n != nil {
		line, col = n.Line, n.Column
	}
	p.problems = append(p.problems, Problem{Line: line, Column: col, Path: path, Message: fmt.Sprintf(format, args...), Severity: sev})
}

func (p *parser) parse(src []byte) *Pipeline {
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		line, msg := 1, strings.TrimPrefix(err.Error(), "yaml: ")
		if m := yamlErrRe.FindStringSubmatch(err.Error()); m != nil {
			fmt.Sscanf(m[1], "%d", &line)
			msg = m[2]
		}
		p.problems = append(p.problems, Problem{Line: line, Column: 1, Message: "YAML syntax: " + msg, Severity: SeverityError})
		return nil
	}
	if len(doc.Content) == 0 {
		p.errorf(nil, "", "file is empty — a pipeline needs at least `version: 1` and one job")
		return nil
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		p.errorf(root, "", "top level must be a mapping (key: value pairs)")
		return nil
	}

	pl := &Pipeline{}
	sawVersion, sawJobs := false, false
	p.eachKey(root, "", map[string]bool{"version": true, "name": true, "on": true, "env": true, "jobs": true}, func(key string, k, v *yaml.Node) {
		switch key {
		case "version":
			sawVersion = true
			if v.Value != "1" {
				p.errorf(v, "version", "unsupported version %q — only `version: 1` exists", v.Value)
			}
			pl.Version = 1
		case "name":
			pl.Name = p.str(v, "name")
		case "env":
			pl.Env = p.strMap(v, "env")
		case "on":
			pl.On = p.triggers(v)
		case "jobs":
			sawJobs = true
			pl.Jobs = p.jobs(v)
		}
	})
	if !sawVersion {
		p.errorf(root, "version", "missing `version: 1`")
	}
	if !sawJobs {
		p.errorf(root, "jobs", "missing `jobs:` — a pipeline needs at least one job")
	}
	return pl
}

// eachKey walks a mapping node, reporting unknown keys and duplicates.
func (p *parser) eachKey(m *yaml.Node, path string, allowed map[string]bool, fn func(key string, k, v *yaml.Node)) {
	seen := map[string]bool{}
	for i := 0; i+1 < len(m.Content); i += 2 {
		k, v := m.Content[i], m.Content[i+1]
		full := joinPath(path, k.Value)
		if seen[k.Value] {
			p.errorf(k, full, "duplicate key %q", k.Value)
			continue
		}
		seen[k.Value] = true
		if allowed != nil && !allowed[k.Value] {
			p.errorf(k, full, "unknown key %q (allowed: %s)", k.Value, keys(allowed))
			continue
		}
		fn(k.Value, k, v)
	}
}

func (p *parser) triggers(v *yaml.Node) Triggers {
	var t Triggers
	if v.Kind != yaml.MappingNode {
		p.errorf(v, "on", "`on` must be a mapping, e.g. `on: { push: { branches: [main] } }`")
		return t
	}
	p.eachKey(v, "on", map[string]bool{"push": true, "pull_request": true}, func(key string, k, val *yaml.Node) {
		tr := &PushTrigger{}
		if key == "push" {
			t.Push = tr
		} else {
			t.PullRequest = tr
		}
		if val.Kind == yaml.ScalarNode && (val.Value == "" || val.Tag == "!!null") {
			return
		}
		path := "on." + key
		if val.Kind != yaml.MappingNode {
			p.errorf(val, path, "`%s` must be a mapping, e.g. `%s: { branches: [main] }`", key, key)
			return
		}
		p.eachKey(val, path, map[string]bool{"branches": true}, func(_ string, _, b *yaml.Node) {
			tr.Branches = p.strList(b, path+".branches")
		})
	})
	return t
}

func (p *parser) jobs(v *yaml.Node) []*Job {
	if v.Kind != yaml.MappingNode {
		p.errorf(v, "jobs", "`jobs` must be a mapping of job names to jobs")
		return nil
	}
	if len(v.Content) == 0 {
		p.errorf(v, "jobs", "`jobs` is empty — add at least one job")
		return nil
	}
	var out []*Job
	p.eachKey(v, "jobs", nil, func(key string, k, val *yaml.Node) {
		path := "jobs." + key
		if !jobKeyRe.MatchString(key) {
			p.errorf(k, path, "job name %q must be lowercase letters, digits, - or _ (max 63 chars)", key)
		}
		j := &Job{Key: key, Line: k.Line, EndLine: lastLine(val)}
		out = append(out, j)
		if val.Kind != yaml.MappingNode {
			p.errorf(val, path, "job %q must be a mapping with at least `steps`", key)
			return
		}
		sawSteps := false
		allowed := map[string]bool{"name": true, "runs-on": true, "needs": true, "image": true, "env": true, "if": true, "approval": true, "timeout": true, "steps": true, "secrets": true}
		p.eachKey(val, path, allowed, func(field string, fk, fv *yaml.Node) {
			fp := path + "." + field
			switch field {
			case "name":
				j.Name = p.str(fv, fp)
			case "runs-on":
				j.RunsOn = p.strList(fv, fp)
			case "needs":
				j.Needs = p.strList(fv, fp)
			case "image":
				j.Image = p.str(fv, fp)
			case "env":
				j.Env = p.strMap(fv, fp)
			case "if":
				j.If = p.str(fv, fp)
				if _, err := ParseCondition(j.If); err != nil {
					p.errorf(fv, fp, "%v", err)
				}
			case "approval":
				s := p.str(fv, fp)
				if s != "required" {
					p.errorf(fv, fp, "`approval` only accepts `required`")
				}
				j.Approval = true
			case "timeout":
				j.Timeout = p.duration(fv, fp)
			case "secrets":
				j.Secrets = p.strList(fv, fp)
				seen := map[string]bool{}
				for _, s := range j.Secrets {
					if !secretNameRe.MatchString(s) {
						p.errorf(fv, fp, "secret name %q must be UPPER_SNAKE_CASE (letters, digits, _)", s)
					}
					if seen[s] {
						p.errorf(fv, fp, "secret %q is listed twice", s)
					}
					seen[s] = true
				}
			case "steps":
				sawSteps = true
				j.Steps = p.steps(fv, fp)
			}
		})
		if !sawSteps {
			p.errorf(k, path+".steps", "job %q has no `steps`", key)
		}
		for _, s := range j.Secrets {
			if _, clash := j.Env[s]; clash {
				p.errorf(k, path+".secrets", "%q is both an env variable and a secret — pick one", s)
			}
		}
	})
	return out
}

func (p *parser) steps(v *yaml.Node, path string) []Step {
	if v.Kind != yaml.SequenceNode {
		p.errorf(v, path, "`steps` must be a list, e.g. `steps: [{ run: make test }]`")
		return nil
	}
	if len(v.Content) == 0 {
		p.errorf(v, path, "`steps` is empty")
	}
	var out []Step
	for i, s := range v.Content {
		sp := fmt.Sprintf("%s[%d]", path, i)
		// Shorthand: a plain string is a `run`.
		if s.Kind == yaml.ScalarNode {
			if strings.TrimSpace(s.Value) == "" {
				p.errorf(s, sp, "step is empty")
			}
			out = append(out, Step{Run: s.Value})
			continue
		}
		if s.Kind != yaml.MappingNode {
			p.errorf(s, sp, "a step must be a command string or a mapping with `run`")
			continue
		}
		var st Step
		p.eachKey(s, sp, map[string]bool{"name": true, "run": true, "env": true, "timeout": true}, func(field string, _, fv *yaml.Node) {
			switch field {
			case "name":
				st.Name = p.str(fv, sp+".name")
			case "run":
				st.Run = p.str(fv, sp+".run")
			case "env":
				st.Env = p.strMap(fv, sp+".env")
			case "timeout":
				st.Timeout = p.duration(fv, sp+".timeout")
			}
		})
		if strings.TrimSpace(st.Run) == "" {
			p.errorf(s, sp+".run", "step needs a `run` command")
		}
		out = append(out, st)
	}
	return out
}

func (p *parser) str(v *yaml.Node, path string) string {
	if v.Kind != yaml.ScalarNode {
		p.errorf(v, path, "`%s` must be a single value", lastSeg(path))
		return ""
	}
	return v.Value
}

func (p *parser) strList(v *yaml.Node, path string) []string {
	switch v.Kind {
	case yaml.ScalarNode:
		if v.Value == "" {
			return nil
		}
		return []string{v.Value}
	case yaml.SequenceNode:
		var out []string
		for _, item := range v.Content {
			if item.Kind != yaml.ScalarNode {
				p.errorf(item, path, "`%s` must be a list of strings", lastSeg(path))
				continue
			}
			out = append(out, item.Value)
		}
		return out
	}
	p.errorf(v, path, "`%s` must be a string or a list of strings", lastSeg(path))
	return nil
}

func (p *parser) strMap(v *yaml.Node, path string) map[string]string {
	if v.Kind != yaml.MappingNode {
		p.errorf(v, path, "`%s` must be a mapping of names to values", lastSeg(path))
		return nil
	}
	out := map[string]string{}
	p.eachKey(v, path, nil, func(key string, _, val *yaml.Node) {
		if val.Kind != yaml.ScalarNode {
			p.errorf(val, path+"."+key, "value for %q must be a string", key)
			return
		}
		out[key] = val.Value
	})
	return out
}

func (p *parser) duration(v *yaml.Node, path string) time.Duration {
	s := p.str(v, path)
	if s == "" {
		return 0
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		p.errorf(v, path, "invalid duration %q — use values like 90s, 10m or 1h", s)
		return 0
	}
	return d
}

// validateGraph checks dependencies once the structure itself is valid.
func (p *parser) validateGraph(pl *Pipeline) {
	byKey := map[string]*Job{}
	for _, j := range pl.Jobs {
		byKey[j.Key] = j
	}
	for _, j := range pl.Jobs {
		for _, n := range j.Needs {
			if n == j.Key {
				p.problems = append(p.problems, Problem{Line: j.Line, Column: 3, Path: "jobs." + j.Key + ".needs", Message: fmt.Sprintf("job %q cannot depend on itself", j.Key), Severity: SeverityError})
			} else if byKey[n] == nil {
				p.problems = append(p.problems, Problem{Line: j.Line, Column: 3, Path: "jobs." + j.Key + ".needs", Message: fmt.Sprintf("job %q needs %q, which does not exist", j.Key, n), Severity: SeverityError})
			}
		}
	}
	if p.problems.HasErrors() {
		return
	}
	if cycle := findCycle(pl); cycle != nil {
		j := byKey[cycle[0]]
		p.problems = append(p.problems, Problem{Line: j.Line, Column: 3, Path: "jobs." + j.Key + ".needs", Message: "dependency cycle: " + strings.Join(cycle, " → "), Severity: SeverityError})
	}
}

// findCycle returns a cycle as a list of job keys (first == last), or nil.
func findCycle(pl *Pipeline) []string {
	const (
		white = iota
		grey
		black
	)
	color := map[string]int{}
	needs := map[string][]string{}
	for _, j := range pl.Jobs {
		needs[j.Key] = j.Needs
	}
	var stack []string
	var cycle []string
	var visit func(k string) bool
	visit = func(k string) bool {
		color[k] = grey
		stack = append(stack, k)
		for _, n := range needs[k] {
			if color[n] == grey {
				for i, s := range stack {
					if s == n {
						cycle = append(append([]string{}, stack[i:]...), n)
						return true
					}
				}
			}
			if color[n] == white && visit(n) {
				return true
			}
		}
		stack = stack[:len(stack)-1]
		color[k] = black
		return false
	}
	for _, j := range pl.Jobs {
		if color[j.Key] == white && visit(j.Key) {
			return cycle
		}
	}
	return nil
}

// Stages groups jobs into dependency levels: stage 0 has no needs, stage N
// depends only on earlier stages. Assumes a valid (acyclic) pipeline.
func (pl *Pipeline) Stages() [][]*Job {
	level := map[string]int{}
	byKey := map[string]*Job{}
	for _, j := range pl.Jobs {
		byKey[j.Key] = j
	}
	var depth func(k string) int
	depth = func(k string) int {
		if d, ok := level[k]; ok {
			return d
		}
		d := 0
		for _, n := range byKey[k].Needs {
			if nd := depth(n) + 1; nd > d {
				d = nd
			}
		}
		level[k] = d
		return d
	}
	var out [][]*Job
	for _, j := range pl.Jobs {
		d := depth(j.Key)
		for len(out) <= d {
			out = append(out, nil)
		}
		out[d] = append(out[d], j)
	}
	return out
}

// Job returns the job with the given key, or nil.
func (pl *Pipeline) Job(key string) *Job {
	for _, j := range pl.Jobs {
		if j.Key == key {
			return j
		}
	}
	return nil
}

func lastLine(n *yaml.Node) int {
	max := n.Line
	for _, c := range n.Content {
		if l := lastLine(c); l > max {
			max = l
		}
	}
	// Multi-line block scalars span more lines than their start line.
	if n.Kind == yaml.ScalarNode && (n.Style == yaml.LiteralStyle || n.Style == yaml.FoldedStyle) {
		max += strings.Count(strings.TrimRight(n.Value, "\n"), "\n") + 1
	}
	return max
}

func joinPath(base, key string) string {
	if base == "" {
		return key
	}
	return base + "." + key
}

func lastSeg(path string) string {
	if i := strings.LastIndex(path, "."); i >= 0 {
		path = path[i+1:]
	}
	if i := strings.Index(path, "["); i >= 0 {
		path = path[:i]
	}
	return path
}

func keys(m map[string]bool) string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return strings.Join(ks, ", ")
}

// ValidSecretName reports whether name can be used as a pipeline secret.
func ValidSecretName(name string) bool { return secretNameRe.MatchString(name) }
