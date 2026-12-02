package autoscale

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	queueworker "github.com/Publikey/runqy/queues"
)

func withRedis(t *testing.T, a *Autoscaler) *redis.Client {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { rdb.Close() })
	a.rdb = rdb
	a.backoffs = redisBackoffStore{rdb: rdb}
	return rdb
}

// The time an instance took to get a ready worker is recorded once, and the wait estimate
// of a queue without workers is what is left of it.
func TestBootTimesFeedTheExpectedWorker(t *testing.T) {
	a := newTestAutoscaler(t)
	rdb := withRedis(t, a)
	ctx := context.Background()
	now := time.Now()
	asc := cfg(0, 3, []queueworker.ScaleTrigger{noWorkers}, nil)

	if _, ok := a.expectedWorker(ctx, "inference", asc, now); ok {
		t.Fatal("no instance has booted yet: nothing to estimate from")
	}

	readyInst := &Instance{InstanceID: "a", Status: StatusRunning, WorkerID: "w:1", CreatedAt: now.Add(-4 * time.Minute)}
	views := []instanceView{
		{inst: readyInst},
		{inst: &Instance{InstanceID: "b", Status: StatusProvisioning, CreatedAt: now.Add(-time.Minute)}, booting: true},
		{inst: &Instance{InstanceID: "old", Status: StatusRunning, WorkerID: "w:2", CreatedAt: now.Add(-48 * time.Hour)}},
	}
	a.recordBootTimes(ctx, "inference", views, 20*time.Minute, now)
	a.recordBootTimes(ctx, "inference", views, 20*time.Minute, now.Add(time.Minute)) // not recorded twice
	got, _ := rdb.LRange(ctx, bootTimesKeyPrefix+"inference", 0, -1).Result()
	if len(got) != 1 || got[0] != "240" {
		t.Fatalf("boot times = %v, want [240] (ready instance only, once)", got)
	}

	// No machine on its way: a full boot, after the next poll.
	in, ok := a.expectedWorker(ctx, "inference", asc, now)
	if !ok || in != 4*time.Minute+30*time.Second {
		t.Fatalf("expected worker in %v (%v), want 4m30s", in, ok)
	}
	// One was rented 3 minutes ago: about a minute left.
	addInstance(t, a, "c", StatusProvisioning, "", 3*time.Minute)
	in, ok = a.expectedWorker(ctx, "inference", asc, now)
	if !ok || in < 55*time.Second || in > 65*time.Second {
		t.Fatalf("expected worker in %v (%v), want about 1m", in, ok)
	}

	// Not counted on: autoscaling off, no trigger on pending tasks, provisioning paused.
	off := cfg(0, 3, []queueworker.ScaleTrigger{noWorkers}, nil)
	off.Enabled = false
	if _, ok := a.expectedWorker(ctx, "inference", off, now); ok {
		t.Fatal("autoscaling disabled")
	}
	sched := cfg(0, 3, []queueworker.ScaleTrigger{{Trigger: queueworker.TriggerSchedule, Cron: "0 9 * * *", Workers: 1}}, nil)
	if _, ok := a.expectedWorker(ctx, "inference", sched, now); ok {
		t.Fatal("a schedule does not react to pending tasks")
	}
	_ = a.backoffs.Save(ctx, backoffField(backoffBoot, "inference"), persistedBackoff{Failures: 5, Until: now.Add(time.Hour), Suspended: true})
	if _, ok := a.expectedWorker(ctx, "inference", asc, now); ok {
		t.Fatal("provisioning is suspended")
	}
}

func TestDecideEstimatedWait(t *testing.T) {
	wait5m := queueworker.ScaleTrigger{Trigger: queueworker.TriggerEstimatedWait, MaxWait: "5m"}
	asc := cfg(0, 3, []queueworker.ScaleTrigger{wait5m}, nil)
	snap := func(sub map[string]subQueueLoad) queueSnapshot {
		s := snapshot(20, 1, ready("a", 0))
		s.subQueues = sub
		return s
	}
	long := map[string]subQueueLoad{
		"paid": {pending: 2, estimatedWait: time.Minute, hasEstimate: true},
		"free": {pending: 18, estimatedWait: 12 * time.Minute, hasEstimate: true},
	}
	if got := decide(asc, snap(long)).provision; got != 1 {
		t.Fatalf("12m estimated on free: provision = %d, want 1", got)
	}
	// Limited to the paid sub-queue, the free backlog does not count.
	wait5m.SubQueues = []string{"paid"}
	if got := decide(cfg(0, 3, []queueworker.ScaleTrigger{wait5m}, nil), snap(long)).provision; got != 0 {
		t.Fatalf("limited to paid (1m): provision = %d, want 0", got)
	}
	// Nothing pending: busy workers make the estimate long, but no task is waiting.
	empty := map[string]subQueueLoad{"free": {estimatedWait: 12 * time.Minute, hasEstimate: true}}
	emptySnap := snap(empty)
	emptySnap.pending = 0
	if got := decide(asc, emptySnap).provision; got != 0 {
		t.Fatalf("empty queue: provision = %d, want 0", got)
	}
	// Without an estimate the trigger stays quiet.
	unknown := map[string]subQueueLoad{"free": {pending: 18}}
	if got := decide(asc, snap(unknown)).provision; got != 0 {
		t.Fatalf("no estimate: provision = %d, want 0", got)
	}
	if err := asc.Validate(); err != nil {
		t.Fatalf("valid trigger rejected: %v", err)
	}
	bad := cfg(0, 3, []queueworker.ScaleTrigger{{Trigger: queueworker.TriggerEstimatedWait}}, nil)
	if err := bad.Validate(); err == nil {
		t.Fatal("max_wait is required")
	}
}
