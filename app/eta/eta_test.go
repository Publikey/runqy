package eta

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	queueworker "github.com/Publikey/runqy/queues"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

type env struct {
	t   *testing.T
	rdb *redis.Client
	est *Estimator
	now time.Time
}

type strictQueues []string

func (s strictQueues) ListAllQueuesWithSubQueues(context.Context) ([]queueworker.QueueWithSubQueues, error) {
	var out []queueworker.QueueWithSubQueues
	for _, name := range s {
		out = append(out, queueworker.QueueWithSubQueues{Queue: queueworker.Queue{
			Name: name, Deployment: &queueworker.DeploymentConfig{StrictPriority: true},
		}})
	}
	return out, nil
}

func newEnv(t *testing.T, strict ...string) *env {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { rdb.Close() })
	e := &env{t: t, rdb: rdb, now: time.Now()}
	e.est = New(rdb, strictQueues(strict))
	e.est.now = func() time.Time { return e.now }
	return e
}

// enqueue pushes ids in order: the first one is the next to be dequeued.
func (e *env) enqueue(queue string, ids ...string) {
	for _, id := range ids {
		e.rdb.LPush(context.Background(), pendingKey(queue), id)
	}
}

func (e *env) fill(queue string, n int) {
	for i := 0; i < n; i++ {
		e.enqueue(queue, fmt.Sprintf("%s-%d", queue, i))
	}
}

func (e *env) durations(queue string, ms ...int) {
	for _, d := range ms {
		e.rdb.LPush(context.Background(), durationsKey(queue), d)
	}
}

func (e *env) worker(id string, concurrency int, queues map[string]int, extra map[string]any) {
	ctx := context.Background()
	qs, _ := json.Marshal(queues)
	fields := map[string]any{
		"queues": string(qs), "concurrency": concurrency, "status": "running",
		"healthy": true, "last_beat": e.now.Unix(), "active": 0,
	}
	for k, v := range extra {
		fields[k] = v
	}
	e.rdb.ZAdd(ctx, "asynq:workers", redis.Z{Score: 1, Member: id})
	e.rdb.HSet(ctx, "asynq:workers:"+id, fields)
}

func (e *env) estimate(queue, id string) *Position {
	e.t.Helper()
	e.est.snap = nil
	pos, err := e.est.Estimate(context.Background(), queue, id)
	if err != nil {
		e.t.Fatalf("Estimate: %v", err)
	}
	return pos
}

func TestEstimateExactPositionAndWait(t *testing.T) {
	e := newEnv(t)
	e.enqueue("img.default", "a", "b", "c", "d")
	e.durations("img.default", 4000, 6000) // mean 5s
	e.worker("w1", 1, map[string]int{"img.default": 1}, nil)

	pos := e.estimate("img.default", "c")
	if pos == nil || pos.Position != 3 || pos.QueuePending != 4 {
		t.Fatalf("position %+v, want 3 of 4", pos)
	}
	if pos.Workers != 1 || pos.Slots != 1 || pos.Reason != "" {
		t.Fatalf("unexpected %+v", pos)
	}
	if *pos.EstimatedTasksAhead != 2 || *pos.EstimatedWaitSeconds != 10 || *pos.EstimatedRunSeconds != 5 || *pos.EstimatedTotalSeconds != 15 {
		t.Fatalf("estimate: ahead %d wait %v run %v total %v", *pos.EstimatedTasksAhead, *pos.EstimatedWaitSeconds, *pos.EstimatedRunSeconds, *pos.EstimatedTotalSeconds)
	}
	if want := e.now.Add(10 * time.Second).UTC().Truncate(time.Second); !pos.EstimatedStartAt.Equal(want) {
		t.Fatalf("start at %v, want %v", pos.EstimatedStartAt, want)
	}

	if first := e.estimate("img.default", "a"); first.Position != 1 || *first.EstimatedWaitSeconds != 0 {
		t.Fatalf("first task: %+v", first)
	}
}

func TestEstimateNotPending(t *testing.T) {
	e := newEnv(t)
	e.enqueue("img.default", "a")
	if pos := e.estimate("img.default", "gone"); pos != nil {
		t.Fatalf("got %+v, want nil for a task that is not pending", pos)
	}
}

func TestEstimateLongQueue(t *testing.T) {
	e := newEnv(t)
	e.fill("img.default", 2500)
	e.enqueue("img.default", "mine")
	e.fill("img.default", 40)
	if pos := e.estimate("img.default", "mine"); pos.Position != 2501 || pos.QueuePending != 2541 {
		t.Fatalf("position %d of %d, want 2501 of 2541", pos.Position, pos.QueuePending)
	}
}

