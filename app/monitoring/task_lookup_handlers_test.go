package monitoring

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gorilla/mux"
	"github.com/redis/go-redis/v9"

	"github.com/Publikey/runqy/eta"
	"github.com/Publikey/runqy/third_party/asynq"
)

type lookupEnv struct {
	rdb       *redis.Client
	client    *asynq.Client
	inspector *asynq.Inspector
	router    *mux.Router
}

func newLookupEnv(t *testing.T) *lookupEnv {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { rdb.Close() })
	inspector := asynq.NewInspectorFromRedisClient(rdb)
	router := mux.NewRouter()
	router.HandleFunc("/api/tasks", newListAllTasksHandlerFunc(rdb, inspector, DefaultPayloadFormatter, DefaultResultFormatter)).Methods("GET")
	router.HandleFunc("/api/tasks/{task_id}", newGetTaskByIDHandlerFunc(rdb, inspector, eta.New(rdb, nil), DefaultPayloadFormatter, DefaultResultFormatter)).Methods("GET")
	router.HandleFunc("/api/queue_timings", newQueueTimingsHandlerFunc(inspector, eta.New(rdb, nil))).Methods("GET")
	router.HandleFunc("/api/queues/{qname}/pending_tasks", newListPendingTasksHandlerFunc(rdb, inspector, DefaultPayloadFormatter)).Methods("GET")
	router.HandleFunc("/api/queues/{qname}/active_tasks", newListActiveTasksHandlerFunc(rdb, inspector, DefaultPayloadFormatter)).Methods("GET")
	return &lookupEnv{rdb: rdb, client: asynq.NewClientFromRedisClient(rdb), inspector: inspector, router: router}
}

func (e *lookupEnv) enqueue(t *testing.T, queue, id string, opts ...asynq.Option) {
	t.Helper()
	opts = append([]asynq.Option{asynq.Queue(queue), asynq.TaskID(id)}, opts...)
	if _, err := e.client.Enqueue(asynq.NewTask("task", []byte(`{"n":1}`)), opts...); err != nil {
		t.Fatalf("enqueue %s/%s: %v", queue, id, err)
	}
}

func (e *lookupEnv) get(t *testing.T, url string, out any) int {
	t.Helper()
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, httptest.NewRequest("GET", url, nil))
	if out != nil && rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatalf("decode %s: %v (%s)", url, err, rec.Body.String())
		}
	}
	return rec.Code
}

func TestGetTaskByIDViaReverseLookup(t *testing.T) {
	e := newLookupEnv(t)
	e.enqueue(t, "video.high", "t-1")
	// Written by the server's client at enqueue.
	e.rdb.HSet(context.Background(), "asynq:t:t-1", "queue", "video.high")
	e.rdb.HSet(context.Background(), "asynq:{video.high}:t:t-1", "active_timeout", "30")

	var got map[string]any
	if code := e.get(t, "/api/tasks/t-1", &got); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	if got["queue"] != "video.high" || got["state"] != "pending" || got["id"] != "t-1" {
		t.Fatalf("unexpected task: %v", got)
	}
	if got["payload"] != `{"n":1}` {
		t.Fatalf("payload %v", got["payload"])
	}
	limits, _ := got["limits"].(map[string]any)
	if limits["active_timeout"] != float64(30) {
		t.Fatalf("limits %v", got["limits"])
	}
	if _, ok := got["worker"]; ok {
		t.Fatalf("pending task must not have a worker: %v", got["worker"])
	}
}

func TestGetTaskByIDViaQueueScan(t *testing.T) {
	e := newLookupEnv(t)
	e.enqueue(t, "a.default", "other")
	e.enqueue(t, "b.default", "t-2", asynq.ProcessIn(time.Hour))
	// Stale reverse lookup pointing at the wrong queue: the scan must still find it.
	e.rdb.HSet(context.Background(), "asynq:t:t-2", "queue", "a.default")

	var got map[string]any
	if code := e.get(t, "/api/tasks/t-2", &got); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	if got["queue"] != "b.default" || got["state"] != "scheduled" {
		t.Fatalf("unexpected task: %v", got)
	}
}

func TestGetTaskByIDUnknown(t *testing.T) {
	e := newLookupEnv(t)
	e.enqueue(t, "a.default", "exists")
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, httptest.NewRequest("GET", "/api/tasks/nope", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404", rec.Code)
	}
	var body errorsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.Errors) != 1 || body.Errors[0] != "task not found" {
		t.Fatalf("body %s", rec.Body.String())
	}
}

