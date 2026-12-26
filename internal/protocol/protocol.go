// Package protocol defines the wire types between the Remora server and its
// machines. Agents only make outbound HTTPS requests: no inbound ports, so a
// machine behind NAT or a firewall can join with one command.
//
//	POST /agent/v1/register          join token  -> agent token
//	POST /agent/v1/lease             long-poll for the next job
//	GET  /agent/v1/jobs/{id}/source  tar.gz of the repo at the build's commit
//	POST /agent/v1/jobs/{id}/logs    append output (raw body)
//	POST /agent/v1/jobs/{id}/step    step started / finished
//	POST /agent/v1/jobs/{id}/heartbeat  -> {cancel: bool}
//	POST /agent/v1/jobs/{id}/complete   final result
package protocol

import "time"

// Version is bumped on incompatible changes.
const Version = "1"

type RegisterRequest struct {
	JoinToken string   `json:"joinToken"`
	Name      string   `json:"name"`
	Labels    []string `json:"labels"`
	Facts     Facts    `json:"facts"`
	// Slots is how many jobs the agent runs at once; it becomes the machine's
	// starting concurrency (still adjustable in the UI).
	Slots int `json:"slots,omitempty"`
}

type RegisterResponse struct {
	MachineID  string `json:"machineId"`
	Name       string `json:"name"`
	AgentToken string `json:"agentToken"`
}

// Facts are self-reported by the machine on every lease call.
type Facts struct {
	OS         string   `json:"os"`
	Arch       string   `json:"arch"`
	Hostname   string   `json:"hostname"`
	Version    string   `json:"version"`
	AutoLabels []string `json:"autoLabels"` // e.g. linux, amd64, docker
}

type LeaseRequest struct {
	Facts Facts `json:"facts"`
	// WaitSeconds is how long the server may hold the request open.
	WaitSeconds int `json:"waitSeconds"`
}

// Assignment is a job handed to a machine. Empty response (204) = no work.
type Assignment struct {
	JobID       string            `json:"jobId"`
	JobKey      string            `json:"jobKey"`
	BuildID     string            `json:"buildId"`
	BuildNumber int               `json:"buildNumber"`
	Pipeline    string            `json:"pipeline"`
	Branch      string            `json:"branch"`
	SHA         string            `json:"sha"`
	Image       string            `json:"image,omitempty"`
	Env         map[string]string `json:"env"`
	// Secrets are exported like Env but masked in the job's log output.
	Secrets   map[string]string `json:"secrets,omitempty"`
	Steps     []Step            `json:"steps"`
	Timeout   time.Duration     `json:"timeout"`
	HasSource bool              `json:"hasSource"`
}

type Step struct {
	Name    string            `json:"name"`
	Run     string            `json:"run"`
	Env     map[string]string `json:"env,omitempty"`
	Timeout time.Duration     `json:"timeout,omitempty"`
}

type StepUpdate struct {
	Index    int    `json:"index"`
	Status   string `json:"status"` // running, success, failed, cancelled
	ExitCode *int   `json:"exitCode,omitempty"`
}

type HeartbeatResponse struct {
	Cancel bool `json:"cancel"`
}

type CompleteRequest struct {
	Status   string `json:"status"` // success, failed, cancelled
	ExitCode *int   `json:"exitCode,omitempty"`
	Error    string `json:"error,omitempty"`
}
