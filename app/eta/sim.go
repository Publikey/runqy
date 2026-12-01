package eta

import (
	"container/heap"
	"sort"
	"time"

	queueworker "github.com/Publikey/runqy/queues"
)

// simQueue is the state of one sub-queue at the start of the simulation.
type simQueue struct {
	Pending int           // tasks waiting (for the target queue: the tasks ahead + the task itself)
	Paused  bool          // paused queues are never dequeued
	Avg     time.Duration // mean run time of one task; must be > 0
}

// simWorker is one live worker.
type simWorker struct {
	Weights     map[string]int  // sub-queue -> priority (0 = idle-only), held queues removed
	Concurrency int             // tasks it runs at once
	Busy        []time.Duration // remaining run time of each in-flight task
}

// simResult is the outcome for the target task.
type simResult struct {
	Reached    bool          // the target task was dequeued within the step budget
	TasksAhead int           // tasks dequeued before it, all queues together
	Wait       time.Duration // time until it is dequeued
}

// maxSimSteps bounds the work of one estimate; past it the wait is extrapolated.
const maxSimSteps = 20000

// simulate replays how the workers would empty the queues if nothing else arrived, and
// returns when the target queue's last counted task (the one we estimate) is dequeued.
//
// Each worker slot takes a task as soon as it is free, and keeps it for the queue's mean run
// time. The queue it takes from follows the workers' polling rules (runqy-worker
// queue_order.go), with the random weighted draw replaced by its expectation:
//   - weighted queues (priority >= 1) share a worker's dequeues in proportion to their
//     priority, among those that have pending tasks;
//   - the sub-queues of a strict parent are served highest priority first, the parent
//     competing against the other queues with the summed weight of its non-empty sub-queues;
//   - idle-only queues (priority 0) are served only when every weighted queue is empty.
func simulate(target string, queues map[string]*simQueue, workers []simWorker, strict map[string]bool) simResult {
	pending := make(map[string]int, len(queues))
	for name, q := range queues {
		if !q.Paused {
			pending[name] = q.Pending
		}
	}
	need := pending[target]
	if need <= 0 {
		return simResult{}
	}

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

	var res simResult
	served := 0 // target-queue tasks dequeued so far
	for steps := 0; slots.Len() > 0; steps++ {
		s := heap.Pop(&slots).(slot)
		q := states[s.worker].pick(pending)
		if q == "" {
			continue // nothing left for this worker: the slot stays idle
		}
		pending[q]--
		if q == target {
			served++
			if served == need {
				return simResult{Reached: true, TasksAhead: res.TasksAhead, Wait: s.free}
			}
		}
		res.TasksAhead++
		if steps >= maxSimSteps {
			if served == 0 {
				return simResult{}
			}
			// Same pace for the rest of the queue.
			scale := float64(need) / float64(served)
			return simResult{
				Reached:    true,
				TasksAhead: int(float64(res.TasksAhead) * scale),
				Wait:       time.Duration(float64(s.free) * scale),
			}
		}
		s.free += queues[q].Avg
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
func (ws *workerState) pick(pending map[string]int) string {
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
				if pending[q] <= 0 {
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