func TestListAllTasksMergeSortPaginate(t *testing.T) {
	e := newLookupEnv(t)
	// Scheduled tasks interleaved across two queues: soonest first after the merge.
	e.enqueue(t, "a.default", "a1", asynq.ProcessIn(1*time.Hour))
	e.enqueue(t, "b.default", "b1", asynq.ProcessIn(2*time.Hour))
	e.enqueue(t, "a.default", "a2", asynq.ProcessIn(3*time.Hour))
	e.enqueue(t, "b.default", "b2", asynq.ProcessIn(4*time.Hour))
	e.enqueue(t, "a.default", "a3", asynq.ProcessIn(5*time.Hour))
	e.enqueue(t, "a.default", "p1") // pending: not in the scheduled list

	type resp struct {
		Tasks []struct {
			ID    string `json:"id"`
			Queue string `json:"queue"`
			State string `json:"state"`
		} `json:"tasks"`
		Total int `json:"total"`
		Page  int `json:"page"`
		Size  int `json:"size"`
	}
	ids := func(r resp) []string {
		out := []string{}
		for _, t := range r.Tasks {
			out = append(out, t.ID)
		}
		return out
	}
	check := func(url string, wantIDs []string, wantTotal int) resp {
		t.Helper()
		var r resp
		if code := e.get(t, url, &r); code != http.StatusOK {
			t.Fatalf("%s: status %d", url, code)
		}
		got := ids(r)
		if len(got) != len(wantIDs) {
			t.Fatalf("%s: ids %v, want %v", url, got, wantIDs)
		}
		for i := range got {
			if got[i] != wantIDs[i] {
				t.Fatalf("%s: ids %v, want %v", url, got, wantIDs)
			}
		}
		if r.Total != wantTotal {
			t.Fatalf("%s: total %d, want %d", url, r.Total, wantTotal)
		}
		return r
	}

	r := check("/api/tasks?state=scheduled&page=1&size=2", []string{"a1", "b1"}, 5)
	if r.Page != 1 || r.Size != 2 || r.Tasks[1].Queue != "b.default" || r.Tasks[0].State != "scheduled" {
		t.Fatalf("unexpected page: %+v", r)
	}
	check("/api/tasks?state=scheduled&page=2&size=2", []string{"a2", "b2"}, 5)
	check("/api/tasks?state=scheduled&page=3&size=2", []string{"a3"}, 5)
	check("/api/tasks?state=scheduled&page=4&size=2", []string{}, 5)
	check("/api/tasks?state=scheduled&queue=b.default", []string{"b1", "b2"}, 2)
	check("/api/tasks?state=pending", []string{"p1"}, 1)
	check("/api/tasks?state=active", []string{}, 0)

	if code := e.get(t, "/api/tasks?state=bogus", nil); code != http.StatusBadRequest {
		t.Fatalf("invalid state: status %d", code)
	}
}

func TestListAllTasksPendingSortedByPendingSince(t *testing.T) {
	e := newLookupEnv(t)
	e.enqueue(t, "a.default", "newer")
	e.enqueue(t, "b.default", "older")
	ctx := context.Background()
	now := time.Now()
	e.rdb.HSet(ctx, "asynq:{a.default}:t:newer", "pending_since", now.UnixNano())
	e.rdb.HSet(ctx, "asynq:{b.default}:t:older", "pending_since", now.Add(-time.Minute).UnixNano())

	var r struct {
		Tasks []struct {
			ID           string `json:"id"`
			PendingSince string `json:"pending_since"`
		} `json:"tasks"`
	}
	if code := e.get(t, "/api/tasks?state=pending", &r); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	if len(r.Tasks) != 2 || r.Tasks[0].ID != "older" || r.Tasks[1].ID != "newer" || r.Tasks[0].PendingSince == "" {
		t.Fatalf("unexpected order: %+v", r.Tasks)
	}
}

