package alerts

import (
	"testing"
	"time"

	"github.com/Publikey/runqy/health"
	queueworker "github.com/Publikey/runqy/queues"
)

// A rule listing sub_queues only looks at their pending jobs: the backlog of a sub-queue
// left out (typically an idle-only, priority 0 one) does not fire it.
func TestRuleSubQueuesLimitTheLoad(t *testing.T) {
	q := health.QueueHealth{
		Name: "images", Pending: 900, Latency: time.Hour,
		BySub: map[string]health.SubQueueLoad{
			"paid": {Pending: 0},
			"free": {Pending: 900, Latency: time.Hour},
		},
	}
	rules := []queueworker.AlertRule{
		{Type: queueworker.AlertPending, Threshold: 100},
		{Type: queueworker.AlertLatency, MaxLatency: "10m"},
		{Type: queueworker.AlertNoWorkers},
	}
	for _, r := range rules {
		if active, _, _ := checkRule(r, q); !active {
			t.Errorf("%s over the whole queue: not active", r.Type)
		}
		r.SubQueues = []string{"paid"}
		if active, _, _ := checkRule(r, q); active {
			t.Errorf("%s limited to paid: active on the free backlog", r.Type)
		}
		r.SubQueues = []string{"paid", "free"}
		if active, _, _ := checkRule(r, q); !active {
			t.Errorf("%s watching paid and free: not active", r.Type)
		}
	}

	// the selected sub-queue's own load still fires
	q.BySub["paid"] = health.SubQueueLoad{Pending: 150, Latency: 20 * time.Minute}
	for _, r := range rules {
		r.SubQueues = []string{"paid"}
		if active, _, _ := checkRule(r, q); !active {
			t.Errorf("%s limited to paid with a paid backlog: not active", r.Type)
		}
	}
}

// estimated_wait fires when a task enqueued now would wait longer than max_wait, on the
// sub-queues it watches, and stays quiet without an estimate.
func TestEstimatedWaitRule(t *testing.T) {
	q := health.QueueHealth{
		Name: "images", Workers: 1, Pending: 12,
		BySub: map[string]health.SubQueueLoad{
			"paid": {Pending: 2, EstimatedWait: 30 * time.Second, HasEstimate: true},
			"free": {Pending: 10, EstimatedWait: 20 * time.Minute, HasEstimate: true},
		},
	}
	r := queueworker.AlertRule{Type: queueworker.AlertEstimatedWait, MaxWait: "5m"}
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	if active, msg, ok := checkRule(r, q); !ok || !active {
		t.Fatalf("20m estimated on free: active=%v ok=%v (%s)", active, ok, msg)
	}
	r.SubQueues = []string{"paid"}
	if active, _, _ := checkRule(r, q); active {
		t.Fatal("limited to paid (30s): must not fire")
	}
	q.BySub = map[string]health.SubQueueLoad{"free": {Pending: 500}}
	r.SubQueues = nil
	if active, _, _ := checkRule(r, q); active {
		t.Fatal("no estimate: must not fire")
	}
	// Nothing pending: busy workers make the estimate long, but no job is waiting.
	q.Pending = 0
	q.BySub = map[string]health.SubQueueLoad{"free": {EstimatedWait: 20 * time.Minute, HasEstimate: true}}
	if active, _, _ := checkRule(r, q); active {
		t.Fatal("empty queue: must not fire")
	}
	if err := (queueworker.AlertRule{Type: queueworker.AlertEstimatedWait}).Validate(); err == nil {
		t.Fatal("max_wait is required")
	}
}
