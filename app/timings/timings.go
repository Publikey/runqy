// Package timings reports when a task went through each step of its life and how long it
// spent there: entered, waited in pending, ran, finished.
//
// The values come from fields stamped on the task hash (asynq:{queue}:t:<id>), in unix
// milliseconds: enqueued_at_ms by the server at enqueue; started_at_ms,
// first_started_at_ms, pending_ms, run_ms, last_run_ms and finished_at_ms by the worker
// (runqy-worker releases that record them). A value nobody recorded is left out.
package timings

import (
	"context"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// EnqueuedAtField is stamped by the server when it enqueues a task.
const EnqueuedAtField = "enqueued_at_ms"

// Now returns the value of EnqueuedAtField for a task enqueued now.
func Now() string { return strconv.FormatInt(time.Now().UnixMilli(), 10) }

// Task states the timings depend on.
const (
	StatePending   = "pending"
	StateActive    = "active"
	StateCompleted = "completed"
	StateArchived  = "archived"
)

// Timings is the timeline of one task. Durations are in seconds. While the task is not
// finished, the duration of its current step and the total keep growing: they are
// measured up to the time of the request.
type Timings struct {
	// EnqueuedAt is when the server accepted the task.
	EnqueuedAt *time.Time `json:"enqueued_at,omitempty"`
	// FirstStartedAt is when a worker first picked the task; StartedAt is the start of its
	// latest attempt (the same unless the task was retried).
	FirstStartedAt *time.Time `json:"first_started_at,omitempty"`
	StartedAt      *time.Time `json:"started_at,omitempty"`
	// FinishedAt is when the task completed or failed for good.
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	// PendingSeconds is the time spent waiting for a worker, all attempts together.
	PendingSeconds *float64 `json:"pending_seconds,omitempty"`
	// RunSeconds is the time spent running, all attempts together; LastRunSeconds is the
	// latest finished attempt alone.
	RunSeconds     *float64 `json:"run_seconds,omitempty"`
	LastRunSeconds *float64 `json:"last_run_seconds,omitempty"`
	// TotalSeconds goes from EnqueuedAt to FinishedAt (or to now). With retries it also
	// includes the delays between attempts.
	TotalSeconds *float64 `json:"total_seconds,omitempty"`
}

// Fields are the task hash fields Compute reads.
var Fields = []string{
	EnqueuedAtField, "first_started_at_ms", "started_at_ms", "finished_at_ms",
	"pending_ms", "run_ms", "last_run_ms", "pending_since",
}

// Read loads a task's timings. It returns nil when nothing was recorded.
func Read(ctx context.Context, rdb redis.UniversalClient, queue, id, state string, now time.Time) (*Timings, error) {
	vals, err := rdb.HMGet(ctx, "asynq:{"+queue+"}:t:"+id, Fields...).Result()
	if err != nil {
		return nil, err
	}
	return Compute(FieldMap(vals), state, now), nil
}

// FieldMap pairs the result of HMGET <key> Fields... with the field names.
func FieldMap(vals []interface{}) map[string]string {
	m := make(map[string]string, len(Fields))
	for i, v := range vals {
		if s, ok := v.(string); ok && i < len(Fields) {
			m[Fields[i]] = s
		}
	}
	return m
}

// Compute builds the timings from the task hash fields, for a task in the given state.
func Compute(fields map[string]string, state string, now time.Time) *Timings {
	num := func(name string) (int64, bool) {
		n, err := strconv.ParseInt(fields[name], 10, 64)
		return n, err == nil && n >= 0 && fields[name] != ""
	}
	at := func(name string) *time.Time {
		ms, ok := num(name)
		if !ok || ms == 0 {
			return nil
		}
		t := time.UnixMilli(ms).UTC()
		return &t
	}
	secs := func(ms int64) *float64 {
		if ms < 0 {
			ms = 0
		}
		s := float64(ms) / 1000
		return &s
	}

	t := &Timings{
		EnqueuedAt:     at(EnqueuedAtField),
		FirstStartedAt: at("first_started_at_ms"),
		StartedAt:      at("started_at_ms"),
		FinishedAt:     at("finished_at_ms"),
	}
	finished := state == StateCompleted || state == StateArchived
	if !finished {
		// A task run again from the dashboard keeps its previous end: not its end anymore.
		t.FinishedAt = nil
	}

	pendingMs, havePending := num("pending_ms")
	if state == StatePending {
		// pending_since is in nanoseconds (seconds from workers before v0.3.2).
		if since, ok := num("pending_since"); ok && since > 0 {
			if since < 1e12 {
				since *= 1e9
			}
			pendingMs += now.Sub(time.Unix(0, since)).Milliseconds()
			havePending = true
		}
	}
	if havePending {
		t.PendingSeconds = secs(pendingMs)
	}

	runMs, haveRun := num("run_ms")
	if state == StateActive && t.StartedAt != nil {
		runMs += now.Sub(*t.StartedAt).Milliseconds()
		haveRun = true
	}
	if haveRun {
		t.RunSeconds = secs(runMs)
	}
	if last, ok := num("last_run_ms"); ok {
		t.LastRunSeconds = secs(last)
	}

	if t.EnqueuedAt != nil {
		switch {
		case t.FinishedAt != nil:
			t.TotalSeconds = secs(t.FinishedAt.Sub(*t.EnqueuedAt).Milliseconds())
		case !finished:
			t.TotalSeconds = secs(now.Sub(*t.EnqueuedAt).Milliseconds())
		}
	}

	if *t == (Timings{}) {
		return nil
	}
	return t
}