// A pending task carries its queue position; other states do not.
func TestGetTaskByIDQueuePosition(t *testing.T) {
	e := newLookupEnv(t)
	e.enqueue(t, "video.high", "t-1")
	e.enqueue(t, "video.high", "t-2")
	e.enqueue(t, "video.high", "t-later", asynq.ProcessIn(time.Hour))

	var got map[string]any
	if code := e.get(t, "/api/tasks/t-2", &got); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	pos, _ := got["queue_position"].(map[string]any)
	if pos["position"] != float64(2) || pos["queue_pending"] != float64(2) || pos["reason"] != "no_workers" {
		t.Fatalf("queue_position %v", got["queue_position"])
	}

	got = nil
	if code := e.get(t, "/api/tasks/t-later", &got); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	if _, ok := got["queue_position"]; ok {
		t.Fatalf("scheduled task must not have a queue position: %v", got["queue_position"])
	}
}

// Timings recorded on the task hash are returned on the task and in the lists.
func TestTaskTimings(t *testing.T) {
	e := newLookupEnv(t)
	ctx := context.Background()
	e.enqueue(t, "video.high", "t-1")
	now := time.Now()
	e.rdb.HSet(ctx, "asynq:{video.high}:t:t-1",
		"enqueued_at_ms", now.Add(-40*time.Second).UnixMilli(), "pending_ms", 5000)

	var got map[string]any
	if code := e.get(t, "/api/tasks/t-1", &got); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	tm, _ := got["timings"].(map[string]any)
	if tm["enqueued_at"] == nil {
		t.Fatalf("timings %v", got["timings"])
	}
	// 5s of earlier attempts + the current wait (the task was just pushed to pending).
	if p, _ := tm["pending_seconds"].(float64); p < 5 || p > 8 {
		t.Fatalf("pending_seconds %v", tm["pending_seconds"])
	}
	if total, _ := tm["total_seconds"].(float64); total < 40 || total > 43 {
		t.Fatalf("total_seconds %v", tm["total_seconds"])
	}
	if _, ok := tm["run_seconds"]; ok {
		t.Fatalf("a pending task has no run time: %v", tm)
	}

	var list struct {
		Tasks []map[string]any `json:"tasks"`
	}
	if code := e.get(t, "/api/tasks?state=pending", &list); code != http.StatusOK || len(list.Tasks) != 1 {
		t.Fatalf("list: status %d, %d tasks", code, len(list.Tasks))
	}
	if lt, _ := list.Tasks[0]["timings"].(map[string]any); lt["enqueued_at"] == nil {
		t.Fatalf("list timings %v", list.Tasks[0]["timings"])
	}
}

// The per-queue lists carry the timings too, and an active task run by a runqy worker
// shows its worker and start from them.
func TestPerQueueListsAndActiveWorkerFromTimings(t *testing.T) {
	e := newLookupEnv(t)
	ctx := context.Background()
	e.enqueue(t, "video.high", "t-1")
	e.enqueue(t, "video.high", "t-2")
	e.rdb.HSet(ctx, "asynq:{video.high}:t:t-2", "enqueued_at_ms", time.Now().Add(-time.Minute).UnixMilli())

	var list struct {
		Tasks []map[string]any `json:"tasks"`
	}
	if code := e.get(t, "/api/queues/video.high/pending_tasks", &list); code != http.StatusOK || len(list.Tasks) != 2 {
		t.Fatalf("pending list: status %d, %d tasks", code, len(list.Tasks))
	}
	found := false
	for _, task := range list.Tasks {
		if tm, _ := task["timings"].(map[string]any); task["id"] == "t-2" && tm["enqueued_at"] != nil {
			found = true
		}
	}
	if !found {
		t.Fatalf("no timings on t-2: %v", list.Tasks)
	}

	// t-1 is picked by a runqy worker: moved to active and stamped, as its dequeue does.
	started := time.Now().Add(-5 * time.Second)
	e.rdb.RPop(ctx, "asynq:{video.high}:pending")
	e.rdb.LPush(ctx, "asynq:{video.high}:active", "t-1")
	e.rdb.HSet(ctx, "asynq:{video.high}:t:t-1", "state", "active", "worker", "gpu-1:77", "started_at_ms", started.UnixMilli())

	var got map[string]any
	if code := e.get(t, "/api/tasks/t-1", &got); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	w, _ := got["worker"].(map[string]any)
	if w["id"] != "gpu-1:77" || w["started"] == "" {
		t.Fatalf("worker %v", got["worker"])
	}
	list.Tasks = nil
	if code := e.get(t, "/api/queues/video.high/active_tasks", &list); code != http.StatusOK || len(list.Tasks) != 1 {
		t.Fatalf("active list: status %d, %d tasks", code, len(list.Tasks))
	}
	if st, _ := list.Tasks[0]["start_time"].(string); st == "" || st == "-" {
		t.Fatalf("active task without start: %v", list.Tasks[0])
	}
}

