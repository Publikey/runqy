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
	e.est.positions = map[string]cachedPosition{}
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

// stamp marks a task as running on a worker since `ago` (what the worker's dequeue writes).
func (e *env) running(queue, id, worker string, ago time.Duration) {
	ctx := context.Background()
	e.rdb.LPush(ctx, activeKey(queue), id)
	e.rdb.HSet(ctx, taskKey(queue, id), "worker", worker, "started_at_ms", time.Now().Add(-ago).UnixMilli())
}

func TestEstimateUsesRealRemainingTime(t *testing.T) {
	e := newEnv(t)
	e.enqueue("img.default", "mine")
	e.durations("img.default", 10000)
	e.worker("w1", 2, map[string]int{"img.default": 1},
		map[string]any{"active": 2, "activity": `{"img.default":{"active":2}}`})
	e.running("img.default", "r1", "w1", 8*time.Second)  // 2s left
	e.running("img.default", "r2", "w1", 30*time.Second) // overran: a quarter of the run time left

	pos := e.estimate("img.default", "mine")
	if w := *pos.EstimatedWaitSeconds; w < 1.5 || w > 2.5 {
		t.Fatalf("wait %v, want about 2s (the slot freed first)", w)
	}
}

func TestEstimateBracket(t *testing.T) {
	e := newEnv(t)
	e.enqueue("img.default", "a", "b", "c", "mine")
	// Mostly quick tasks and two slow ones: median 1s, mean 3s, 90th percentile 8s.
	e.durations("img.default", 1000, 1000, 1000, 1000, 1000, 2000, 2000, 3000, 8000, 10000)
	e.worker("w1", 1, map[string]int{"img.default": 1}, nil)

	pos := e.estimate("img.default", "mine")
	low, mid, high := *pos.EstimatedWaitLowSeconds, *pos.EstimatedWaitSeconds, *pos.EstimatedWaitHighSeconds
	// 3 tasks ahead: median 1s -> 3s, mean 3s -> 9s, p90 8s -> 24s.
	if low != 3 || mid != 9 || high != 24 {
		t.Fatalf("bracket %v / %v / %v, want 3 / 9 / 24", low, mid, high)
	}
}

func TestEstimateCountsArrivalsInHigherQueue(t *testing.T) {
	e := newEnv(t, "img")
	e.fill("img.low", 10)
	e.enqueue("img.low", "mine")
	e.durations("img.high", 1000)
	e.durations("img.low", 1000)
	e.worker("w1", 1, map[string]int{"img.high": 5, "img.low": 1}, nil)

	quiet := *e.estimate("img.low", "mine").EstimatedWaitSeconds
	// img.high received 30 tasks per minute over the last 10 minutes: half the capacity.
	for _, m := range arrivalMinutes(time.Now()) {
		e.rdb.Set(context.Background(), arrivalsKey("img.high", m), 30, 0)
	}
	busy := e.estimate("img.low", "mine")
	if quiet != 10 || *busy.EstimatedWaitSeconds < 17 || *busy.EstimatedWaitSeconds > 23 {
		t.Fatalf("wait %v without arrivals (want 10), %v with (want about 20)", quiet, *busy.EstimatedWaitSeconds)
	}
	// The optimistic bound assumes nothing more arrives.
	if *busy.EstimatedWaitLowSeconds != 10 {
		t.Fatalf("low bound %v, want 10", *busy.EstimatedWaitLowSeconds)
	}
}

func TestEstimateStarved(t *testing.T) {
	e := newEnv(t, "img")
	e.fill("img.high", 5)
	e.enqueue("img.low", "mine")
	e.durations("img.high", 1000)
	e.worker("w1", 1, map[string]int{"img.high": 5, "img.low": 1}, nil)
	for _, m := range arrivalMinutes(time.Now()) {
		e.rdb.Set(context.Background(), arrivalsKey("img.high", m), 120, 0) // 2/s for a 1/s slot
	}
	pos := e.estimate("img.low", "mine")
	if pos.Reason != ReasonStarved || pos.EstimatedWaitSeconds != nil {
		t.Fatalf("got %+v, want starved", pos)
	}
}

type scaleUpIn time.Duration

func (s scaleUpIn) ExpectedWorker(context.Context, string, time.Time) (time.Duration, bool) {
	return time.Duration(s), s > 0
}

