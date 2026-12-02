package timings

import (
	"strconv"
	"testing"
	"time"
)

var now = time.UnixMilli(1_800_000_000_000)

func ms(ago time.Duration) string { return strconv.FormatInt(now.Add(-ago).UnixMilli(), 10) }

func eq(t *testing.T, name string, got *float64, want float64) {
	t.Helper()
	if got == nil || *got != want {
		t.Fatalf("%s = %v, want %v", name, got, want)
	}
}

func TestPending(t *testing.T) {
	got := Compute(map[string]string{
		EnqueuedAtField: ms(12 * time.Second),
		"pending_since": strconv.FormatInt(now.Add(-12*time.Second).UnixNano(), 10),
	}, StatePending, now)
	eq(t, "pending", got.PendingSeconds, 12)
	eq(t, "total", got.TotalSeconds, 12)
	if got.RunSeconds != nil || got.StartedAt != nil || got.FinishedAt != nil {
		t.Fatalf("a pending task has not run: %+v", got)
	}
}

func TestActive(t *testing.T) {
	got := Compute(map[string]string{
		EnqueuedAtField: ms(50 * time.Second), "first_started_at_ms": ms(20 * time.Second),
		"started_at_ms": ms(20 * time.Second), "pending_ms": "30000",
	}, StateActive, now)
	eq(t, "pending", got.PendingSeconds, 30)
	eq(t, "run", got.RunSeconds, 20)
	eq(t, "total", got.TotalSeconds, 50)
}

func TestCompletedAfterARetry(t *testing.T) {
	got := Compute(map[string]string{
		EnqueuedAtField: ms(100 * time.Second), "first_started_at_ms": ms(90 * time.Second),
		"started_at_ms": ms(30 * time.Second), "finished_at_ms": ms(10 * time.Second),
		"pending_ms": "15000", "run_ms": "45000", "last_run_ms": "20000",
	}, StateCompleted, now)
	eq(t, "pending", got.PendingSeconds, 15)
	eq(t, "run", got.RunSeconds, 45)
	eq(t, "last run", got.LastRunSeconds, 20)
	eq(t, "total", got.TotalSeconds, 90) // enqueued -> finished, not -> now
	if !got.FinishedAt.Equal(now.Add(-10 * time.Second)) {
		t.Fatalf("finished at %v", got.FinishedAt)
	}
}

func TestFinishedWithoutEnd(t *testing.T) {
	// Recovered by another worker: no end recorded, so no total rather than a growing one.
	got := Compute(map[string]string{EnqueuedAtField: ms(time.Hour), "pending_ms": "1000"}, StateArchived, now)
	if got.TotalSeconds != nil {
		t.Fatalf("total = %v, want none", *got.TotalSeconds)
	}
}

func TestRunAgainDropsThePreviousEnd(t *testing.T) {
	got := Compute(map[string]string{
		EnqueuedAtField: ms(time.Minute), "finished_at_ms": ms(30 * time.Second),
		"pending_since": strconv.FormatInt(now.Add(-5*time.Second).UnixNano(), 10), "pending_ms": "2000",
	}, StatePending, now)
	if got.FinishedAt != nil {
		t.Fatalf("finished at %v on a pending task", got.FinishedAt)
	}
	eq(t, "pending", got.PendingSeconds, 7)
	eq(t, "total", got.TotalSeconds, 60)
}

func TestNothingRecorded(t *testing.T) {
	if got := Compute(map[string]string{}, StateCompleted, now); got != nil {
		t.Fatalf("got %+v, want nil", got)
	}
}

func TestAttemptsWorkerAndEstimate(t *testing.T) {
	got := Compute(map[string]string{
		EnqueuedAtField: ms(time.Minute), "estimated_wait_ms": "8000", "worker": "host:7", "attempts_n": "2",
		"attempts": `[{"started_at_ms":` + ms(50*time.Second) + `,"run_ms":4000,"worker":"host:3","outcome":"retry","error":"boom"},` +
			`{"started_at_ms":` + ms(20*time.Second) + `,"run_ms":6500,"worker":"host:7","outcome":"completed"}]`,
	}, StateCompleted, now)
	eq(t, "estimated wait", got.EstimatedWaitSeconds, 8)
	if got.Worker != "host:7" || got.AttemptsCount != 2 || len(got.Attempts) != 2 {
		t.Fatalf("got %+v", got)
	}
	a := got.Attempts[0]
	if a.Outcome != "retry" || a.Error != "boom" || a.Worker != "host:3" || a.RunSeconds != 4 || !a.StartedAt.Equal(now.Add(-50*time.Second)) {
		t.Fatalf("first attempt %+v", a)
	}
	if got.Attempts[1].RunSeconds != 6.5 {
		t.Fatalf("second attempt %+v", got.Attempts[1])
	}
}
