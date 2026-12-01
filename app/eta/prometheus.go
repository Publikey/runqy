package eta

import (
	"context"
	"log"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// metricsTimeout bounds one scrape's read of the queue timings.
const metricsTimeout = 10 * time.Second

var (
	queueWaitDesc = prometheus.NewDesc(
		"runqy_queue_wait_seconds",
		"Time recent tasks of the queue waited before a worker picked them (stat: mean, p50, p95).",
		[]string{"queue", "stat"}, nil,
	)
	queueRunDesc = prometheus.NewDesc(
		"runqy_queue_run_seconds",
		"Run time of the queue's recent successful tasks (stat: mean, p50, p95).",
		[]string{"queue", "stat"}, nil,
	)
	queueEstimatedWaitDesc = prometheus.NewDesc(
		"runqy_queue_estimated_wait_seconds",
		"Estimated wait of a task enqueued now. No sample when it cannot be estimated (no worker, paused, no run time recorded yet).",
		[]string{"queue"}, nil,
	)
	queueArrivalsDesc = prometheus.NewDesc(
		"runqy_queue_arrivals_per_minute",
		"Tasks enqueued per minute, over the last minutes.",
		[]string{"queue"}, nil,
	)
	queueEstimateErrorDesc = prometheus.NewDesc(
		"runqy_queue_wait_estimate_error_seconds",
		"How far the waits estimated at enqueue were from the actual waits (stat: mean = estimated - actual, mean_abs, median_abs).",
		[]string{"queue", "stat"}, nil,
	)
)

// MetricsCollector exports the timings of every queue (QueueTimings) to Prometheus.
type MetricsCollector struct {
	est    *Estimator
	queues func() ([]string, error) // full queue names, e.g. inference.high
}

// NewMetricsCollector creates the collector. queues lists the full queue names
// (asynq.Inspector.Queues).
func NewMetricsCollector(est *Estimator, queues func() ([]string, error)) *MetricsCollector {
	return &MetricsCollector{est: est, queues: queues}
}

func (c *MetricsCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- queueWaitDesc
	ch <- queueRunDesc
	ch <- queueEstimatedWaitDesc
	ch <- queueArrivalsDesc
	ch <- queueEstimateErrorDesc
}

func (c *MetricsCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), metricsTimeout)
	defer cancel()
	queues, err := c.queues()
	if err != nil {
		log.Printf("[METRICS] cannot list queues: %v", err)
		return
	}
	all, err := c.est.QueueTimings(ctx, queues)
	if err != nil {
		log.Printf("[METRICS] cannot read queue timings: %v", err)
		return
	}
	gauge := func(desc *prometheus.Desc, v float64, labels ...string) {
		ch <- prometheus.MustNewConstMetric(desc, prometheus.GaugeValue, v, labels...)
	}
	for _, qt := range all {
		if d := qt.Wait; d != nil {
			gauge(queueWaitDesc, d.MeanSeconds, qt.Queue, "mean")
			gauge(queueWaitDesc, d.P50Seconds, qt.Queue, "p50")
			gauge(queueWaitDesc, d.P95Seconds, qt.Queue, "p95")
		}
		if d := qt.Run; d != nil {
			gauge(queueRunDesc, d.MeanSeconds, qt.Queue, "mean")
			gauge(queueRunDesc, d.P50Seconds, qt.Queue, "p50")
			gauge(queueRunDesc, d.P95Seconds, qt.Queue, "p95")
		}
		if qt.EstimatedWaitSeconds != nil {
			gauge(queueEstimatedWaitDesc, *qt.EstimatedWaitSeconds, qt.Queue)
		}
		gauge(queueArrivalsDesc, qt.ArrivalsPerMinute, qt.Queue)
		if a := qt.EstimateAccuracy; a != nil {
			gauge(queueEstimateErrorDesc, a.MeanErrorSeconds, qt.Queue, "mean")
			gauge(queueEstimateErrorDesc, a.MeanAbsErrorSeconds, qt.Queue, "mean_abs")
			gauge(queueEstimateErrorDesc, a.MedianAbsErrorSeconds, qt.Queue, "median_abs")
		}
	}
}
