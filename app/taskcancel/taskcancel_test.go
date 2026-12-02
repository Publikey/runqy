package taskcancel

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/Publikey/runqy/third_party/asynq"
	"github.com/Publikey/runqy/timings"
)

type env struct {
	t         *testing.T
	ctx       context.Context
	rdb       *redis.Client
	client    *asynq.Client
	inspector *asynq.Inspector
}

func newEnv(t *testing.T) *env {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { rdb.Close() })
	return &env{t: t, ctx: context.Background(), rdb: rdb,
		client: asynq.NewClientFromRedisClient(rdb), inspector: asynq.NewInspectorFromRedisClient(rdb)}
}

const queue = "video.high"

func key(id string) string { return "asynq:{" + queue + "}:t:" + id }

func (e *env) enqueue(id string, opts ...asynq.Option) {
	e.t.Helper()
	base := []asynq.Option{asynq.Queue(queue), asynq.TaskID(id)}
	if len(opts) == 0 {
		// What the server stamps on the tasks it enqueues (immediate tasks only).
		base = append(base, asynq.TaskFields(map[string]string{
			"ttl_archived": "600", timings.EnqueuedAtField: timings.Stamp(time.Now().Add(-30 * time.Second))}))
	}
	opts = append(base, opts...)
	if _, err := e.client.Enqueue(asynq.NewTask("task", []byte(`{}`)), opts...); err != nil {
		e.t.Fatalf("enqueue %s: %v", id, err)
	}
	e.rdb.HSet(e.ctx, "asynq:t:"+id, "queue", queue)
}

func (e *env) state(id string) string {
	s, _ := e.rdb.HGet(e.ctx, key(id), "state").Result()
	return s
}

// A pending task is archived as cancelled: out of the queue, readable, with its reason,
// kept for its ttl_archived.
func TestCancelPendingTask(t *testing.T) {
	e := newEnv(t)
	e.enqueue("t-1")
	e.enqueue("t-2")

	queueName, already, err := CancelByID(e.ctx, e.inspector, e.rdb, "t-1", ByClient)
	if err != nil || already || queueName != queue {
		t.Fatalf("CancelByID = %q, %v, %v", queueName, already, err)
	}
	if pending, _ := e.rdb.LRange(e.ctx, "asynq:{"+queue+"}:pending", 0, -1).Result(); len(pending) != 1 || pending[0] != "t-2" {
		t.Fatalf("pending = %v, want only t-2", pending)
	}
	info, err := e.inspector.GetTaskInfo(queue, "t-1")
	if err != nil {
		t.Fatal(err)
	}
	if info.State != asynq.TaskStateArchived || info.LastErr != "cancelled by client" || info.LastFailedAt.IsZero() {
		t.Fatalf("state %v, last error %q, failed at %v", info.State, info.LastErr, info.LastFailedAt)
	}

	// Kept until its ttl_archived (10 minutes): the score is its expiry, as the workers'
	// janitor expects, and the hash and the reverse lookup expire with it.
	score, _ := e.rdb.ZScore(e.ctx, "asynq:{"+queue+"}:archived", "t-1").Result()
	if want := float64(time.Now().Add(10 * time.Minute).Unix()); score < want-5 || score > want+5 {
		t.Fatalf("archived score = %v, want now + 600s (%v)", score, want)
	}
	for _, k := range []string{key("t-1"), "asynq:t:t-1"} {
		if ttl, _ := e.rdb.TTL(e.ctx, k).Result(); ttl <= 9*time.Minute || ttl > 10*time.Minute {
			t.Fatalf("ttl of %s = %v, want 10m", k, ttl)
		}
	}

	tm, err := timings.Read(e.ctx, e.rdb, queue, "t-1", timings.StateArchived, time.Now())
	if err != nil || tm == nil {
		t.Fatalf("timings: %v, %v", tm, err)
	}
	if tm.CancelledBy != ByClient || tm.CancelledAt == nil || tm.FinishedAt == nil || tm.RunSeconds != nil {
		t.Fatalf("timings %+v", tm)
	}
	if tm.TotalSeconds == nil || *tm.TotalSeconds < 29 || *tm.TotalSeconds > 33 {
		t.Fatalf("total %v, want about 30s (enqueue to cancellation)", tm.TotalSeconds)
	}
	if tm.PendingSeconds == nil {
		t.Fatal("the time waited before the cancellation is not recorded")
	}

	// Cancelling again changes nothing.
	if _, already, err := CancelByID(e.ctx, e.inspector, e.rdb, "t-1", ByAdmin); err != nil || !already {
		t.Fatalf("second cancel: already=%v err=%v", already, err)
	}
	if who, _ := e.rdb.HGet(e.ctx, key("t-1"), "cancelled_by").Result(); who != ByClient {
		t.Fatalf("cancelled_by = %q after a second cancel, want client", who)
	}
}

func TestCancelScheduledTask(t *testing.T) {
	e := newEnv(t)
	e.enqueue("t-1", asynq.ProcessIn(time.Hour))
	if _, err := Cancel(e.ctx, e.inspector, e.rdb, queue, "t-1", ByAdmin); err != nil {
		t.Fatal(err)
	}
	if n, _ := e.rdb.ZCard(e.ctx, "asynq:{"+queue+"}:scheduled").Result(); n != 0 || e.state("t-1") != "archived" {
		t.Fatalf("scheduled left = %d, state = %s", n, e.state("t-1"))
	}
	// It carries no ttl_archived: the server default applies (72h).
	if ttl, _ := e.rdb.TTL(e.ctx, key("t-1")).Result(); ttl < 71*time.Hour || ttl > 72*time.Hour {
		t.Fatalf("ttl = %v, want the default 72h", ttl)
	}
}

