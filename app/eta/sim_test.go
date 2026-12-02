package eta

import (
	"testing"
	"time"
)

const s = time.Second

func q(pending int, run time.Duration) *simQueue {
	return &simQueue{Pending: float64(pending), Run: run}
}

// sim estimates the last pending task of the target queue.
func sim(target string, queues map[string]*simQueue, workers []simWorker, strict map[string]bool) simResult {
	return simulate(target, int(queues[target].Pending), queues, workers, strict)
}

func TestSimulateSingleQueue(t *testing.T) {
	// 3 tasks ahead + ours, one slot, 10s per task.
	got := sim("a.default",
		map[string]*simQueue{"a.default": q(4, 10*s)},
		[]simWorker{{Weights: map[string]int{"a.default": 1}, Concurrency: 1}}, nil)
	if !got.Reached || got.TasksAhead != 3 || got.Wait != 30*s {
		t.Fatalf("got %+v, want 3 tasks ahead and a 30s wait", got)
	}
}

func TestSimulateSlotsRunInParallel(t *testing.T) {
	// 4 slots: the 4 tasks ahead start at once, ours takes the first slot freed.
	got := sim("a.default",
		map[string]*simQueue{"a.default": q(5, 10*s)},
		[]simWorker{
			{Weights: map[string]int{"a.default": 1}, Concurrency: 2},
			{Weights: map[string]int{"a.default": 1}, Concurrency: 2},
		}, nil)
	if !got.Reached || got.TasksAhead != 4 || got.Wait != 10*s {
		t.Fatalf("got %+v, want 4 tasks ahead and a 10s wait", got)
	}
}

func TestSimulateBusySlotDelaysStart(t *testing.T) {
	// First of its queue, but the only slot is busy for 7 more seconds.
	got := sim("a.default",
		map[string]*simQueue{"a.default": q(1, 10*s)},
		[]simWorker{{Weights: map[string]int{"a.default": 1}, Concurrency: 1, Busy: []time.Duration{7 * s}}}, nil)
	if !got.Reached || got.TasksAhead != 0 || got.Wait != 7*s {
		t.Fatalf("got %+v, want no task ahead and a 7s wait", got)
	}
}

func TestSimulateWeightedShare(t *testing.T) {
	// high:3 low:1, both backlogged: about 3 high tasks run for each low one, so the
	// 10th low task sees its 9 predecessors plus ~28 high tasks.
	got := sim("q.low",
		map[string]*simQueue{"q.high": q(1000, 1*s), "q.low": q(10, 1*s)},
		[]simWorker{{Weights: map[string]int{"q.high": 3, "q.low": 1}, Concurrency: 1}}, nil)
	if !got.Reached || got.TasksAhead < 34 || got.TasksAhead > 40 {
		t.Fatalf("got %+v, want about 37 tasks ahead", got)
	}
	if got.Wait != time.Duration(got.TasksAhead)*s {
		t.Fatalf("wait %v does not match %d tasks of 1s", got.Wait, got.TasksAhead)
	}
}

func TestSimulateWeightedShareEndsWhenHigherQueueEmpties(t *testing.T) {
	// Only 5 high tasks: they cannot delay the low task by more than 5.
	got := sim("q.low",
		map[string]*simQueue{"q.high": q(5, 1*s), "q.low": q(10, 1*s)},
		[]simWorker{{Weights: map[string]int{"q.high": 3, "q.low": 1}, Concurrency: 1}}, nil)
	if !got.Reached || got.TasksAhead != 14 {
		t.Fatalf("got %+v, want 14 tasks ahead (9 low + 5 high)", got)
	}
}

func TestSimulateStrictPriority(t *testing.T) {
	// Strict parent: every high task goes first, even though ours is next in q.low.
	got := sim("q.low",
		map[string]*simQueue{"q.high": q(20, 2*s), "q.low": q(1, 1*s)},
		[]simWorker{{Weights: map[string]int{"q.high": 3, "q.low": 1}, Concurrency: 1}},
		map[string]bool{"q": true})
	if !got.Reached || got.TasksAhead != 20 || got.Wait != 40*s {
		t.Fatalf("got %+v, want 20 tasks ahead and a 40s wait", got)
	}
}

func TestSimulateIdleOnlyWaitsForWeightedQueues(t *testing.T) {
	got := sim("batch.default",
		map[string]*simQueue{"live.default": q(6, 1*s), "batch.default": q(1, 1*s)},
		[]simWorker{{Weights: map[string]int{"live.default": 1, "batch.default": 0}, Concurrency: 1}}, nil)
	if !got.Reached || got.TasksAhead != 6 {
		t.Fatalf("got %+v, want the 6 weighted tasks first", got)
	}
}

