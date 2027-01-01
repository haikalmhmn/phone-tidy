package main

import (
	"context"
	"sync"
	"sync/atomic"
)

// Job is the one long task running, if any.
type Job struct {
	mu     sync.Mutex
	title  string
	text   string
	state  string // running, done, failed, stopped
	errs   []string
	nerr   int
	done   atomic.Int64
	total  atomic.Int64
	ctx    context.Context
	cancel context.CancelFunc
}

type jobView struct {
	Title  string   `json:"title"`
	Text   string   `json:"text"`
	State  string   `json:"state"`
	Done   int64    `json:"done"`
	Total  int64    `json:"total"`
	Errors []string `json:"errors"`
	NErr   int      `json:"nerr"`
}

func (j *Job) say(s string) { j.mu.Lock(); j.text = s; j.mu.Unlock() }
func (j *Job) fail(s string) {
	j.mu.Lock()
	if j.nerr++; len(j.errs) < 50 {
		j.errs = append(j.errs, s)
	}
	j.mu.Unlock()
}

func (j *Job) view() *jobView {
	if j == nil {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return &jobView{j.title, j.text, j.state, j.done.Load(), j.total.Load(), append([]string{}, j.errs...), j.nerr}
}

func (j *Job) running() bool { return j != nil && j.view().State == "running" }

// start runs f in the background. f returns the closing sentence.
func (a *app) start(title string, f func(*Job) (string, error)) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.job.running() {
		return errText("Something is still running. Let it finish or stop it first.")
	}
	j := &Job{title: title, state: "running"}
	j.ctx, j.cancel = context.WithCancel(context.Background())
	a.job = j
	go func() {
		defer j.cancel()
		msg, err := f(j)
		j.mu.Lock()
		defer j.mu.Unlock()
		switch {
		case j.ctx.Err() != nil:
			j.state, j.text = "stopped", "Stopped. Finished files are kept, so you can carry on later."
		case err != nil:
			j.state, j.text = "failed", err.Error()
		default:
			j.state, j.text = "done", msg
		}
	}()
	return nil
}