func TestQueueTimingsEndpoint(t *testing.T) {
	e := newLookupEnv(t)
	ctx := context.Background()
	e.enqueue(t, "video.high", "t-1")
	e.enqueue(t, "audio.default", "t-2")
	e.rdb.RPush(ctx, "asynq:{video.high}:waits", "4000", "8000:6000")
	e.rdb.RPush(ctx, "asynq:{video.high}:durations", "2000")

	var got struct {
		Queues []map[string]any `json:"queues"`
	}
	if code := e.get(t, "/api/queue_timings", &got); code != http.StatusOK || len(got.Queues) != 2 {
		t.Fatalf("status %d, queues %v", code, got.Queues)
	}
	if code := e.get(t, "/api/queue_timings?queue=video", &got); code != http.StatusOK || len(got.Queues) != 1 {
		t.Fatalf("filtered: status %d, queues %v", code, got.Queues)
	}
	q := got.Queues[0]
	wait, _ := q["wait"].(map[string]any)
	acc, _ := q["estimate_accuracy"].(map[string]any)
	if q["queue"] != "video.high" || wait["samples"] != float64(2) || acc["samples"] != float64(1) || acc["mean_error_seconds"] != float64(-2) {
		t.Fatalf("timings %v", q)
	}
	if q["estimated_wait_reason"] != "no_workers" {
		t.Fatalf("estimated wait reason %v", q["estimated_wait_reason"])
	}
}

// The dashboard's archive action on a task that has not started is a cancellation: the
// task says who cancelled it and is kept for its ttl. A running task cannot be cancelled.
func TestDashboardCancel(t *testing.T) {
	e := newLookupEnv(t)
	ctx := context.Background()
	e.router.HandleFunc("/api/queues/{qname}/pending_tasks/{task_id}:archive", newCancelTaskHandlerFunc(e.rdb, e.inspector)).Methods("POST")
	e.router.HandleFunc("/api/queues/{qname}/pending_tasks:cancel_all", newCancelAllTasksHandlerFunc(e.rdb, e.inspector, "pending")).Methods("POST")
	e.router.HandleFunc("/api/queues/{qname}/active_tasks/{task_id}:cancel", newRunningNotCancellableHandlerFunc()).Methods("POST")
	post := func(url string) int {
		rec := httptest.NewRecorder()
		e.router.ServeHTTP(rec, httptest.NewRequest("POST", url, nil))
		return rec.Code
	}
	e.enqueue(t, "video.high", "t-1")
	e.enqueue(t, "video.high", "t-2")
	e.enqueue(t, "video.high", "t-3")

	if code := post("/api/queues/video.high/pending_tasks/t-1:archive"); code != http.StatusNoContent {
		t.Fatalf("archive: status %d", code)
	}
	var got map[string]any
	if code := e.get(t, "/api/tasks/t-1", &got); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	tm, _ := got["timings"].(map[string]any)
	if got["state"] != "archived" || got["error_message"] != "cancelled by admin" || tm["cancelled_by"] != "admin" {
		t.Fatalf("cancelled task: state %v, error %v, timings %v", got["state"], got["error_message"], tm)
	}
	if ttl, _ := e.rdb.TTL(ctx, "asynq:{video.high}:t:t-1").Result(); ttl <= 0 {
		t.Fatalf("cancelled task has no expiry (ttl %v)", ttl)
	}

	if code := post("/api/queues/video.high/pending_tasks/t-1:archive"); code != http.StatusNoContent {
		t.Fatalf("cancelling twice: status %d", code)
	}
	if code := post("/api/queues/video.high/pending_tasks/nope:archive"); code != http.StatusNotFound {
		t.Fatalf("unknown task: status %d, want 404", code)
	}
	if code := post("/api/queues/video.high/active_tasks/t-2:cancel"); code != http.StatusConflict {
		t.Fatalf("active cancel route: status %d, want 409", code)
	}
	if code := post("/api/queues/video.high/pending_tasks:cancel_all"); code != http.StatusOK {
		t.Fatalf("cancel all: status %d", code)
	}
	if n, _ := e.rdb.LLen(ctx, "asynq:{video.high}:pending").Result(); n != 0 {
		t.Fatalf("%d pending task(s) left after cancel all", n)
	}
}
