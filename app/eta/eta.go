// Package eta tells a pending task where it stands: its exact position in its sub-queue,
// and an estimate of how many tasks will run before it and how long it will wait.
//
// Only the position in the sub-queue is exact. Workers share their slots between several
// sub-queues according to their priorities, so the rest is a simulation (see simulate) fed
// with the pending counts, the live workers and the mean run time workers record per queue.
package eta

import (
	"context"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/Publikey/runqy/health"
	queueworker "github.com/Publikey/runqy/queues"
	"github.com/redis/go-redis/v9"
)

// Why an estimate is missing.
const (
	ReasonQueuePaused    = "queue_paused"     // the sub-queue is paused: nothing is dequeued
	ReasonNoWorkers      = "no_workers"       // no live worker serves the sub-queue
	ReasonNoDurationData = "no_duration_data" // no task has completed yet (or workers are too old to report run times)
)

// Position is where a pending task stands. Estimated* fields are null when they cannot be
// computed; Reason then says why.
type Position struct {
	// Position is exact: 1 means the task is the next one of its sub-queue.
	Position int `json:"position"`
	// QueuePending is the number of pending tasks in the sub-queue (exact).
	QueuePending int `json:"queue_pending"`
	// EstimatedTasksAhead is the estimated number of tasks, in every queue served by the
	// same workers, that will be picked before this one.
	EstimatedTasksAhead *int `json:"estimated_tasks_ahead"`
	// EstimatedWaitSeconds is the estimated time before a worker picks the task.
	EstimatedWaitSeconds *float64 `json:"estimated_wait_seconds"`
	// EstimatedRunSeconds is the mean run time of the sub-queue's recent tasks.
	EstimatedRunSeconds *float64 `json:"estimated_run_seconds"`
	// EstimatedTotalSeconds is wait + run: the estimated time before the result is ready.
	EstimatedTotalSeconds *float64   `json:"estimated_total_seconds"`
	EstimatedStartAt      *time.Time `json:"estimated_start_at"`
	EstimatedCompletionAt *time.Time `json:"estimated_completion_at"`
	// Workers is the number of live workers serving the sub-queue, Slots their total concurrency.
	Workers int    `json:"workers"`
	Slots   int    `json:"slots"`
	Reason  string `json:"reason,omitempty"`
}

// QueueSource lists the configured queues (for their strict_priority flag).
type QueueSource interface {
	ListAllQueuesWithSubQueues(ctx context.Context) ([]queueworker.QueueWithSubQueues, error)
}

// snapshotTTL is how long the workers and queue settings are reused between estimates, so
// that clients polling a task do not make the server re-read them every time.
const snapshotTTL = 3 * time.Second

// Estimator computes Positions.
type Estimator struct {
	rdb    redis.UniversalClient
	queues QueueSource // may be nil: no queue is strict
	now    func() time.Time

	mu   sync.Mutex
	snap *snapshot
}

type snapshot struct {
	at      time.Time
	workers []health.Worker
	strict  map[string]bool
}

// New creates an Estimator.
func New(rdb redis.UniversalClient, queues QueueSource) *Estimator {
	return &Estimator{rdb: rdb, queues: queues, now: time.Now}
}

// positionScript returns {tasks ahead, pending length} for a task id in a pending list, or
// {-1, length} when it is not there. Tasks are pushed on the left and popped on the right.
var positionScript = redis.NewScript(`
local n = redis.call("LLEN", KEYS[1])
local ahead = 0
while ahead < n do
	local ids = redis.call("LRANGE", KEYS[1], -(ahead + 1000), -(ahead + 1))
	if #ids == 0 then break end
	for i = #ids, 1, -1 do
		if ids[i] == ARGV[1] then return {ahead + (#ids - i), n} end
	end
	ahead = ahead + #ids
end
return {-1, n}`)

