package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"

	"github.com/Publikey/runqy/third_party/asynq"
)

// POST /queue/{id}/cancel as the server registers it: an API key is required, the task
// is archived with who cancelled it, and what cannot be cancelled is refused.
func TestCancelTaskRoute(t *testing.T) {
	gin.SetMode(gin.TestMode)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { rdb.Close() })
	ctx := context.Background()
	inspector := asynq.NewInspectorFromRedisClient(rdb)
	client := asynq.NewClientFromRedisClient(rdb)

	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("rdb", rdb) })
	// Same shape as SetupAPI: a public GET next to the authenticated routes.
	g := r.Group("queue")
	g.GET("/:uuid", func(c *gin.Context) { c.Status(http.StatusOK) })
	g.Use(AuthorizeRoles("admin-key", "worker-key", "client-key", RoleClient))
	g.POST("/add", func(c *gin.Context) { c.Status(http.StatusOK) })
	g.POST("/:uuid/cancel", CancelTask(inspector))

	enqueue := func(id string) {
		t.Helper()
		if _, err := client.Enqueue(asynq.NewTask("task", []byte(`{}`)), asynq.Queue("video.high"), asynq.TaskID(id)); err != nil {
			t.Fatal(err)
		}
		rdb.HSet(ctx, "asynq:t:"+id, "queue", "video.high")
	}
	cancel := func(id, key string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest("POST", "/queue/"+id+"/cancel", nil)
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		var body map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		return rec.Code, body
	}

	enqueue("t-1")
	enqueue("t-2")
	enqueue("t-3")

	if code, _ := cancel("t-1", ""); code != http.StatusUnauthorized {
		t.Fatalf("without a key: status %d, want 401", code)
	}
	if code, _ := cancel("t-1", "worker-key"); code != http.StatusForbidden {
		t.Fatalf("with the worker key: status %d, want 403", code)
	}
	if state, _ := rdb.HGet(ctx, "asynq:{video.high}:t:t-1", "state").Result(); state != "pending" {
		t.Fatalf("a refused request changed the task: state %s", state)
	}

	code, body := cancel("t-1", "client-key")
	if code != http.StatusOK || body["state"] != "archived" || body["cancelled_by"] != "client" || body["queue"] != "video.high" || body["already_cancelled"] != false {
		t.Fatalf("client cancel: status %d, body %v", code, body)
	}
	code, body = cancel("t-2", "admin-key")
	if code != http.StatusOK || body["cancelled_by"] != "admin" {
		t.Fatalf("admin cancel: status %d, body %v", code, body)
	}
	// Again, by someone else: still a success, and it says who really cancelled it.
	code, body = cancel("t-1", "admin-key")
	if code != http.StatusOK || body["already_cancelled"] != true || body["cancelled_by"] != "client" {
		t.Fatalf("second cancel: status %d, body %v", code, body)
	}

	// t-3 is picked by a worker.
	rdb.RPop(ctx, "asynq:{video.high}:pending")
	rdb.LPush(ctx, "asynq:{video.high}:active", "t-3")
	rdb.HSet(ctx, "asynq:{video.high}:t:t-3", "state", "active")
	if code, body := cancel("t-3", "client-key"); code != http.StatusConflict {
		t.Fatalf("running task: status %d, body %v, want 409", code, body)
	}
	if code, _ := cancel("unknown", "client-key"); code != http.StatusNotFound {
		t.Fatalf("unknown task: status %d, want 404", code)
	}
}
