// Package health computes a point-in-time view of every queue and worker: pending and
// active jobs, latency (age of the oldest pending job), live and unhealthy workers.
// It is the shared input of the alert evaluator and the autoscaler.
package health

import (
	"context"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Publikey/runqy/control"
	queueworker "github.com/Publikey/runqy/queues"
	"github.com/Publikey/runqy/third_party/asynq"
	"github.com/redis/go-redis/v9"
)

// StaleAfter is how old a worker heartbeat may be before the worker counts as gone.
// It matches the worker hash TTL and the dashboard's staleness rule.
const StaleAfter = 30 * time.Second

// Worker is one worker heartbeat (Redis hash asynq:workers:<id>).
type Worker struct {
	ID         string
	Queues     string // raw "queues" field, see queueworker.ParseWorkerQueues
	InstanceID string // autoscaler correlation id, empty for manual workers
	Status     string // "bootstrapping" | "running" | ...
	Healthy    bool
	Protected  bool
	LastBeat   int64 // unix seconds
	// Concurrency is how many tasks the worker runs at once; 0 when not reported.
	Concurrency int
	Active      int   // in-flight tasks; -1 when the worker does not report it (older workers)
	LastTaskAt  int64 // unix seconds of last task start/finish; 0 if none or not reported
	// ByQueue is the same activity per full sub-queue name ("activity" field); nil when
	// the worker does not report it (older workers).
	ByQueue map[string]QueueActivity
	Control control.WorkerFields
}

// QueueActivity is a worker's activity on one sub-queue.
type QueueActivity struct {
	Active     int   `json:"active"`       // in-flight tasks of this sub-queue
	LastTaskAt int64 `json:"last_task_at"` // unix seconds of its last task start/finish; 0 if none
}

// Fresh reports whether the worker heartbeated within StaleAfter of now.
func (w Worker) Fresh(now time.Time) bool {
	return now.Unix()-w.LastBeat <= int64(StaleAfter/time.Second)
}

// ParseWorker decodes a worker hash.
func ParseWorker(id string, data map[string]string) Worker {
	w := Worker{
		ID:         id,
		Queues:     data["queues"],
		InstanceID: data["instance_id"],
		Status:     data["status"],
		Healthy:    data["healthy"] != "0" && !strings.EqualFold(data["healthy"], "false"),
		Protected:  strings.EqualFold(data["protected"], "true"),
		Active:     -1,
	}
	if lb, err := strconv.ParseInt(data["last_beat"], 10, 64); err == nil {
		w.LastBeat = lb
	}
	if n, err := strconv.Atoi(data["concurrency"]); err == nil {
		w.Concurrency = n
	}
	if n, err := strconv.Atoi(data["active"]); err == nil {
		w.Active = n
	}
	if t, err := strconv.ParseInt(data["last_task_at"], 10, 64); err == nil {
		w.LastTaskAt = t
	}
	if raw := data["activity"]; raw != "" {
		var byQueue map[string]QueueActivity
		if err := json.Unmarshal([]byte(raw), &byQueue); err == nil && byQueue != nil {
			w.ByQueue = byQueue
		}
	}
	w.Control = control.ParseWorkerFields(data)
	return w
}

// ReadWorkers reads every worker heartbeat from Redis. Unlike a best-effort scan, it
// returns an error when the scan fails, so callers never mistake an outage for "no workers".
func ReadWorkers(ctx context.Context, rdb *redis.Client) ([]Worker, error) {
	iter := rdb.Scan(ctx, 0, "asynq:workers:*", 100).Iterator()
	var keys []string
	for iter.Next(ctx) {
		k := iter.Val()
		// Worker ids are "host:pid", so filter on the known sub-key suffix rather than
		// on the number of colons; any other non-hash key is skipped below (WRONGTYPE).
		if !strings.HasSuffix(k, ":logs") {
			keys = append(keys, k)
		}
	}
	if err := iter.Err(); err != nil {
		return nil, err
	}
	out := make([]Worker, 0, len(keys))
	for _, key := range keys {
		data, err := rdb.HGetAll(ctx, key).Result()
		if err != nil {
			if strings.Contains(err.Error(), "WRONGTYPE") {
				continue
			}
			return nil, err
		}
		if len(data) == 0 {
			continue // expired between SCAN and HGETALL
		}
		out = append(out, ParseWorker(strings.TrimPrefix(key, "asynq:workers:"), data))
	}
	return out, nil
}

// QueueHealth is the state of one parent queue, aggregated over its sub-queues.
type QueueHealth struct {
	Name             string                        `json:"name"`
	SubQueues        []string                      `json:"sub_queues"` // full names, e.g. inference.high
	Pending          int                           `json:"pending"`
	Active           int                           `json:"active"`
	Latency          time.Duration                 `json:"latency"` // oldest pending job across sub-queues
	BySub            map[string]SubQueueLoad       `json:"-"`       // per sub-queue load, by short name
	Paused           bool                          `json:"paused"`  // every sub-queue is paused
	Workers          int                           `json:"workers"` // live workers serving the queue
	UnhealthyWorkers []string                      `json:"unhealthy_workers,omitempty"`
	Deployment       *queueworker.DeploymentConfig `json:"-"`
}