func TestSimulatePausedQueueDoesNotCompete(t *testing.T) {
	got := sim("q.low",
		map[string]*simQueue{"q.high": {Pending: 50, Paused: true, Run: s}, "q.low": q(2, 1*s)},
		[]simWorker{{Weights: map[string]int{"q.high": 3, "q.low": 1}, Concurrency: 1}}, nil)
	if !got.Reached || got.TasksAhead != 1 {
		t.Fatalf("got %+v, want 1 task ahead", got)
	}
}

func TestSimulateOtherWorkersDrainCompetingQueue(t *testing.T) {
	// A second worker serves only q.high: it takes half of the high tasks away.
	queues := func() map[string]*simQueue {
		return map[string]*simQueue{"q.high": q(40, 1*s), "q.low": q(1, 1*s)}
	}
	shared := simWorker{Weights: map[string]int{"q.high": 1, "q.low": 1}, Concurrency: 1}
	alone := sim("q.low", queues(), []simWorker{shared}, map[string]bool{"q": true})
	helped := sim("q.low", queues(), []simWorker{shared, {Weights: map[string]int{"q.high": 1}, Concurrency: 1}}, map[string]bool{"q": true})
	if alone.Wait != 40*s || helped.Wait != 20*s {
		t.Fatalf("wait alone %v (want 40s), helped %v (want 20s)", alone.Wait, helped.Wait)
	}
}

func TestSimulateNoWorkerForTarget(t *testing.T) {
	got := sim("a.default",
		map[string]*simQueue{"a.default": q(1, s), "b.default": q(1, s)},
		[]simWorker{{Weights: map[string]int{"b.default": 1}, Concurrency: 1}}, nil)
	if got.Reached {
		t.Fatalf("got %+v, want not reached", got)
	}
}

func TestSimulateExtrapolatesPastStepBudget(t *testing.T) {
	n := maxSimSteps * 3
	got := sim("a.default",
		map[string]*simQueue{"a.default": q(n, 1*s)},
		[]simWorker{{Weights: map[string]int{"a.default": 1}, Concurrency: 1}}, nil)
	want := time.Duration(n-1) * s
	if !got.Reached || got.Wait < want*99/100 || got.Wait > want*101/100 {
		t.Fatalf("got %+v, want a wait of about %v", got, want)
	}
}

func TestSimulateArrivalsInAHigherQueue(t *testing.T) {
	// Strict parent, one slot, 1s tasks. q.high is empty now but receives a task every 2s:
	// half of the capacity goes to it, so the 10 low tasks ahead take about twice as long.
	queues := map[string]*simQueue{"q.high": {Run: s, Rate: 0.5}, "q.low": q(11, s)}
	got := sim("q.low", queues, []simWorker{{Weights: map[string]int{"q.high": 3, "q.low": 1}, Concurrency: 1}}, map[string]bool{"q": true})
	if !got.Reached || got.Wait < 17*s || got.Wait > 22*s {
		t.Fatalf("got %+v, want a wait of about 20s", got)
	}
}

func TestSimulateStarved(t *testing.T) {
	// q.high receives 2 tasks per second and the only slot runs one per second: the strict
	// lower queue never gets a turn.
	queues := map[string]*simQueue{"q.high": {Pending: 5, Run: s, Rate: 2}, "q.low": q(1, s)}
	got := sim("q.low", queues, []simWorker{{Weights: map[string]int{"q.high": 3, "q.low": 1}, Concurrency: 1}}, map[string]bool{"q": true})
	if got.Reached || !got.Starved {
		t.Fatalf("got %+v, want starved", got)
	}
}

func TestSimulateIdleWorkerTakesArrivals(t *testing.T) {
	// A second worker serves only q.high, which is empty at first: it must come back for
	// the tasks that arrive there instead of leaving them all to the shared worker.
	queues := map[string]*simQueue{"q.high": {Run: s, Rate: 0.9}, "q.low": q(21, s)}
	shared := simWorker{Weights: map[string]int{"q.high": 3, "q.low": 1}, Concurrency: 1}
	alone := sim("q.low", queues, []simWorker{shared}, map[string]bool{"q": true})
	helped := sim("q.low", queues, []simWorker{shared, {Weights: map[string]int{"q.high": 1}, Concurrency: 1}}, map[string]bool{"q": true})
	if !alone.Reached || !helped.Reached || helped.Wait >= alone.Wait/2 {
		t.Fatalf("wait alone %v, helped %v: the second worker should absorb most arrivals", alone.Wait, helped.Wait)
	}
}
