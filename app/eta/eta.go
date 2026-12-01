// Package eta tells a pending task where it stands: its exact position in its sub-queue,
// and an estimate of how many tasks will run before it and how long it will wait.
//
// Only the position in the sub-queue is exact. Workers share their slots between several
// sub-queues according to their priorities, so the rest is a simulation (see simulate) fed
// with the pending counts, the live workers and their in-flight tasks, the run times
// workers record per queue and the rate at which tasks arrive.
package eta

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Publikey/runqy/health"
	queueworker "github.com/Publikey/runqy/queues"
	"github.com/Publikey/runqy/timings"
	"github.com/redis/go-redis/v9"
)

// Why an estimate is missing.
const (
	ReasonQueuePaused    = "queue_paused"     // the sub-queue is paused: nothing is dequeued
	ReasonNoWorkers      = "no_workers"       // no live worker serves the sub-queue
	ReasonNoDurationData = "no_duration_data" // no task has completed yet (or workers are too old to report run times)
	ReasonStarved        = "starved"          // higher-priority queues take all the capacity of its workers
)

// AssumptionScaleUp marks an estimate made with no live worker, counting on the machine
// the autoscaler is expected to bring up.
const AssumptionScaleUp = "scale_up"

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
	// EstimatedWaitSeconds is the estimated time before a worker picks the task: mean run
	// times, tasks keep arriving in the other queues at their recent rate.
	EstimatedWaitSeconds *float64 `json:"estimated_wait_seconds"`
	// EstimatedWaitLowSeconds and EstimatedWaitHighSeconds bracket it: median run times
	// and no new task, 90th percentile run times and the same arrivals.
	EstimatedWaitLowSeconds  *float64 `json:"estimated_wait_low_seconds"`
	EstimatedWaitHighSeconds *float64 `json:"estimated_wait_high_seconds"`
	// EstimatedRunSeconds is the mean run time of the sub-queue's recent tasks.
	EstimatedRunSeconds *float64 `json:"estimated_run_seconds"`
	// EstimatedTotalSeconds is wait + run: the estimated time before the result is ready.
	EstimatedTotalSeconds *float64   `json:"estimated_total_seconds"`
	EstimatedStartAt      *time.Time `json:"estimated_start_at"`
	EstimatedCompletionAt *time.Time `json:"estimated_completion_at"`
	// Workers is the number of live workers serving the sub-queue, Slots their total concurrency.
	Workers int `json:"workers"`
	Slots   int `json:"slots"`
	// Assumption is set when the estimate counts on something that has not happened yet
	// (AssumptionScaleUp).
	Assumption string `json:"assumption,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// QueueSource lists the configured queues (strict_priority, sub-queue priorities).
type QueueSource interface {
	ListAllQueuesWithSubQueues(ctx context.Context) ([]queueworker.QueueWithSubQueues, error)
}

// ScaleUpSource tells whether the autoscaler is expected to bring a worker for a parent
// queue that has none, and in how long.
type ScaleUpSource interface {
	ExpectedWorker(ctx context.Context, parent string, now time.Time) (in time.Duration, ok bool)
}

const (
	// snapshotTTL is how long the workers and queue settings are reused between estimates,
	// so that clients polling a task do not make the server re-read them every time.
	snapshotTTL = 3 * time.Second
	// positionTTL is how long the answer for one task is reused: a client polling faster
	// gets the same answer without the server walking the queue again.
	positionTTL     = time.Second
	positionEntries = 5000
	// maxActiveRead bounds the in-flight tasks read per sub-queue.
	maxActiveRead = 256
)

// Estimator computes Positions.
type Estimator struct {
	rdb     redis.UniversalClient
	queues  QueueSource // may be nil: no queue is strict
	now     func() time.Time
	clock   *timings.Clock // Redis clock: task timestamps are on it
	scaleUp ScaleUpSource

	noLPOS atomic.Bool // the Redis server has no LPOS: use the script

	mu        sync.Mutex
	snap      *snapshot
	positions map[string]cachedPosition
}

type snapshot struct {
	at      time.Time
	workers []health.Worker
	strict  map[string]bool
	subs    map[string]map[string]int // parent -> sub-queue full name -> priority
}

type cachedPosition struct {
	at  time.Time
	pos *Position
}

// New creates an Estimator.
func New(rdb redis.UniversalClient, queues QueueSource) *Estimator {
	return &Estimator{rdb: rdb, queues: queues, now: time.Now, positions: map[string]cachedPosition{}}
}

// SetClock makes the estimator read task timestamps against the Redis clock.
func (e *Estimator) SetClock(c *timings.Clock) { e.clock = c }

// SetScaleUpSource lets estimates for a queue without workers count on the autoscaler.
func (e *Estimator) SetScaleUpSource(s ScaleUpSource) { e.scaleUp = s }

// positionScript returns {tasks ahead, pending length} for a task id in a pending list, or
// {-1, length} when it is not there. Tasks are pushed on the left and popped on the right.
// Used when the server has no LPOS (Redis < 6.0.6).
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

// locate returns how many tasks are before the task in its pending list and the length
// of the list; found is false when the task is not pending there.
func (e *Estimator) locate(ctx context.Context, queue, taskID string) (ahead, n int, found bool, err error) {
	key := pendingKey(queue)
	if !e.noLPOS.Load() {
		// LPOS from the tail (the side workers pop) inside a transaction with LLEN.
		var idx *redis.IntCmd
		var length *redis.IntCmd
		_, err := e.rdb.TxPipelined(ctx, func(p redis.Pipeliner) error {
			idx = p.LPos(ctx, key, taskID, redis.LPosArgs{Rank: -1})
			length = p.LLen(ctx, key)
			return nil
		})
		switch {
		case err == nil:
			return int(length.Val() - 1 - idx.Val()), int(length.Val()), true, nil
		case err == redis.Nil:
			return 0, int(length.Val()), false, nil
		case strings.Contains(strings.ToLower(err.Error()), "unknown command"):
			e.noLPOS.Store(true)
		default:
			return 0, 0, false, err
		}
	}
	res, err := positionScript.Run(ctx, e.rdb, []string{key}, taskID).Int64Slice()
	if err != nil || len(res) != 2 {
		return 0, 0, false, err
	}
	return int(res[0]), int(res[1]), res[0] >= 0, nil
}

// Estimate returns the position of a task in its sub-queue, or nil when the task is not
// pending there.
func (e *Estimator) Estimate(ctx context.Context, queue, taskID string) (*Position, error) {
	if e == nil {
		return nil, nil
	}
	cacheKey := queue + "\x00" + taskID
	if pos := e.cached(cacheKey); pos != nil {
		return pos, nil
	}
	ahead, n, found, err := e.locate(ctx, queue, taskID)
	if err != nil || !found {
		return nil, err
	}
	pos, err := e.estimate(ctx, queue, ahead, n, true)
	if err != nil {
		return nil, err
	}
	e.remember(cacheKey, pos)
	return pos, nil
}

// EstimateNew estimates the wait of a task that would be enqueued now in the sub-queue.
// With scaleUp false, a queue without workers gets no estimate even when the autoscaler
// is expected to bring one (what the autoscaler itself must look at).
func (e *Estimator) EstimateNew(ctx context.Context, queue string, scaleUp bool) (*Position, error) {
	if e == nil {
		return nil, nil
	}
	n, err := e.rdb.LLen(ctx, pendingKey(queue)).Result()
	if err != nil {
		return nil, err
	}
	return e.estimate(ctx, queue, int(n), int(n)+1, scaleUp)
}

// WaitOf is the estimated wait of a task enqueued now in the sub-queue, as the workers
// that exist today would serve it; ok is false when it cannot be estimated. It is what the
// estimated_wait alert rule and scale-up trigger look at.
func (e *Estimator) WaitOf(ctx context.Context, queue string) (time.Duration, bool) {
	pos, err := e.EstimateNew(ctx, queue, false)
	if err != nil || pos == nil || pos.EstimatedWaitSeconds == nil {
		return 0, false
	}
	return time.Duration(*pos.EstimatedWaitSeconds * float64(time.Second)), true
}

func (e *Estimator) cached(key string) *Position {
	e.mu.Lock()
	defer e.mu.Unlock()
	c, ok := e.positions[key]
	if !ok || e.now().Sub(c.at) >= positionTTL || e.now().Before(c.at) {
		return nil
	}
	cp := *c.pos
	return &cp
}

func (e *Estimator) remember(key string, pos *Position) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.positions) >= positionEntries {
		e.positions = map[string]cachedPosition{}
	}
	cp := *pos
	e.positions[key] = cachedPosition{at: e.now(), pos: &cp}
}

// estimate fills a Position for the task that has `ahead` tasks before it in a sub-queue
// of n pending tasks.
func (e *Estimator) estimate(ctx context.Context, queue string, ahead, n int, allowScaleUp bool) (*Position, error) {
	pos := &Position{Position: ahead + 1, QueuePending: n}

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
	if pos.Workers == 0 && allowScaleUp && e.scaleUp != nil {
		parent := parentOf(queue)
		if in, ok := e.scaleUp.ExpectedWorker(ctx, parent, now); ok {
			// The machine to come: every sub-queue of the parent, one task at a time,
			// free once it has booted.
			weights := map[string]int{queue: 1}
			for name, prio := range snap.subs[parent] {
				weights[name] = prio
			}
			workers = append(workers, liveWorker{
				simWorker: simWorker{Weights: weights, Concurrency: 1},
				booting:   in,
			})
			pos.Assumption = AssumptionScaleUp
		}
	}
	workers, names := component(queue, workers)

	state, err := e.loadQueues(ctx, names, now)
	if err != nil {
		return nil, err
	}
	target := state[queue]
	haveDurations := fillRunTimes(state)
	if haveDurations {
		pos.EstimatedRunSeconds = seconds(target.run.mean)
	}

	switch {
	case target.paused:
		pos.Reason = ReasonQueuePaused
		return pos, nil
	case pos.Workers == 0 && pos.Assumption == "":
		pos.Reason = ReasonNoWorkers
		return pos, nil
	}

	redisNow := e.clock.Now()
	run := func(v variant) simResult {
		queues := make(map[string]*simQueue, len(state))
		for name, q := range state {
			sq := &simQueue{Pending: float64(q.pending), Paused: q.paused, Run: v.run(q.run)}
			if v.arrivals {
				sq.Rate = q.rate
			}
			queues[name] = sq
		}
		sims := make([]simWorker, len(workers))
		for i, w := range workers {
			sims[i] = w.simWorker
			sims[i].Busy = busySlots(w, state, v, redisNow)
		}
		return simulate(queue, ahead+1, queues, sims, snap.strict)
	}

	sim := run(variantExpected)
	switch {
	case sim.Starved:
		pos.Reason = ReasonStarved
		return pos, nil
	case !sim.Reached:
		pos.Reason = ReasonNoWorkers
		return pos, nil
	}
	pos.EstimatedTasksAhead = &sim.TasksAhead
	if !haveDurations {
		pos.Reason = ReasonNoDurationData
		return pos, nil
	}
	pos.EstimatedWaitSeconds = seconds(sim.Wait)
	pos.EstimatedTotalSeconds = seconds(sim.Wait + target.run.mean)
	start := now.Add(sim.Wait).UTC().Truncate(time.Second)
	done := now.Add(sim.Wait + target.run.mean).UTC().Truncate(time.Second)
	pos.EstimatedStartAt, pos.EstimatedCompletionAt = &start, &done

	// The bracket never excludes the estimate itself (a skewed queue can have a median
	// above its mean, or new arrivals can outweigh shorter run times).
	low, high := sim.Wait, sim.Wait
	if r := run(variantLow); r.Reached && r.Wait < low {
		low = r.Wait
	}
	if r := run(variantHigh); r.Reached && r.Wait > high {
		high = r.Wait
	}
	pos.EstimatedWaitLowSeconds, pos.EstimatedWaitHighSeconds = seconds(low), seconds(high)
	return pos, nil
}

// variant is one way to run the simulation.
type variant struct {
	run      func(runStats) time.Duration
	arrivals bool // tasks keep arriving in the other queues
}

var (
	variantExpected = variant{run: func(r runStats) time.Duration { return r.mean }, arrivals: true}
	variantLow      = variant{run: func(r runStats) time.Duration { return r.p50 }}
	variantHigh     = variant{run: func(r runStats) time.Duration { return r.p90 }, arrivals: true}
)

func seconds(d time.Duration) *float64 {
	s := float64(d.Milliseconds()) / 1000
	return &s
}

func pendingKey(queue string) string   { return "asynq:{" + queue + "}:pending" }
func activeKey(queue string) string    { return "asynq:{" + queue + "}:active" }
func pausedKey(queue string) string    { return "asynq:{" + queue + "}:paused" }
func durationsKey(queue string) string { return "asynq:{" + queue + "}:durations" }
func waitsKey(queue string) string     { return "asynq:{" + queue + "}:waits" }
func taskKey(queue, id string) string  { return "asynq:{" + queue + "}:t:" + id }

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
	s := &snapshot{at: now, workers: workers, strict: map[string]bool{}, subs: map[string]map[string]int{}}
	if e.queues != nil {
		// Best effort: without the queue settings every queue is treated as weighted.
		if all, err := e.queues.ListAllQueuesWithSubQueues(ctx); err == nil {
			for _, q := range all {
				if q.Deployment != nil && q.Deployment.StrictPriority {
					s.strict[q.Name] = true
				}
				subs := map[string]int{}
				for _, sq := range q.SubQueues {
					if sq.Enabled {
						subs[queueworker.BuildFullQueueName(q.Name, sq.Name)] = sq.Priority
					}
				}
				s.subs[q.Name] = subs
			}
		}
	}
	e.snap = s
	return s, nil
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

// liveWorker is a worker able to take tasks, with the sub-queues it polls.
type liveWorker struct {
	simWorker
	id      string
	active  int            // in-flight tasks, -1 when unknown
	byQueue map[string]int // in-flight tasks per sub-queue (nil when not reported)
	// booting is set for a machine that is not there yet: its slots are free after it.
	booting time.Duration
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
		lw := liveWorker{simWorker: simWorker{Weights: weights, Concurrency: w.Concurrency}, id: w.ID, active: w.Active}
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

// runStats summarises the recorded run times of a sub-queue.
type runStats struct {
	n              int
	mean, p50, p90 time.Duration
}

// inFlight is a task being run, as far as the task hash tells.
type inFlight struct {
	worker    string // empty when its worker did not stamp it (older workers)
	startedMs int64  // Redis clock; 0 when unknown
}

// queueState is what the estimate needs to know about one sub-queue.
type queueState struct {
	pending int
	paused  bool
	run     runStats
	rate    float64 // tasks arriving per second, over the last minutes
	active  []inFlight
}

// loadQueues reads the state of each sub-queue.
func (e *Estimator) loadQueues(ctx context.Context, names []string, now time.Time) (map[string]*queueState, error) {
	type cmds struct {
		pending  *redis.IntCmd
		paused   *redis.IntCmd
		runs     *redis.StringSliceCmd
		active   *redis.StringSliceCmd
		arrivals []*redis.StringCmd
	}
	minutes := arrivalMinutes(e.clock.Now())
	pipe := e.rdb.Pipeline()
	byName := make(map[string]cmds, len(names))
	for _, q := range names {
		c := cmds{
			pending: pipe.LLen(ctx, pendingKey(q)),
			paused:  pipe.Exists(ctx, pausedKey(q)),
			runs:    pipe.LRange(ctx, durationsKey(q), 0, -1),
			active:  pipe.LRange(ctx, activeKey(q), 0, maxActiveRead-1),
		}
		for _, m := range minutes {
			c.arrivals = append(c.arrivals, pipe.Get(ctx, arrivalsKey(q, m)))
		}
		byName[q] = c
	}
	if _, err := pipe.Exec(ctx); err != nil && err != redis.Nil {
		return nil, err
	}

	out := make(map[string]*queueState, len(names))
	type started struct {
		queue string
		cmd   *redis.SliceCmd
	}
	var flights []started
	pipe = e.rdb.Pipeline()
	for q, c := range byName {
		st := &queueState{pending: int(c.pending.Val()), paused: c.paused.Val() > 0}
		st.run = statsOf(parseMillis(c.runs.Val()))
		var arrived int64
		for _, a := range c.arrivals {
			if n, err := a.Int64(); err == nil {
				arrived += n
			}
		}
		st.rate = float64(arrived) / (float64(len(minutes)) * 60)
		for _, id := range c.active.Val() {
			flights = append(flights, started{q, pipe.HMGet(ctx, taskKey(q, id), "started_at_ms", "worker")})
		}
		out[q] = st
	}
	if len(flights) > 0 {
		if _, err := pipe.Exec(ctx); err != nil && err != redis.Nil {
			return nil, err
		}
		for _, f := range flights {
			vals := f.cmd.Val()
			var fl inFlight
			if len(vals) == 2 {
				if s, ok := vals[0].(string); ok {
					fl.startedMs, _ = strconv.ParseInt(s, 10, 64)
				}
				fl.worker, _ = vals[1].(string)
			}
			out[f.queue].active = append(out[f.queue].active, fl)
		}
	}
	return out, nil
}

func parseMillis(raw []string) []time.Duration {
	out := make([]time.Duration, 0, len(raw))
	for _, s := range raw {
		// A wait sample may carry the estimate after a colon: only the first number here.
		if i := strings.IndexByte(s, ':'); i >= 0 {
			s = s[:i]
		}
		if ms, err := strconv.ParseInt(s, 10, 64); err == nil && ms >= 0 {
			out = append(out, time.Duration(ms)*time.Millisecond)
		}
	}
	return out
}

// statsOf summarises samples (zero value when there is none).
func statsOf(samples []time.Duration) runStats {
	if len(samples) == 0 {
		return runStats{}
	}
	sorted := append([]time.Duration(nil), samples...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	var sum time.Duration
	for _, d := range sorted {
		sum += d
	}
	return runStats{
		n:    len(sorted),
		mean: sum / time.Duration(len(sorted)),
		p50:  percentile(sorted, 0.50),
		p90:  percentile(sorted, 0.90),
	}
}

// percentile reads a percentile from sorted samples (nearest rank).
func percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	i := int(p*float64(len(sorted))+0.999999) - 1
	if i < 0 {
		i = 0
	}
	if i >= len(sorted) {
		i = len(sorted) - 1
	}
	return sorted[i]
}

// fillRunTimes gives every queue run times: its own, else the mean of the sub-queues of
// the same parent, else the mean of all known ones. It returns false when no queue has
// any, in which case all get one second so that the order of the tasks can still be simulated.
func fillRunTimes(state map[string]*queueState) bool {
	byParent := map[string][]runStats{}
	var all []runStats
	for q, s := range state {
		if s.run.n > 0 && s.run.mean > 0 {
			byParent[parentOf(q)] = append(byParent[parentOf(q)], s.run)
			all = append(all, s.run)
		}
	}
	for q, s := range state {
		if s.run.n > 0 && s.run.mean > 0 {
			continue
		}
		switch siblings := byParent[parentOf(q)]; {
		case len(siblings) > 0:
			s.run = meanStats(siblings)
		case len(all) > 0:
			s.run = meanStats(all)
		default:
			s.run = runStats{mean: time.Second, p50: time.Second, p90: time.Second}
		}
	}
	return len(all) > 0
}

func meanStats(rs []runStats) runStats {
	var out runStats
	for _, r := range rs {
		out.mean += r.mean
		out.p50 += r.p50
		out.p90 += r.p90
	}
	n := time.Duration(len(rs))
	return runStats{mean: out.mean / n, p50: out.p50 / n, p90: out.p90 / n}
}

// busySlots returns the time before each occupied slot of the worker is free.
//
// A task stamped by its worker has a known start: it has its queue's run time minus what
// it already ran left, or a quarter of the run time once it has overrun it. In-flight
// tasks the heartbeat counts but that carry no stamp (older workers) are taken as halfway.
func busySlots(w liveWorker, state map[string]*queueState, v variant, redisNow time.Time) []time.Duration {
	if w.booting > 0 {
		busy := make([]time.Duration, w.Concurrency)
		for i := range busy {
			busy[i] = w.booting
		}
		return busy
	}
	var busy []time.Duration
	known := map[string]int{}
	queues := make([]string, 0, len(state))
	for q := range state {
		queues = append(queues, q)
	}
	sort.Strings(queues)
	for _, q := range queues {
		run := v.run(state[q].run)
		for _, f := range state[q].active {
			if f.worker == "" || f.worker != w.id {
				continue
			}
			known[q]++
			left := run / 2
			if f.startedMs > 0 {
				if left = run - redisNow.Sub(time.UnixMilli(f.startedMs)); left < run/4 {
					left = run / 4
				}
			}
			busy = append(busy, left)
		}
	}
	total := len(busy)
	if w.byQueue != nil {
		for _, q := range queues {
			for i := known[q]; i < w.byQueue[q]; i++ {
				busy = append(busy, v.run(state[q].run)/2)
			}
		}
	} else if w.active > total {
		// Only a total is reported: use the mean of the queues the worker serves.
		var sum time.Duration
		n := 0
		for q := range w.Weights {
			if s := state[q]; s != nil {
				sum += v.run(s.run)
				n++
			}
		}
		for i := total; i < w.active && n > 0; i++ {
			busy = append(busy, sum/time.Duration(n)/2)
		}
	}
	sort.Slice(busy, func(i, j int) bool { return busy[i] > busy[j] })
	if len(busy) > w.Concurrency {
		busy = busy[len(busy)-w.Concurrency:]
	}
	return busy
}

// ---- Arrivals ----

// Tasks enqueued per sub-queue are counted per minute (asynq:{queue}:arrivals:<minute>):
// the estimate assumes the other queues keep receiving tasks at the rate of the last
// arrivalWindow full minutes.
const (
	arrivalWindow = 10
	arrivalsTTL   = 30 * time.Minute
)

func arrivalsKey(queue string, minute int64) string {
	return "asynq:{" + queue + "}:arrivals:" + strconv.FormatInt(minute, 10)
}

// arrivalMinutes lists the last full minutes before now.
func arrivalMinutes(now time.Time) []int64 {
	current := now.Unix() / 60
	out := make([]int64, 0, arrivalWindow)
	for m := current - arrivalWindow; m < current; m++ {
		out = append(out, m)
	}
	return out
}

// RecordArrivals counts n tasks enqueued in a sub-queue at now. Queue it on a pipeline or
// run it directly; it is best effort.
func RecordArrivals(ctx context.Context, rdb redis.Cmdable, queue string, n int, now time.Time) {
	if n <= 0 {
		return
	}
	key := arrivalsKey(queue, now.Unix()/60)
	rdb.IncrBy(ctx, key, int64(n))
	rdb.Expire(ctx, key, arrivalsTTL)
}

// ---- Estimate kept on the task ----

// recordEstimateCmd stores the wait estimated at enqueue on the task, if it still exists.
var recordEstimateCmd = redis.NewScript(`
if redis.call("EXISTS", KEYS[1]) == 1 then
	redis.call("HSET", KEYS[1], "estimated_wait_ms", ARGV[1])
end
return 1`)

// RecordEstimate keeps the wait estimated for a task that was just enqueued on the task
// itself. The worker that picks it reports the pair (estimated, actual), which is how the
// accuracy of the estimates is measured (QueueTimings).
func (e *Estimator) RecordEstimate(ctx context.Context, queue, taskID string, pos *Position) {
	if e == nil || pos == nil || pos.EstimatedWaitSeconds == nil {
		return
	}
	ms := int64(*pos.EstimatedWaitSeconds * 1000)
	_ = recordEstimateCmd.Run(ctx, e.rdb, []string{taskKey(queue, taskID)}, ms).Err()
}