func TestEstimateCountsHigherPriorityTasks(t *testing.T) {
	e := newEnv(t, "img") // strict: every high task goes first
	e.fill("img.high", 8)
	e.enqueue("img.low", "mine")
	e.durations("img.high", 2000)
	e.durations("img.low", 3000)
	e.worker("w1", 2, map[string]int{"img.high": 5, "img.low": 1}, nil)

	pos := e.estimate("img.low", "mine")
	// Exact position 1, yet 8 tasks run first: 2 slots, 2s each -> a slot is free after 8s.
	if pos.Position != 1 || *pos.EstimatedTasksAhead != 8 || *pos.EstimatedWaitSeconds != 8 || *pos.EstimatedTotalSeconds != 11 {
		t.Fatalf("position %d, ahead %d, wait %v, total %v", pos.Position, *pos.EstimatedTasksAhead, *pos.EstimatedWaitSeconds, *pos.EstimatedTotalSeconds)
	}
}

func TestEstimateInFlightTasksAndSiblingDuration(t *testing.T) {
	e := newEnv(t)
	e.enqueue("img.low", "mine")
	e.durations("img.high", 10000) // img.low has no sample: it borrows its sibling's
	e.worker("w1", 1, map[string]int{"img.high": 5, "img.low": 1},
		map[string]any{"active": 1, "activity": `{"img.high":{"active":1}}`})

	pos := e.estimate("img.low", "mine")
	// The slot is busy with a 10s task, counted as halfway through.
	if *pos.EstimatedTasksAhead != 0 || *pos.EstimatedWaitSeconds != 5 || *pos.EstimatedRunSeconds != 10 {
		t.Fatalf("ahead %d, wait %v, run %v", *pos.EstimatedTasksAhead, *pos.EstimatedWaitSeconds, *pos.EstimatedRunSeconds)
	}
}

func TestEstimateReasons(t *testing.T) {
	t.Run("no workers", func(t *testing.T) {
		e := newEnv(t)
		e.enqueue("img.default", "a", "b")
		e.durations("img.default", 1000)
		// Not counted: stale, bootstrapping, unhealthy, holding the queue, other queue.
		e.worker("stale", 1, map[string]int{"img.default": 1}, map[string]any{"last_beat": e.now.Unix() - 120})
		e.worker("boot", 1, map[string]int{"img.default": 1}, map[string]any{"status": "bootstrapping"})
		e.worker("sick", 1, map[string]int{"img.default": 1}, map[string]any{"healthy": false})
		e.worker("held", 1, map[string]int{"img.default": 1}, map[string]any{"held": "img"})
		e.worker("other", 1, map[string]int{"video.default": 1}, nil)
		pos := e.estimate("img.default", "b")
		if pos.Position != 2 || pos.Reason != ReasonNoWorkers || pos.EstimatedWaitSeconds != nil || pos.Workers != 0 {
			t.Fatalf("got %+v", pos)
		}
	})
	t.Run("paused", func(t *testing.T) {
		e := newEnv(t)
		e.enqueue("img.default", "a")
		e.durations("img.default", 1000)
		e.worker("w1", 1, map[string]int{"img.default": 1}, nil)
		e.rdb.Set(context.Background(), pausedKey("img.default"), "1", 0)
		pos := e.estimate("img.default", "a")
		if pos.Position != 1 || pos.Reason != ReasonQueuePaused || pos.EstimatedWaitSeconds != nil {
			t.Fatalf("got %+v", pos)
		}
	})
	t.Run("no duration data", func(t *testing.T) {
		e := newEnv(t)
		e.enqueue("img.default", "a", "b", "c")
		e.worker("w1", 1, map[string]int{"img.default": 1}, nil)
		pos := e.estimate("img.default", "c")
		if pos.Reason != ReasonNoDurationData || pos.EstimatedWaitSeconds != nil || pos.EstimatedRunSeconds != nil {
			t.Fatalf("got %+v", pos)
		}
		if pos.EstimatedTasksAhead == nil || *pos.EstimatedTasksAhead != 2 {
			t.Fatalf("tasks ahead %v, want 2", pos.EstimatedTasksAhead)
		}
	})
}

func TestEstimateJSONShape(t *testing.T) {
	e := newEnv(t)
	e.enqueue("img.default", "a")
	b, _ := json.Marshal(e.estimate("img.default", "a"))
	var got map[string]any
	_ = json.Unmarshal(b, &got)
	for _, k := range []string{"position", "queue_pending", "estimated_tasks_ahead", "estimated_wait_seconds",
		"estimated_run_seconds", "estimated_total_seconds", "estimated_start_at", "estimated_completion_at", "workers", "slots", "reason"} {
		if _, ok := got[k]; !ok {
			t.Errorf("missing %q in %s", k, b)
		}
	}
}
