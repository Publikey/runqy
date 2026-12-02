package autoscale

import (
	"context"
	"strconv"
	"time"

	queueworker "github.com/Publikey/runqy/queues"
)

// How long instances take to go from "rented" to "a worker is ready" is remembered per
// parent queue (seconds, newest first). The wait estimate of a queue without workers uses
// it: the task will wait about as long as the machine the autoscaler is bringing up.
const (
	bootTimesKeyPrefix = "runqy:autoscale:boot:"   // + parent queue (list)
	bootSeenKeyPrefix  = "runqy:autoscale:booted:" // + instance id (dedupe marker)
	bootSamples        = 20
	bootTimesTTL       = 90 * 24 * time.Hour
	// minBootRemaining is what is still expected of an instance that is taking longer
	// than usual to boot.
	minBootRemaining = 15 * time.Second
)

// recordBootTimes stores, once per instance, how long it took to get a ready worker.
func (a *Autoscaler) recordBootTimes(ctx context.Context, parent string, views []instanceView, bootTimeout time.Duration, now time.Time) {
	if a.rdb == nil {
		return
	}
	for _, iv := range views {
		if iv.booting || iv.inst.WorkerID == "" || iv.inst.CreatedAt.IsZero() {
			continue
		}
		took := now.Sub(iv.inst.CreatedAt)
		// An instance first seen long after it booted (server upgrade) says nothing.
		if took <= 0 || took > 2*bootTimeout {
			continue
		}
		first, err := a.rdb.SetNX(ctx, bootSeenKeyPrefix+iv.inst.InstanceID, "1", bootTimesTTL).Result()
		if err != nil || !first {
			continue
		}
		key := bootTimesKeyPrefix + parent
		pipe := a.rdb.Pipeline()
		pipe.LPush(ctx, key, int64(took.Seconds()))
		pipe.LTrim(ctx, key, 0, bootSamples-1)
		pipe.Expire(ctx, key, bootTimesTTL)
		_, _ = pipe.Exec(ctx)
	}
}

// typicalBootTime is the mean recorded boot time of the queue's instances.
func (a *Autoscaler) typicalBootTime(ctx context.Context, parent string) (time.Duration, bool) {
	raw, err := a.rdb.LRange(ctx, bootTimesKeyPrefix+parent, 0, -1).Result()
	if err != nil || len(raw) == 0 {
		return 0, false
	}
	var sum int64
	n := 0
	for _, s := range raw {
		if v, err := strconv.ParseInt(s, 10, 64); err == nil && v > 0 {
			sum += v
			n++
		}
	}
	if n == 0 {
		return 0, false
	}
	return time.Duration(sum/int64(n)) * time.Second, true
}

// ExpectedWorker tells whether the autoscaler is expected to bring a worker to a parent
// queue that has none, and in how long. It is false unless the queue autoscales on its
// pending tasks, provisioning is not paused after failures, and instances of the queue
// have booted before (their boot time is the estimate).
//
// It reads the stores only, so it is safe to call from request handlers.
func (a *Autoscaler) ExpectedWorker(ctx context.Context, parent string, now time.Time) (time.Duration, bool) {
	if a == nil || a.rdb == nil {
		return 0, false
	}
	q, err := a.queues.GetQueue(ctx, parent)
	if err != nil || q == nil || q.Deployment == nil {
		return 0, false
	}
	return a.expectedWorker(ctx, parent, q.Deployment.Autoscale, now)
}

func (a *Autoscaler) expectedWorker(ctx context.Context, parent string, asc *queueworker.AutoscaleConfig, now time.Time) (time.Duration, bool) {
	if asc == nil || !asc.Enabled || asc.MaxWorkers <= 0 || !scalesOnPending(asc) {
		return 0, false
	}
	if a.backoffs != nil {
		if all, err := a.backoffs.LoadAll(ctx); err == nil {
			for _, kind := range []string{backoffProvision, backoffBoot, backoffHost} {
				if b, ok := all[backoffField(kind, parent)]; ok && (b.Suspended || now.Before(b.Until)) {
					return 0, false
				}
			}
		}
	}
	typical, ok := a.typicalBootTime(ctx, parent)
	if !ok {
		return 0, false
	}

	// A machine already on its way is that much closer.
	remaining := typical + asc.PollIntervalOrDefault()
	if managed, err := a.instances.ListByQueue(ctx, parent); err == nil {
		for _, inst := range managed {
			if !inst.IsLive() || inst.CreatedAt.IsZero() {
				continue
			}
			if left := typical - now.Sub(inst.CreatedAt); left < remaining {
				remaining = left
			}
		}
	}
	if remaining < minBootRemaining {
		remaining = minBootRemaining
	}
	return remaining, true
}

// scalesOnPending reports whether a scale-up trigger reacts to pending tasks.
func scalesOnPending(asc *queueworker.AutoscaleConfig) bool {
	for _, t := range asc.ScaleUp {
		switch t.Trigger {
		case queueworker.TriggerNoWorkers, queueworker.TriggerQueueDepth, queueworker.TriggerLatency, queueworker.TriggerEstimatedWait:
			return true
		}
	}
	return false
}
