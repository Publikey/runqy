// Package taskcancel cancels tasks that have not started.
//
// A cancelled task is not deleted: it is archived with the cancellation as its last error
// and kept for its ttl_archived, so that whoever enqueued it can still read it and see why
// it never ran. A running task cannot be cancelled: runqy workers do not interrupt tasks.
package taskcancel

import (
	"context"
	"errors"
	"time"

	queueworker "github.com/Publikey/runqy/queues"
	"github.com/Publikey/runqy/third_party/asynq"
	"github.com/Publikey/runqy/timings"
	"github.com/redis/go-redis/v9"
)

// Who cancelled a task (stored on it as cancelled_by).
const (
	ByClient = "client" // through the public API, with a client key
	ByAdmin  = "admin"  // with the admin key, the CLI or the dashboard
)

// Errors a cancellation can end with, besides Redis errors.
var (
	ErrNotFound       = asynq.ErrTaskNotFound
	ErrRunning        = asynq.ErrTaskRunning
	ErrFinished       = asynq.ErrTaskFinished
	ErrNotCancellable = asynq.ErrTaskNotCancellable
)

// Reason is the last error a task cancelled by `by` carries.
func Reason(by string) string { return "cancelled by " + by }

// Cancel cancels the task of the given queue. already is true when it had been cancelled
// before, in which case nothing changes.
func Cancel(ctx context.Context, inspector *asynq.Inspector, rdb redis.UniversalClient, queue, id, by string) (already bool, err error) {
	now := timings.ClockFor(rdb).Now()
	// Tasks carry their own ttl_archived; this is for those that do not.
	fallback := queueworker.DefaultLimits().TTLArchived
	already, ttl, err := inspector.CancelTask(queue, id, by, Reason(by), now.UnixMilli(), fallback)
	if err != nil {
		return false, unwrap(err)
	}
	if !already && ttl > 0 {
		// The reverse lookup (task id -> queue) must not outlive the task.
		rdb.Expire(ctx, "asynq:t:"+id, ttl)
	}
	return already, nil
}

// unwrap returns the package's own error when err wraps one, so callers can compare.
func unwrap(err error) error {
	for _, known := range []error{ErrNotFound, ErrRunning, ErrFinished, ErrNotCancellable} {
		if errors.Is(err, known) {
			return known
		}
	}
	return err
}

// FindQueue resolves the queue holding a task: the reverse lookup the server writes at
// enqueue first, then the known queues. It returns "" when no queue holds the task.
func FindQueue(ctx context.Context, inspector *asynq.Inspector, rdb redis.UniversalClient, id string) (string, error) {
	q, err := rdb.HGet(ctx, "asynq:t:"+id, "queue").Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return "", err
	}
	if q != "" {
		if n, err := rdb.Exists(ctx, taskKey(q, id)).Result(); err == nil && n > 0 {
			return q, nil
		}
	}
	queues, err := inspector.Queues()
	if err != nil {
		return "", err
	}
	for _, name := range queues {
		if name == q {
			continue
		}
		n, err := rdb.Exists(ctx, taskKey(name, id)).Result()
		if err != nil {
			return "", err
		}
		if n > 0 {
			return name, nil
		}
	}
	return "", nil
}

func taskKey(queue, id string) string { return "asynq:{" + queue + "}:t:" + id }

// CancelByID finds the task's queue and cancels it.
func CancelByID(ctx context.Context, inspector *asynq.Inspector, rdb redis.UniversalClient, id, by string) (queue string, already bool, err error) {
	queue, err = FindQueue(ctx, inspector, rdb, id)
	if err != nil {
		return "", false, err
	}
	if queue == "" {
		return "", false, ErrNotFound
	}
	already, err = Cancel(ctx, inspector, rdb, queue, id, by)
	return queue, already, err
}

// All cancels every task of the queue in the given state (pending, scheduled or retry) and
// returns how many were cancelled. Tasks a worker picks meanwhile are left running.
func All(ctx context.Context, inspector *asynq.Inspector, rdb redis.UniversalClient, queue, state, by string) (int, error) {
	const batch = 200
	list := func() ([]*asynq.TaskInfo, error) {
		opts := []asynq.ListOption{asynq.PageSize(batch), asynq.Page(1)}
		switch state {
		case "pending":
			return inspector.ListPendingTasks(queue, opts...)
		case "scheduled":
			return inspector.ListScheduledTasks(queue, opts...)
		case "retry":
			return inspector.ListRetryTasks(queue, opts...)
		}
		return nil, ErrNotCancellable
	}
	total := 0
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		tasks, err := list()
		if err != nil {
			return total, err
		}
		done := 0
		for _, t := range tasks {
			if already, err := Cancel(ctx, inspector, rdb, queue, t.ID, by); err == nil && !already {
				done++
			}
		}
		total += done
		// Nothing left, or nothing in this page could be cancelled: stop rather than loop.
		if len(tasks) < batch || done == 0 {
			break
		}
	}
	return total, nil
}
