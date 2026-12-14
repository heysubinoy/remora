// Package events is an in-process pub/sub for state changes, consumed by the
// UI's live event stream and by long-polling machines.
package events

import "sync"

// Event types.
const (
	BuildUpdated    = "build"
	JobUpdated      = "job"
	MachineUpdated  = "machine"
	PipelineUpdated = "pipeline"
)

// Event is intentionally small: clients refetch what changed.
type Event struct {
	Type       string `json:"type"`
	PipelineID string `json:"pipelineId,omitempty"`
	BuildID    string `json:"buildId,omitempty"`
	JobID      string `json:"jobId,omitempty"`
	MachineID  string `json:"machineId,omitempty"`
	Status     string `json:"status,omitempty"`
}

type Bus struct {
	mu   sync.Mutex
	subs map[chan Event]struct{}
}

func NewBus() *Bus { return &Bus{subs: map[chan Event]struct{}{}} }

func (b *Bus) Publish(e Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs {
		select {
		case ch <- e:
		default: // drop for slow consumers; the UI also refetches periodically
		}
	}
}

func (b *Bus) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 64)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		delete(b.subs, ch)
		b.mu.Unlock()
	}
}

// Signal is a broadcast "something changed" notifier for waiters.
type Signal struct {
	mu sync.Mutex
	ch chan struct{}
}

func NewSignal() *Signal { return &Signal{ch: make(chan struct{})} }

// C returns a channel closed on the next Broadcast.
func (s *Signal) C() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ch
}

func (s *Signal) Broadcast() {
	s.mu.Lock()
	close(s.ch)
	s.ch = make(chan struct{})
	s.mu.Unlock()
}
