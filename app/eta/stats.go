package eta

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// Dist summarises recent samples of a duration, in seconds.
type Dist struct {
	Samples     int     `json:"samples"`
	MeanSeconds float64 `json:"mean_seconds"`
	P50Seconds  float64 `json:"p50_seconds"`
	P95Seconds  float64 `json:"p95_seconds"`
}

// Accuracy compares the waits estimated at enqueue with the waits that followed.
type Accuracy struct {
	Samples int `json:"samples"`
	// MeanErrorSeconds is the mean of (estimated - actual): negative when the estimates
	// are too optimistic.
	MeanErrorSeconds float64 `json:"mean_error_seconds"`
	// MeanAbsErrorSeconds and MedianAbsErrorSeconds say how far off an estimate usually is.
	MeanAbsErrorSeconds   float64 `json:"mean_abs_error_seconds"`
	MedianAbsErrorSeconds float64 `json:"median_abs_error_seconds"`
}

// QueueTimings is what one sub-queue's recent tasks went through, and what a task
// enqueued now should expect.
type QueueTimings struct {
	Queue string `json:"queue"`
	// Wait is the time tasks spent pending before a worker picked them; Run their run
	// time (successful tasks). Absent until workers have recorded some.
	Wait *Dist `json:"wait,omitempty"`
	Run  *Dist `json:"run,omitempty"`
	// EstimateAccuracy is absent until tasks whose wait was estimated have started.
	EstimateAccuracy *Accuracy `json:"estimate_accuracy,omitempty"`
	// ArrivalsPerMinute is the rate at which tasks were enqueued over the last minutes.
	ArrivalsPerMinute float64 `json:"arrivals_per_minute"`
	// EstimatedWaitSeconds is the estimated wait of a task enqueued now (null when it
	// cannot be estimated, see EstimatedWaitReason), with its bracket.
	EstimatedWaitSeconds     *float64 `json:"estimated_wait_seconds"`
	EstimatedWaitLowSeconds  *float64 `json:"estimated_wait_low_seconds"`
	EstimatedWaitHighSeconds *float64 `json:"estimated_wait_high_seconds"`
	EstimatedWaitReason      string   `json:"estimated_wait_reason,omitempty"`
	Assumption               string   `json:"assumption,omitempty"`
}

// QueueTimings reports the timings of the given sub-queues (full names), in order.
func (e *Estimator) QueueTimings(ctx context.Context, queues []string) ([]QueueTimings, error) {
	minutes := arrivalMinutes(e.clock.Now())
	type cmds struct {
		waits, runs *redis.StringSliceCmd
		arrivals    []*redis.StringCmd
	}
	pipe := e.rdb.Pipeline()
	all := make([]cmds, len(queues))
	for i, q := range queues {
		all[i] = cmds{waits: pipe.LRange(ctx, waitsKey(q), 0, -1), runs: pipe.LRange(ctx, durationsKey(q), 0, -1)}
		for _, m := range minutes {
			all[i].arrivals = append(all[i].arrivals, pipe.Get(ctx, arrivalsKey(q, m)))
		}
	}
	if _, err := pipe.Exec(ctx); err != nil && err != redis.Nil {
		return nil, err
	}

	out := make([]QueueTimings, len(queues))
	for i, q := range queues {
		qt := QueueTimings{Queue: q}
		qt.Wait = distOf(parseMillis(all[i].waits.Val()))
		qt.Run = distOf(parseMillis(all[i].runs.Val()))
		qt.EstimateAccuracy = accuracyOf(all[i].waits.Val())
		var arrived int64
		for _, a := range all[i].arrivals {
			if n, err := a.Int64(); err == nil {
				arrived += n
			}
		}
		qt.ArrivalsPerMinute = float64(arrived) / float64(len(minutes))
		if pos, err := e.EstimateNew(ctx, q, true); err == nil && pos != nil {
			qt.EstimatedWaitSeconds = pos.EstimatedWaitSeconds
			qt.EstimatedWaitLowSeconds = pos.EstimatedWaitLowSeconds
			qt.EstimatedWaitHighSeconds = pos.EstimatedWaitHighSeconds
			qt.EstimatedWaitReason = pos.Reason
			qt.Assumption = pos.Assumption
		}
		out[i] = qt
	}
	return out, nil
}

func distOf(samples []time.Duration) *Dist {
	if len(samples) == 0 {
		return nil
	}
	sorted := append([]time.Duration(nil), samples...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	var sum time.Duration
	for _, d := range sorted {
		sum += d
	}
	return &Dist{
		Samples:     len(sorted),
		MeanSeconds: (sum / time.Duration(len(sorted))).Seconds(),
		P50Seconds:  percentile(sorted, 0.50).Seconds(),
		P95Seconds:  percentile(sorted, 0.95).Seconds(),
	}
}

// accuracyOf reads the wait samples that carry an estimate ("<waited ms>:<estimated ms>").
func accuracyOf(raw []string) *Accuracy {
	var errs []float64
	for _, s := range raw {
		actual, estimated, ok := strings.Cut(s, ":")
		if !ok {
			continue
		}
		a, err1 := strconv.ParseInt(actual, 10, 64)
		est, err2 := strconv.ParseInt(estimated, 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		errs = append(errs, float64(est-a)/1000)
	}
	if len(errs) == 0 {
		return nil
	}
	acc := &Accuracy{Samples: len(errs)}
	abs := make([]float64, len(errs))
	for i, e := range errs {
		acc.MeanErrorSeconds += e
		if e < 0 {
			e = -e
		}
		abs[i] = e
		acc.MeanAbsErrorSeconds += e
	}
	acc.MeanErrorSeconds /= float64(len(errs))
	acc.MeanAbsErrorSeconds /= float64(len(errs))
	sort.Float64s(abs)
	acc.MedianAbsErrorSeconds = abs[(len(abs)-1)/2]
	return acc
}