// Estimate returns the position of a task in its sub-queue, or nil when the task is not
// pending there.
func (e *Estimator) Estimate(ctx context.Context, queue, taskID string) (*Position, error) {
	if e == nil {
		return nil, nil
	}
	res, err := positionScript.Run(ctx, e.rdb, []string{pendingKey(queue)}, taskID).Int64Slice()
	if err != nil {
		return nil, err
	}
	if len(res) != 2 || res[0] < 0 {
		return nil, nil
	}
	ahead := int(res[0])
	pos := &Position{Position: ahead + 1, QueuePending: int(res[1])}

	now := e.now()
	snap, err := e.snapshot(ctx, now)
	if err != nil {
		return nil, err
	}

	workers := liveWorkers(snap.workers, now)
	for _, w := range workers {
		if _, ok := w.Weights[queue]; ok {
			pos.Workers++
			pos.Slots += w.Concurrency
		}
	}
	workers, names := component(queue, workers)

	state, err := e.loadQueues(ctx, names)
	if err != nil {
		return nil, err
	}
	target := state[queue]
	target.Pending = ahead + 1
	haveDurations := fillDurations(state)
	if target.Avg > 0 && haveDurations {
		pos.EstimatedRunSeconds = seconds(target.Avg)
	}

	switch {
	case target.Paused:
		pos.Reason = ReasonQueuePaused
		return pos, nil
	case pos.Workers == 0:
		pos.Reason = ReasonNoWorkers
		return pos, nil
	}

	sims := make([]simWorker, len(workers))
	for i, w := range workers {
		sims[i] = w.simWorker
		sims[i].Busy = busySlots(w, state)
	}
	sim := simulate(queue, state, sims, snap.strict)
	if !sim.Reached {
		pos.Reason = ReasonNoWorkers
		return pos, nil
	}
	pos.EstimatedTasksAhead = &sim.TasksAhead
	if !haveDurations {
		pos.Reason = ReasonNoDurationData
		return pos, nil
	}
	pos.EstimatedWaitSeconds = seconds(sim.Wait)
	pos.EstimatedTotalSeconds = seconds(sim.Wait + target.Avg)
	start := now.Add(sim.Wait).UTC().Truncate(time.Second)
	done := now.Add(sim.Wait + target.Avg).UTC().Truncate(time.Second)
	pos.EstimatedStartAt, pos.EstimatedCompletionAt = &start, &done
	return pos, nil
}

func seconds(d time.Duration) *float64 {
	s := float64(d.Milliseconds()) / 1000
	return &s
}

func pendingKey(queue string) string   { return "asynq:{" + queue + "}:pending" }
func pausedKey(queue string) string    { return "asynq:{" + queue + "}:paused" }
func durationsKey(queue string) string { return "asynq:{" + queue + "}:durations" }

func (e *Estimator) snapshot(ctx context.Context, now time.Time) (*snapshot, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.snap != nil && now.Sub(e.snap.at) < snapshotTTL && !now.Before(e.snap.at) {
		return e.snap, nil
	}
	workers, err := readWorkers(ctx, e.rdb)
	if err != nil {
		return nil, err
	}
	strict := map[string]bool{}
	if e.queues != nil {
		// Best effort: without the queue settings every queue is treated as weighted.
		if all, err := e.queues.ListAllQueuesWithSubQueues(ctx); err == nil {
			for _, q := range all {
				if q.Deployment != nil && q.Deployment.StrictPriority {
					strict[q.Name] = true
				}
			}
		}
	}
	e.snap = &snapshot{at: now, workers: workers, strict: strict}
	return e.snap, nil
}

// readWorkers reads the heartbeat of every registered worker (asynq:workers sorted set).
func readWorkers(ctx context.Context, rdb redis.UniversalClient) ([]health.Worker, error) {
	ids, err := rdb.ZRange(ctx, "asynq:workers", 0, -1).Result()
	if err != nil {
		return nil, err
	}
	out := make([]health.Worker, 0, len(ids))
	for _, id := range ids {
		data, err := rdb.HGetAll(ctx, "asynq:workers:"+id).Result()
		if err != nil {
			return nil, err
		}
		if len(data) > 0 {
			out = append(out, health.ParseWorker(id, data))
		}
	}
	return out, nil
}

// liveWorker is a worker able to take tasks now, with the sub-queues it polls.
type liveWorker struct {
	simWorker
	active  int            // in-flight tasks, -1 when unknown
	byQueue map[string]int // in-flight tasks per sub-queue (nil when not reported)
}

// liveWorkers keeps the workers that are running, healthy and heartbeating, without the
// queues they hold (drain, code update).
func liveWorkers(all []health.Worker, now time.Time) []liveWorker {
	var out []liveWorker
	for _, w := range all {
		if !w.Fresh(now) || !w.Healthy || w.Status != "running" {
			continue
		}
		held := map[string]bool{}
		for _, p := range w.Control.Held {
			held[p] = true
		}
		weights := map[string]int{}
		for _, q := range queueworker.ParseWorkerQueues(w.Queues) {
			if !held[parentOf(q.Name)] {
				weights[q.Name] = q.Priority
			}
		}
		if len(weights) == 0 {
			continue
		}
		lw := liveWorker{simWorker: simWorker{Weights: weights, Concurrency: w.Concurrency}, active: w.Active}
		if lw.Concurrency < 1 {
			lw.Concurrency = 1
		}
		if w.ByQueue != nil {
			lw.byQueue = map[string]int{}
			for q, a := range w.ByQueue {
				if a.Active > 0 {
					lw.byQueue[q] = a.Active
				}
			}
		}
		out = append(out, lw)
	}
	return out
}

