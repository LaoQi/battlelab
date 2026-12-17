package vbash

import (
	"context"
	"sync"
)

type job struct {
	pid      int
	done     chan struct{}
	code     int
	consumed bool
}

func (j *job) finish(code int) {
	j.code = code
	close(j.done)
}

func (j *job) wait(ctx context.Context) (int, error) {
	select {
	case <-ctx.Done():
		return 130, ctx.Err()
	case <-j.done:
		if err := ctx.Err(); err != nil {
			return 130, err
		}
		return j.code, nil
	}
}

type jobTable struct {
	mu      sync.Mutex
	items   []*job
	prevPID int
	sub     map[int]*job
}

func newJobTable() *jobTable {
	return &jobTable{sub: map[int]*job{}}
}

func (t *jobTable) add(j *job) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.items = append(t.items, j)
	if j.pid != 0 {
		t.sub[j.pid] = j
		t.prevPID = j.pid
	}
}

func (t *jobTable) pending() []*job {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]*job, 0, len(t.items))
	for _, j := range t.items {
		if !j.consumed {
			out = append(out, j)
		}
	}
	return out
}

func (t *jobTable) byPid(pid int) *job {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sub[pid]
}

func (t *jobTable) lastPid() (int, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.prevPID, t.prevPID != 0
}

func (t *jobTable) consume(j *job) {
	t.mu.Lock()
	defer t.mu.Unlock()
	j.consumed = true
	if t.sub[j.pid] == j {
		delete(t.sub, j.pid)
	}
}

func (r *Runner) initJobs() {
	if r.jobs != nil {
		return
	}
	r.jobs = newJobTable()
	r.Env.jobs = r.jobs
}
