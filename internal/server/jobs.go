package server

import (
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/OmChauhan9/evalboard/internal/eval"
)

const maxRetainedJobs = 50

// StreamEvent is one SSE payload emitted while an async benchmark run executes.
type StreamEvent struct {
	Type       string `json:"type"`
	JobID      string `json:"job_id"`
	RunID      int64  `json:"run_id,omitempty"`
	Suite      string `json:"suite,omitempty"`
	Total      int    `json:"total,omitempty"`
	Completed  int    `json:"completed,omitempty"`
	CaseIndex  int    `json:"case_index,omitempty"`
	CaseID     string `json:"case_id,omitempty"`
	Status     string `json:"status,omitempty"`
	DurationMs int64  `json:"duration_ms,omitempty"`
	Passed     int    `json:"passed,omitempty"`
	Failed     int    `json:"failed,omitempty"`
	Errored    int    `json:"errored,omitempty"`
	Error      string `json:"error,omitempty"`
}

func fromEvalEvent(jobID string, ev eval.Event) StreamEvent {
	return StreamEvent{
		Type:       string(ev.Type),
		JobID:      jobID,
		Suite:      ev.Suite,
		Total:      ev.Total,
		Completed:  ev.Completed,
		CaseIndex:  ev.CaseIndex,
		CaseID:     ev.CaseID,
		Status:     ev.Status,
		DurationMs: ev.DurationMs,
		Passed:     ev.Passed,
		Failed:     ev.Failed,
		Errored:    ev.Errored,
		Error:      ev.Error,
	}
}

type runJob struct {
	id string

	mu     sync.Mutex
	events []StreamEvent
	subs   map[chan StreamEvent]struct{}
	done   bool
}

func newRunJob(id string) *runJob {
	return &runJob{
		id:   id,
		subs: map[chan StreamEvent]struct{}{},
	}
}

func (j *runJob) publish(ev StreamEvent, terminal bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.done {
		return
	}
	j.events = append(j.events, ev)
	for ch := range j.subs {
		select {
		case ch <- ev:
		default:
		}
	}
	if terminal {
		j.done = true
		for ch := range j.subs {
			close(ch)
			delete(j.subs, ch)
		}
	}
}

// subscribe atomically returns a snapshot of past events plus a channel for
// subsequent events (nil if the job already completed) and an unsubscribe func.
func (j *runJob) subscribe() (replay []StreamEvent, ch <-chan StreamEvent, cancel func()) {
	j.mu.Lock()
	defer j.mu.Unlock()

	replay = make([]StreamEvent, len(j.events))
	copy(replay, j.events)
	if j.done {
		return replay, nil, func() {}
	}
	c := make(chan StreamEvent, 64)
	j.subs[c] = struct{}{}
	return replay, c, func() {
		j.mu.Lock()
		defer j.mu.Unlock()
		if _, ok := j.subs[c]; ok {
			delete(j.subs, c)
			close(c)
		}
	}
}

type jobHub struct {
	seq   atomic.Int64
	mu    sync.RWMutex
	order []string
	jobs  map[string]*runJob
}

func newJobHub() *jobHub {
	return &jobHub{jobs: map[string]*runJob{}}
}

func (h *jobHub) create() *runJob {
	id := fmt.Sprintf("job-%d", h.seq.Add(1))
	j := newRunJob(id)

	h.mu.Lock()
	defer h.mu.Unlock()
	h.jobs[id] = j
	h.order = append(h.order, id)
	for len(h.order) > maxRetainedJobs {
		oldest := h.order[0]
		if oldJob := h.jobs[oldest]; oldJob != nil {
			oldJob.mu.Lock()
			isDone := oldJob.done
			oldJob.mu.Unlock()
			if !isDone {
				break
			}
		}
		delete(h.jobs, oldest)
		h.order = h.order[1:]
	}
	return j
}

func (h *jobHub) get(id string) (*runJob, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	j, ok := h.jobs[id]
	return j, ok
}