// What cannot be cancelled is left exactly as it is.
func TestCancelRefused(t *testing.T) {
	e := newEnv(t)

	if _, _, err := CancelByID(e.ctx, e.inspector, e.rdb, "nope", ByClient); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown task: %v, want ErrNotFound", err)
	}

	// Running: moved to active by a worker.
	e.enqueue("running")
	e.rdb.RPop(e.ctx, "asynq:{"+queue+"}:pending")
	e.rdb.LPush(e.ctx, "asynq:{"+queue+"}:active", "running")
	e.rdb.HSet(e.ctx, key("running"), "state", "active")
	if _, err := Cancel(e.ctx, e.inspector, e.rdb, queue, "running", ByClient); !errors.Is(err, ErrRunning) {
		t.Fatalf("active task: %v, want ErrRunning", err)
	}
	if e.state("running") != "active" {
		t.Fatalf("active task changed state: %s", e.state("running"))
	}

	// Just popped by a worker that has not marked it active yet: it is going to run.
	e.enqueue("popped")
	e.rdb.RPop(e.ctx, "asynq:{"+queue+"}:pending")
	if _, err := Cancel(e.ctx, e.inspector, e.rdb, queue, "popped", ByClient); !errors.Is(err, ErrRunning) {
		t.Fatalf("popped task: %v, want ErrRunning", err)
	}
	if e.state("popped") != "pending" {
		t.Fatalf("popped task changed state: %s", e.state("popped"))
	}
	if n, _ := e.rdb.ZCard(e.ctx, "asynq:{"+queue+"}:archived").Result(); n != 0 {
		t.Fatalf("%d task(s) archived by refused cancellations", n)
	}

	// Finished: completed, or archived after failing.
	e.enqueue("done")
	e.rdb.RPop(e.ctx, "asynq:{"+queue+"}:pending")
	e.rdb.HSet(e.ctx, key("done"), "state", "completed")
	e.enqueue("failed")
	e.rdb.RPop(e.ctx, "asynq:{"+queue+"}:pending")
	e.rdb.HSet(e.ctx, key("failed"), "state", "archived")
	for _, id := range []string{"done", "failed"} {
		if _, err := Cancel(e.ctx, e.inspector, e.rdb, queue, id, ByClient); !errors.Is(err, ErrFinished) {
			t.Fatalf("%s task: %v, want ErrFinished", id, err)
		}
	}
}

func TestCancelAll(t *testing.T) {
	e := newEnv(t)
	for _, id := range []string{"a", "b", "c"} {
		e.enqueue(id)
	}
	e.enqueue("later", asynq.ProcessIn(time.Hour))
	n, err := All(e.ctx, e.inspector, e.rdb, queue, "pending", ByAdmin)
	if err != nil || n != 3 {
		t.Fatalf("All = %d, %v; want 3", n, err)
	}
	if left, _ := e.rdb.LLen(e.ctx, "asynq:{"+queue+"}:pending").Result(); left != 0 {
		t.Fatalf("%d pending task(s) left", left)
	}
	if e.state("later") != "scheduled" {
		t.Fatalf("a scheduled task was touched: %s", e.state("later"))
	}
}

// A cancelled task run again (dashboard "Run", one task or all archived ones) is an
// ordinary task again: it must not read as cancelled if it is archived later, and it can
// be cancelled anew.
func TestRunAgainClearsCancellation(t *testing.T) {
	e := newEnv(t)
	e.enqueue("t-1")
	e.enqueue("t-2")
	for _, id := range []string{"t-1", "t-2"} {
		if _, _, err := CancelByID(e.ctx, e.inspector, e.rdb, id, ByClient); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.inspector.RunTask(queue, "t-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.inspector.RunAllArchivedTasks(queue); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"t-1", "t-2"} {
		if e.state(id) != "pending" {
			t.Fatalf("%s: state %q, want pending", id, e.state(id))
		}
		for _, f := range []string{"cancelled_by", "cancelled_at_ms"} {
			if ok, _ := e.rdb.HExists(e.ctx, key(id), f).Result(); ok {
				t.Fatalf("%s: %s kept after the task was run again", id, f)
			}
		}
	}
	// What a worker archiving it after a failure leaves: archived, not cancelled.
	tm, err := timings.Read(e.ctx, e.rdb, queue, "t-1", timings.StateArchived, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if tm != nil && tm.CancelledBy != "" {
		t.Fatalf("still reads as cancelled by %q", tm.CancelledBy)
	}
	if _, already, err := CancelByID(e.ctx, e.inspector, e.rdb, "t-1", ByAdmin); err != nil || already {
		t.Fatalf("cancel after run: already=%v err=%v", already, err)
	}
	if who, _ := e.rdb.HGet(e.ctx, key("t-1"), "cancelled_by").Result(); who != ByAdmin {
		t.Fatalf("cancelled_by = %q, want admin", who)
	}
}