func TestEstimateCountsOnScaleUp(t *testing.T) {
	e := newEnv(t)
	e.enqueue("img.default", "a", "mine")
	e.durations("img.default", 5000)

	if pos := e.estimate("img.default", "mine"); pos.Reason != ReasonNoWorkers {
		t.Fatalf("without autoscaling: %+v", pos)
	}
	e.est.SetScaleUpSource(scaleUpIn(3 * time.Minute))
	pos := e.estimate("img.default", "mine")
	// The machine is ready in 3 minutes, then runs the task ahead (5s).
	if pos.Assumption != AssumptionScaleUp || pos.Reason != "" || *pos.EstimatedWaitSeconds != 185 || pos.Workers != 0 {
		t.Fatalf("got %+v (wait %v)", pos, pos.EstimatedWaitSeconds)
	}
	// What the autoscaler and the alerts look at ignores the machine to come.
	if _, ok := e.est.WaitOf(context.Background(), "img.default"); ok {
		t.Fatal("WaitOf must not count on a scale-up")
	}
}

func TestEstimateNewAndWaitOf(t *testing.T) {
	e := newEnv(t)
	e.enqueue("img.default", "a", "b", "c")
	e.durations("img.default", 2000)
	e.worker("w1", 1, map[string]int{"img.default": 1}, nil)
	wait, ok := e.est.WaitOf(context.Background(), "img.default")
	if !ok || wait != 6*time.Second {
		t.Fatalf("WaitOf = %v, %v; want 6s (3 tasks of 2s before a new one)", wait, ok)
	}
}

func TestEstimateIsCachedBriefly(t *testing.T) {
	e := newEnv(t)
	e.enqueue("img.default", "a", "b")
	ctx := context.Background()
	first, _ := e.est.Estimate(ctx, "img.default", "b")
	e.rdb.RPop(ctx, pendingKey("img.default")) // "a" is picked
	again, _ := e.est.Estimate(ctx, "img.default", "b")
	if first.Position != 2 || again.Position != 2 {
		t.Fatalf("positions %d, %d: the second call should reuse the first", first.Position, again.Position)
	}
	e.now = e.now.Add(2 * positionTTL)
	if later, _ := e.est.Estimate(ctx, "img.default", "b"); later.Position != 1 {
		t.Fatalf("position %d after the cache expired, want 1", later.Position)
	}
}

func TestRecordEstimate(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	wait := 12.5
	pos := &Position{EstimatedWaitSeconds: &wait}
	e.est.RecordEstimate(ctx, "img.default", "gone", pos)
	if n, _ := e.rdb.Exists(ctx, taskKey("img.default", "gone")).Result(); n != 0 {
		t.Fatal("RecordEstimate created a task hash")
	}
	e.rdb.HSet(ctx, taskKey("img.default", "t1"), "state", "pending")
	e.est.RecordEstimate(ctx, "img.default", "t1", pos)
	if got, _ := e.rdb.HGet(ctx, taskKey("img.default", "t1"), "estimated_wait_ms").Result(); got != "12500" {
		t.Fatalf("estimated_wait_ms = %q", got)
	}
}

func TestQueueTimings(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.enqueue("img.default", "a")
	e.durations("img.default", 1000, 3000)
	e.worker("w1", 1, map[string]int{"img.default": 1}, nil)
	// Waits, newest first: two with the estimate made at enqueue, one without.
	e.rdb.RPush(ctx, waitsKey("img.default"), "10000:8000", "4000", "6000:9000")
	for _, m := range arrivalMinutes(time.Now()) {
		e.rdb.Set(ctx, arrivalsKey("img.default", m), 3, 0)
	}

	got, err := e.est.QueueTimings(ctx, []string{"img.default", "img.empty"})
	if err != nil || len(got) != 2 {
		t.Fatalf("QueueTimings = %v, %v", got, err)
	}
	q := got[0]
	if q.Wait == nil || q.Wait.Samples != 3 || q.Wait.P50Seconds != 6 || q.Wait.P95Seconds != 10 {
		t.Fatalf("wait %+v", q.Wait)
	}
	if q.Run == nil || q.Run.MeanSeconds != 2 {
		t.Fatalf("run %+v", q.Run)
	}
	// Errors: 8-10 = -2 and 9-6 = +3.
	a := q.EstimateAccuracy
	if a == nil || a.Samples != 2 || a.MeanErrorSeconds != 0.5 || a.MeanAbsErrorSeconds != 2.5 {
		t.Fatalf("accuracy %+v", a)
	}
	if q.ArrivalsPerMinute != 3 || q.EstimatedWaitSeconds == nil || *q.EstimatedWaitSeconds != 2 {
		t.Fatalf("arrivals %v, estimated wait %v", q.ArrivalsPerMinute, q.EstimatedWaitSeconds)
	}
	if e := got[1]; e.Wait != nil || e.Run != nil || e.EstimateAccuracy != nil || e.EstimatedWaitReason != ReasonNoWorkers {
		t.Fatalf("empty queue %+v", e)
	}
}