// component returns the workers and sub-queues that can influence the target: the workers
// serving it, the other queues they serve, the workers serving those, and so on.
func component(target string, workers []liveWorker) ([]liveWorker, []string) {
	names := map[string]bool{target: true}
	in := make([]bool, len(workers))
	for changed := true; changed; {
		changed = false
		for i, w := range workers {
			if in[i] {
				continue
			}
			for q := range w.Weights {
				if names[q] {
					in[i], changed = true, true
					break
				}
			}
			if in[i] {
				for q := range w.Weights {
					names[q] = true
				}
			}
		}
	}
	var out []liveWorker
	for i, w := range workers {
		if in[i] {
			out = append(out, w)
		}
	}
	list := make([]string, 0, len(names))
	for q := range names {
		list = append(list, q)
	}
	sort.Strings(list)
	return out, list
}

// loadQueues reads, for each sub-queue, its pending count, whether it is paused and the
// mean of its recorded run times (Avg stays 0 when it has none).
func (e *Estimator) loadQueues(ctx context.Context, names []string) (map[string]*simQueue, error) {
	type cmds struct {
		pending *redis.IntCmd
		paused  *redis.IntCmd
		runs    *redis.StringSliceCmd
	}
	pipe := e.rdb.Pipeline()
	byName := make(map[string]cmds, len(names))
	for _, q := range names {
		byName[q] = cmds{
			pending: pipe.LLen(ctx, pendingKey(q)),
			paused:  pipe.Exists(ctx, pausedKey(q)),
			runs:    pipe.LRange(ctx, durationsKey(q), 0, -1),
		}
	}
	if _, err := pipe.Exec(ctx); err != nil && err != redis.Nil {
		return nil, err
	}
	out := make(map[string]*simQueue, len(names))
	for q, c := range byName {
		sq := &simQueue{Pending: int(c.pending.Val()), Paused: c.paused.Val() > 0}
		var sum, n int64
		for _, raw := range c.runs.Val() {
			if ms, err := strconv.ParseInt(raw, 10, 64); err == nil && ms > 0 {
				sum += ms
				n++
			}
		}
		if n > 0 {
			sq.Avg = time.Duration(sum/n) * time.Millisecond
		}
		out[q] = sq
	}
	return out, nil
}

// fillDurations gives every queue a run time: its own, else the mean of the sub-queues of
// the same parent, else the mean of all known ones. It returns false when no queue has
// any, in which case all get one second so that the order of the tasks can still be simulated.
func fillDurations(state map[string]*simQueue) bool {
	byParent := map[string][]time.Duration{}
	var all []time.Duration
	for q, s := range state {
		if s.Avg > 0 {
			byParent[parentOf(q)] = append(byParent[parentOf(q)], s.Avg)
			all = append(all, s.Avg)
		}
	}
	for q, s := range state {
		if s.Avg > 0 {
			continue
		}
		switch siblings := byParent[parentOf(q)]; {
		case len(siblings) > 0:
			s.Avg = mean(siblings)
		case len(all) > 0:
			s.Avg = mean(all)
		default:
			s.Avg = time.Second
		}
	}
	return len(all) > 0
}

func mean(ds []time.Duration) time.Duration {
	var sum time.Duration
	for _, d := range ds {
		sum += d
	}
	return sum / time.Duration(len(ds))
}

// busySlots returns the remaining run time of the worker's in-flight tasks. When a task
// started is unknown, so each is counted as halfway through its queue's mean run time.
func busySlots(w liveWorker, state map[string]*simQueue) []time.Duration {
	var busy []time.Duration
	if w.byQueue != nil {
		queues := make([]string, 0, len(w.byQueue))
		for q := range w.byQueue {
			queues = append(queues, q)
		}
		sort.Strings(queues)
		for _, q := range queues {
			avg := time.Duration(0)
			if s := state[q]; s != nil {
				avg = s.Avg
			}
			for i := 0; i < w.byQueue[q]; i++ {
				busy = append(busy, avg/2)
			}
		}
	} else if w.active > 0 {
		// Older workers only report a total: use the mean of the queues they serve.
		var ds []time.Duration
		for q := range w.Weights {
			if s := state[q]; s != nil && s.Avg > 0 {
				ds = append(ds, s.Avg)
			}
		}
		for i := 0; i < w.active && len(ds) > 0; i++ {
			busy = append(busy, mean(ds)/2)
		}
	}
	if len(busy) > w.Concurrency {
		busy = busy[:w.Concurrency]
	}
	return busy
}