// SubQueueLoad is the pending load of one sub-queue.
type SubQueueLoad struct {
	Pending int
	Latency time.Duration
	// EstimatedWait is the estimated wait of a task enqueued now; HasEstimate is false
	// when it cannot be estimated (no worker, paused, no run time recorded yet) or when
	// the collector has no estimator.
	EstimatedWait time.Duration
	HasEstimate   bool
}

// EstimatedWait returns the longest estimated wait among the whole queue's sub-queues, or
// only the listed ones (short names). ok is false when none could be estimated.
func (q QueueHealth) EstimatedWait(subQueues []string) (wait time.Duration, ok bool) {
	consider := func(l SubQueueLoad) {
		if l.HasEstimate {
			ok = true
			if l.EstimatedWait > wait {
				wait = l.EstimatedWait
			}
		}
	}
	if len(subQueues) == 0 {
		for _, l := range q.BySub {
			consider(l)
		}
		return wait, ok
	}
	for _, name := range subQueues {
		consider(q.BySub[name])
	}
	return wait, ok
}

// WaitEstimator estimates how long a task enqueued now in a sub-queue (full name) would
// wait; ok is false when it cannot tell.
type WaitEstimator func(ctx context.Context, queue string) (wait time.Duration, ok bool)

// Load returns the pending count and oldest-pending age a rule looks at: the whole queue,
// or only the listed sub-queues (short names). An unknown sub-queue counts as empty.
func (q QueueHealth) Load(subQueues []string) (pending int, latency time.Duration) {
	if len(subQueues) == 0 {
		return q.Pending, q.Latency
	}
	for _, name := range subQueues {
		l := q.BySub[name]
		pending += l.Pending
		if l.Latency > latency {
			latency = l.Latency
		}
	}
	return pending, latency
}

// QueueSource lists the configured queues.
type QueueSource interface {
	ListAllQueuesWithSubQueues(ctx context.Context) ([]queueworker.QueueWithSubQueues, error)
}

// QueueInspector returns live statistics for one full queue name.
type QueueInspector interface {
	GetQueueInfo(queue string) (*asynq.QueueInfo, error)
}

// Collector builds QueueHealth snapshots.
type Collector struct {
	queues    QueueSource
	inspector QueueInspector
	workers   func(ctx context.Context) ([]Worker, error)
	estimate  WaitEstimator // optional
}

// SetWaitEstimator makes Collect fill the estimated wait of each sub-queue.
func (c *Collector) SetWaitEstimator(e WaitEstimator) { c.estimate = e }

// NewCollector creates a Collector reading workers from rdb.
func NewCollector(queues QueueSource, inspector QueueInspector, rdb *redis.Client) *Collector {
	return &Collector{
		queues:    queues,
		inspector: inspector,
		workers:   func(ctx context.Context) ([]Worker, error) { return ReadWorkers(ctx, rdb) },
	}
}

// Collect returns the health of every enabled parent queue, sorted by name.
func (c *Collector) Collect(ctx context.Context, now time.Time) ([]QueueHealth, error) {
	queues, err := c.queues.ListAllQueuesWithSubQueues(ctx)
	if err != nil {
		return nil, err
	}
	workers, err := c.workers(ctx)
	if err != nil {
		return nil, err
	}

	out := make([]QueueHealth, 0, len(queues))
	for _, q := range queues {
		if !q.Enabled {
			continue
		}
		qh := QueueHealth{Name: q.Name, Deployment: q.Deployment}
		subs := q.SubQueues
		if len(subs) == 0 {
			qh.SubQueues = []string{queueworker.NormalizeQueueName(q.Name)}
		}
		for _, sq := range subs {
			if sq.Enabled {
				qh.SubQueues = append(qh.SubQueues, queueworker.BuildFullQueueName(q.Name, sq.Name))
			}
		}

		pausedAll := len(qh.SubQueues) > 0
		for _, full := range qh.SubQueues {
			info, err := c.inspector.GetQueueInfo(full)
			if err != nil {
				pausedAll = false // queue not created in Redis yet: nothing pending
				continue
			}
			short := full[strings.LastIndex(full, ".")+1:]
			if qh.BySub == nil {
				qh.BySub = map[string]SubQueueLoad{}
			}
			load := SubQueueLoad{Pending: info.Pending, Latency: info.Latency}
			if c.estimate != nil && !info.Paused {
				load.EstimatedWait, load.HasEstimate = c.estimate(ctx, full)
			}
			qh.BySub[short] = load
			qh.Pending += info.Pending
			qh.Active += info.Active
			if info.Latency > qh.Latency {
				qh.Latency = info.Latency
			}
			if !info.Paused {
				pausedAll = false
			}
		}
		qh.Paused = pausedAll

		for _, w := range workers {
			if !w.Fresh(now) || !queueworker.WorkerServesParent(w.Queues, q.Name) {
				continue
			}
			qh.Workers++
			if !w.Healthy {
				qh.UnhealthyWorkers = append(qh.UnhealthyWorkers, w.ID)
			}
		}
		sort.Strings(qh.UnhealthyWorkers)
		out = append(out, qh)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
