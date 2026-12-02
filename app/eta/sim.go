package eta

import (
	"container/heap"
	"sort"
	"time"

	queueworker "github.com/Publikey/runqy/queues"
)

// simQueue is the state of one sub-queue at the start of the simulation.
type simQueue struct {
	Pending float64       // tasks waiting (not used for the target queue, see simulate)
	Paused  bool          // paused queues are never dequeued
	Run     time.Duration // run time of one task in this simulation; must be > 0
	Rate    float64       // new tasks arriving per second while the simulation runs
}

// simWorker is one live worker.
type simWorker struct {
	Weights     map[string]int  // sub-queue -> priority (0 = idle-only), held queues removed
	Concurrency int             // tasks it runs at once
	Busy        []time.Duration // time before each occupied slot is free
}

// simResult is the outcome for the target task.
type simResult struct {
	Reached bool // the target task is dequeued
	// Starved: workers serve the target queue, but the queues that go before it take all
	// their capacity for as far as the simulation looks.
	Starved    bool
	TasksAhead int           // tasks dequeued before it, all queues together
	Wait       time.Duration // time until it is dequeued
}

// Bounds of one simulation; past them the wait is extrapolated.
const (
	maxSimSteps = 20000
	simHorizon  = 7 * 24 * time.Hour
)

// simulate replays how the workers would empty the queues, and returns when the target
// task, which has need-1 tasks before it in the target queue, is dequeued.
//
// Each worker slot takes a task as soon as it is free, and keeps it for the queue's run
// time. Meanwhile the other queues keep receiving tasks at their recent rate. The queue a
// slot takes from follows the workers' polling rules (runqy-worker queue_order.go), with
// the random weighted draw replaced by its expectation:
//   - weighted queues (priority >= 1) share a worker's dequeues in proportion to their
//     priority, among those that have pending tasks;
//   - the sub-queues of a strict parent are served highest priority first, the parent
//     competing against the other queues with the summed weight of its non-empty sub-queues;
//   - idle-only queues (priority 0) are served only when every weighted queue is empty.
func simulate(target string, need int, queues map[string]*simQueue, workers []simWorker, strict map[string]bool) simResult {
	tq := queues[target]
	if need <= 0 || tq == nil || tq.Paused {
		return simResult{}
	}
	pending := make(map[string]float64, len(queues))
	var arriving []string // queues that receive tasks during the simulation
	for name, q := range queues {
		if q.Paused {
			continue
		}
		pending[name] = q.Pending
		if q.Rate > 0 && name != target {
			arriving = append(arriving, name)
		}
	}
	// Tasks arriving in the target queue land behind the task: they do not count.
	pending[target] = float64(need)

	var slots slotHeap
	states := make([]*workerState, len(workers))
	for i, w := range workers {
		states[i] = newWorkerState(w, strict)
		n := w.Concurrency
		if n < 1 {
			n = 1
		}
		for s := 0; s < n; s++ {
			var free time.Duration
			if s < len(w.Busy) {
				free = w.Busy[s]
			}
			slots = append(slots, slot{free: free, worker: i})
		}
	}
	heap.Init(&slots)

	var clock time.Duration
	ahead := 0  // tasks dequeued so far
	served := 0 // of which from the target queue
	for steps := 0; slots.Len() > 0; steps++ {
		s := heap.Pop(&slots).(slot)
		if steps >= maxSimSteps || s.free > simHorizon {
			if served == 0 {
				return simResult{Starved: true}
			}
			// Same pace for the rest of the queue.
			scale := float64(need) / float64(served)
			return simResult{
				Reached:    true,
				TasksAhead: int(float64(ahead) * scale),
				Wait:       time.Duration(float64(clock) * scale),
			}
		}
		if s.free > clock {
			elapsed := (s.free - clock).Seconds()
			for _, name := range arriving {
				pending[name] += queues[name].Rate * elapsed
			}
			clock = s.free
		}
		q := states[s.worker].pick(pending)
		if q == "" {
			// Nothing for this worker now: the slot waits for the next task to arrive in
			// one of its queues, or stays idle for good when none will.
			if wait, ok := states[s.worker].nextArrival(pending, queues, target); ok {
				s.free = clock + wait
				heap.Push(&slots, s)
			}
			continue
		}
		pending[q]--
		if q == target {
			served++
			if served == need {
				return simResult{Reached: true, TasksAhead: ahead, Wait: clock}
			}
		}
		ahead++
		s.free = clock + queues[q].Run
		heap.Push(&slots, s)
	}
	return simResult{}
}

