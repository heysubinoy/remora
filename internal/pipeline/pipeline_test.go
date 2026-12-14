package pipeline

import (
	"strings"
	"testing"
	"time"
)

const valid = `version: 1
name: api
on:
  push:
    branches: [main]
env:
  GO_VERSION: "1.26"
jobs:
  # unit tests first
  test:
    runs-on: [linux, go]
    steps:
      - go vet ./...
      - name: Unit tests
        run: go test -race ./...
        timeout: 10m
  image:
    needs: test
    runs-on: docker
    image: golang:1.26
    steps:
      - run: |
          make image
          make push
  deploy:
    needs: [image]
    if: branch == "main" && trigger != "schedule"
    approval: required
    steps: [ "./deploy.sh" ]
`

func TestParseValid(t *testing.T) {
	pl, probs := Parse([]byte(valid))
	if probs.HasErrors() {
		t.Fatalf("unexpected problems: %v", probs)
	}
	if got := len(pl.Jobs); got != 3 {
		t.Fatalf("jobs = %d, want 3", got)
	}
	if pl.Jobs[0].Key != "test" || pl.Jobs[2].Key != "deploy" {
		t.Errorf("jobs not in file order: %v, %v", pl.Jobs[0].Key, pl.Jobs[2].Key)
	}
	test := pl.Job("test")
	if test.Line != 10 {
		t.Errorf("test.Line = %d, want 10", test.Line)
	}
	if test.Steps[1].Timeout != 10*time.Minute {
		t.Errorf("step timeout = %v", test.Steps[1].Timeout)
	}
	if test.Steps[0].Run != "go vet ./..." {
		t.Errorf("shorthand step = %q", test.Steps[0].Run)
	}
	img := pl.Job("image")
	if len(img.Needs) != 1 || img.Needs[0] != "test" {
		t.Errorf("scalar needs not normalized: %v", img.Needs)
	}
	if img.EndLine < img.Line+6 {
		t.Errorf("image.EndLine = %d should cover the block scalar (line %d+)", img.EndLine, img.Line)
	}
	if !pl.Job("deploy").Approval {
		t.Error("approval not parsed")
	}
	stages := pl.Stages()
	if len(stages) != 3 || stages[2][0].Key != "deploy" {
		t.Errorf("stages wrong: %d", len(stages))
	}
}

func TestParseProblems(t *testing.T) {
	cases := []struct {
		name, src, want string
		line            int
	}{
		{"syntax", "version: 1\njobs:\n  a: [\n", "YAML syntax", 0},
		{"no version", "jobs:\n  a:\n    steps: [x]\n", "missing `version: 1`", 1},
		{"bad version", "version: 2\njobs:\n  a:\n    steps: [x]\n", "unsupported version", 1},
		{"unknown key", "version: 1\njobs:\n  a:\n    stepz: [x]\n", `unknown key "stepz"`, 4},
		{"no steps", "version: 1\njobs:\n  a:\n    runs-on: linux\n", "has no `steps`", 3},
		{"missing need", "version: 1\njobs:\n  a:\n    needs: b\n    steps: [x]\n", `needs "b", which does not exist`, 3},
		{"self need", "version: 1\njobs:\n  a:\n    needs: a\n    steps: [x]\n", "cannot depend on itself", 3},
		{"cycle", "version: 1\njobs:\n  a:\n    needs: b\n    steps: [x]\n  b:\n    needs: a\n    steps: [x]\n", "dependency cycle", 0},
		{"bad name", "version: 1\njobs:\n  Build:\n    steps: [x]\n", "must be lowercase", 3},
		{"bad duration", "version: 1\njobs:\n  a:\n    timeout: soon\n    steps: [x]\n", "invalid duration", 4},
		{"bad if", "version: 1\njobs:\n  a:\n    if: branch = main\n    steps: [x]\n", "`if`", 4},
		{"unknown var", "version: 1\njobs:\n  a:\n    if: env == \"x\"\n    steps: [x]\n", "unknown variable", 4},
		{"approval", "version: 1\njobs:\n  a:\n    approval: yes\n    steps: [x]\n", "only accepts `required`", 4},
		{"empty run", "version: 1\njobs:\n  a:\n    steps:\n      - name: x\n", "needs a `run`", 5},
		{"empty", "", "file is empty", 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, probs := Parse([]byte(c.src))
			if !probs.HasErrors() {
				t.Fatalf("expected an error containing %q", c.want)
			}
			found := false
			for _, p := range probs {
				if strings.Contains(p.Message, c.want) {
					found = true
					if c.line > 0 && p.Line != c.line {
						t.Errorf("line = %d, want %d (%s)", p.Line, c.line, p.Message)
					}
				}
			}
			if !found {
				t.Errorf("no problem containing %q in %v", c.want, probs)
			}
		})
	}
}

func TestCondition(t *testing.T) {
	vars := map[string]string{"branch": "main", "trigger": "push"}
	cases := map[string]bool{
		``:                                     true,
		`branch == "main"`:                     true,
		`branch != "main"`:                     false,
		`branch == "dev" || trigger == "push"`: true,
		`branch == "main" && trigger == "manual"`:                      false,
		`(branch == "x" || branch == "main") && trigger != 'schedule'`: true,
	}
	for src, want := range cases {
		c, err := ParseCondition(src)
		if err != nil {
			t.Fatalf("%q: %v", src, err)
		}
		if got := c.Eval(vars); got != want {
			t.Errorf("%q = %v, want %v", src, got, want)
		}
	}
	for _, bad := range []string{`branch`, `branch ==`, `branch == main`, `(branch == "a"`, `branch == "a" &&`, `"a" == branch`} {
		if _, err := ParseCondition(bad); err == nil {
			t.Errorf("%q: expected error", bad)
		}
	}
}

func TestSecretsAndPullRequestTrigger(t *testing.T) {
	pl, probs := Parse([]byte(`version: 1
on:
  push:
  pull_request:
    branches: [main, release]
jobs:
  deploy:
    secrets: [NPM_TOKEN, AWS_KEY]
    steps: [make deploy]
`))
	if probs.HasErrors() {
		t.Fatal(probs.Err())
	}
	if pl.On.PullRequest == nil || len(pl.On.PullRequest.Branches) != 2 || pl.On.Push == nil {
		t.Fatalf("triggers: %+v", pl.On)
	}
	if got := pl.Jobs[0].Secrets; len(got) != 2 || got[0] != "NPM_TOKEN" {
		t.Fatalf("secrets: %v", got)
	}

	for src, want := range map[string]string{
		"version: 1\njobs:\n  a:\n    secrets: [npm-token]\n    steps: [x]\n":                  "UPPER_SNAKE_CASE",
		"version: 1\njobs:\n  a:\n    secrets: [A_B, A_B]\n    steps: [x]\n":                   "listed twice",
		"version: 1\njobs:\n  a:\n    secrets: [TOKEN]\n    env: {TOKEN: x}\n    steps: [x]\n": "both an env variable and a secret",
		"version: 1\non:\n  pull_request: yes\njobs:\n  a:\n    steps: [x]\n":                  "must be a mapping",
	} {
		_, probs := Parse([]byte(src))
		if !probs.HasErrors() || !strings.Contains(probs.Err().Error(), want) {
			t.Errorf("want error containing %q for:\n%s\ngot %v", want, src, probs.Err())
		}
	}
}
