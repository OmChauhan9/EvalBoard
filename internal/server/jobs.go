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

	mu      sync.Mutex
	events  []StreamEvent
	waiters map[chan struct{}]struct{}
	done    bool
}

func newRunJob(id string) *runJob {
	return &runJob{
		id:      id,
		waiters: map[chan struct{}]struct{}{},
	}
}

func (j *runJob) publish(ev StreamEvent, terminal bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.done {
		return
	}
	j.events = append(j.events, ev)
	for ch := range j.waiters {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	if terminal {
		j.done = true
		for ch := range j.waiters {
			close(ch)
			delete(j.waiters, ch)
		}
	}
}

// watch registers a 1-buffered notification channel woken whenever new events
// are appended (and closed on completion). Callers read events by cursor via
// snapshot, so no event (including run_completed) is ever dropped under load.
func (j *runJob) watch() (notify <-chan struct{}, cancel func()) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.done {
		return nil, func() {}
	}
	c := make(chan struct{}, 1)
	j.waiters[c] = struct{}{}
	return c, func() {
		j.mu.Lock()
		defer j.mu.Unlock()
		if _, ok := j.waiters[c]; ok {
			delete(j.waiters, c)
			close(c)
		}
	}
}

func (j *runJob) snapshot(from int) (batch []StreamEvent, done bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if from < len(j.events) {
		batch = make([]StreamEvent, len(j.events)-from)
		copy(batch, j.events[from:])
	}
	return batch, j.done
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