// workerState picks, for one worker, the queue of its next dequeue.
type workerState struct {
	groups []*pollGroup
}

// pollGroup is what competes in a worker's draw: a single sub-queue, or all the sub-queues
// of a strict parent that share a tier (weighted or idle-only).
type pollGroup struct {
	queues  []string // descending priority, then name
	weights []int
	idle    bool
	pass    float64 // stride scheduling: the group with the lowest pass is served next
}

func newWorkerState(w simWorker, strict map[string]bool) *workerState {
	names := make([]string, 0, len(w.Weights))
	for q := range w.Weights {
		names = append(names, q)
	}
	sort.Slice(names, func(i, j int) bool {
		if w.Weights[names[i]] != w.Weights[names[j]] {
			return w.Weights[names[i]] > w.Weights[names[j]]
		}
		return names[i] < names[j]
	})
	ws := &workerState{}
	byKey := map[string]*pollGroup{}
	for _, q := range names {
		weight := w.Weights[q]
		if weight < 0 {
			weight = 0
		}
		key := q
		if p := parentOf(q); strict[p] {
			key = p + "|strict"
			if weight == 0 {
				key = p + "|strict-idle"
			}
		}
		g := byKey[key]
		if g == nil {
			g = &pollGroup{idle: weight == 0}
			byKey[key] = g
			ws.groups = append(ws.groups, g)
		}
		g.queues = append(g.queues, q)
		g.weights = append(g.weights, weight)
	}
	return ws
}

// pick returns the queue served by the worker's next dequeue ("" when all are empty).
func (ws *workerState) pick(pending map[string]float64) string {
	for _, idle := range []bool{false, true} {
		var best *pollGroup
		bestQueue, bestWeight := "", 0
		var bestPass float64
		for _, g := range ws.groups {
			if g.idle != idle {
				continue
			}
			first, weight := "", 0
			for i, q := range g.queues {
				if pending[q] < 1-1e-9 {
					continue
				}
				if first == "" {
					first = q
				}
				if idle {
					weight++
				} else {
					weight += g.weights[i]
				}
			}
			if first == "" {
				continue
			}
			// A group starts half a stride in, so the first picks already follow the weights.
			pass := g.pass + 0.5/float64(weight)
			if best == nil || pass < bestPass {
				best, bestQueue, bestWeight, bestPass = g, first, weight, pass
			}
		}
		if best != nil {
			best.pass += 1 / float64(bestWeight)
			return bestQueue
		}
	}
	return ""
}

// nextArrival returns how long until one of the worker's queues holds a whole task again.
func (ws *workerState) nextArrival(pending map[string]float64, queues map[string]*simQueue, target string) (time.Duration, bool) {
	best := time.Duration(-1)
	for _, g := range ws.groups {
		for _, name := range g.queues {
			q := queues[name]
			if q == nil || q.Paused || q.Rate <= 0 || name == target {
				continue
			}
			wait := time.Duration((1-pending[name])/q.Rate*float64(time.Second)) + time.Millisecond
			if wait < time.Millisecond {
				wait = time.Millisecond
			}
			if best < 0 || wait < best {
				best = wait
			}
		}
	}
	return best, best >= 0
}

func parentOf(queue string) string {
	parent, _, _ := queueworker.ParseQueueName(queue)
	return parent
}

type slot struct {
	free   time.Duration // when the slot can take its next task
	worker int
}

type slotHeap []slot

func (h slotHeap) Len() int { return len(h) }
func (h slotHeap) Less(i, j int) bool {
	if h[i].free != h[j].free {
		return h[i].free < h[j].free
	}
	return h[i].worker < h[j].worker
}
func (h slotHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *slotHeap) Push(x any)   { *h = append(*h, x.(slot)) }
func (h *slotHeap) Pop() any {
	old := *h
	n := len(old)
	x := old[n-1]
	*h = old[:n-1]
	return x
}
