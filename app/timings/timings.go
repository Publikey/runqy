// Package timings reports when a task went through each step of its life and how long it
// spent there: entered, waited in pending, ran, finished.
//
// The values come from fields stamped on the task hash (asynq:{queue}:t:<id>), in unix
// milliseconds on the Redis clock: enqueued_at_ms and estimated_wait_ms by the server at
// enqueue; started_at_ms, first_started_at_ms, pending_ms, run_ms, last_run_ms,
// finished_at_ms, worker and attempts by the worker (runqy-worker releases that record
// them). A value nobody recorded is left out.
package timings

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// EnqueuedAtField is stamped by the server when it enqueues a task.
const EnqueuedAtField = "enqueued_at_ms"

// Stamp returns the value of EnqueuedAtField for a task enqueued at t.
func Stamp(t time.Time) string { return strconv.FormatInt(t.UnixMilli(), 10) }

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
	// EstimatedWaitSeconds is the wait the server estimated when the task was enqueued,
	// to compare with PendingSeconds.
	EstimatedWaitSeconds *float64 `json:"estimated_wait_seconds,omitempty"`
	// Worker is the worker that ran the latest attempt (or is running it).
	Worker string `json:"worker,omitempty"`
	// Attempts is the history of the attempts that ended, oldest first (the first 20;
	// AttemptsCount counts them all). Not filled in task lists.
	Attempts      []Attempt `json:"attempts,omitempty"`
	AttemptsCount int       `json:"attempts_count,omitempty"`
	// CancelledBy is set on a task that was cancelled before it ran ("client" or "admin"),
	// with CancelledAt. Such a task is archived; FinishedAt is the same moment.
	CancelledBy string     `json:"cancelled_by,omitempty"`
	CancelledAt *time.Time `json:"cancelled_at,omitempty"`
}

// Attempt is one run of the task by a worker.
type Attempt struct {
	StartedAt  *time.Time `json:"started_at,omitempty"`
	RunSeconds float64    `json:"run_seconds"`
	Worker     string     `json:"worker,omitempty"`
	// Outcome is completed, retry (failed, retried later), failed (failed for good),
	// pending_timeout (archived without running) or lease_expired (its worker was lost).
	Outcome string `json:"outcome"`
	Error   string `json:"error,omitempty"`
}

// ListFields are the task hash fields Compute reads for a task in a list; Fields adds the
// attempt history, for a single task.
var (
	ListFields = []string{
		EnqueuedAtField, "first_started_at_ms", "started_at_ms", "finished_at_ms",
		"pending_ms", "run_ms", "last_run_ms", "pending_since",
		"estimated_wait_ms", "worker", "attempts_n",
		"cancelled_by", "cancelled_at_ms",
	}
	Fields = append(append([]string(nil), ListFields...), "attempts")
)

// Read loads a task's timings. now must be on the Redis clock (Clock.Now), like the
// stored timestamps. It returns nil when nothing was recorded.
func Read(ctx context.Context, rdb redis.UniversalClient, queue, id, state string, now time.Time) (*Timings, error) {
	vals, err := rdb.HMGet(ctx, "asynq:{"+queue+"}:t:"+id, Fields...).Result()
	if err != nil {
		return nil, err
	}
	return Compute(FieldMap(Fields, vals), state, now), nil
}

// FieldMap pairs the result of HMGET <key> names... with the field names.
func FieldMap(names []string, vals []interface{}) map[string]string {
	m := make(map[string]string, len(names))
	for i, v := range vals {
		if s, ok := v.(string); ok && i < len(names) {
			m[names[i]] = s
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

	if est, ok := num("estimated_wait_ms"); ok {
		t.EstimatedWaitSeconds = secs(est)
	}
	t.Worker = fields["worker"]
	if n, ok := num("attempts_n"); ok {
		t.AttemptsCount = int(n)
	}
	// A cancelled task run again from the dashboard is not cancelled anymore.
	if state == StateArchived && fields["cancelled_by"] != "" {
		t.CancelledBy = fields["cancelled_by"]
		t.CancelledAt = at("cancelled_at_ms")
	}
	if raw := fields["attempts"]; raw != "" {
		var stored []struct {
			StartedMs int64  `json:"started_at_ms"`
			RunMs     int64  `json:"run_ms"`
			Worker    string `json:"worker"`
			Outcome   string `json:"outcome"`
			Error     string `json:"error"`
		}
		if json.Unmarshal([]byte(raw), &stored) == nil {
			for _, a := range stored {
				at := Attempt{RunSeconds: float64(a.RunMs) / 1000, Worker: a.Worker, Outcome: a.Outcome, Error: a.Error}
				if a.StartedMs > 0 {
					st := time.UnixMilli(a.StartedMs).UTC()
					at.StartedAt = &st
				}
				t.Attempts = append(t.Attempts, at)
			}
		}
	}

	if t.EnqueuedAt == nil && t.FirstStartedAt == nil && t.StartedAt == nil && t.FinishedAt == nil &&
		t.PendingSeconds == nil && t.RunSeconds == nil && t.TotalSeconds == nil &&
		t.EstimatedWaitSeconds == nil && t.Worker == "" && len(t.Attempts) == 0 && t.CancelledBy == "" {
		return nil
	}
	return t
}
