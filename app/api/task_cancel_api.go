package api

import (
	"errors"
	"net/http"

	"github.com/Publikey/runqy/models"
	"github.com/Publikey/runqy/taskcancel"
	"github.com/Publikey/runqy/third_party/asynq"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

// CancelTaskResponse is the answer of a cancellation.
type CancelTaskResponse struct {
	Message string `json:"message"`
	TaskID  string `json:"task_id"`
	Queue   string `json:"queue"`
	// State is the task's state after the call: always "archived".
	State string `json:"state"`
	// CancelledBy is who cancelled it: "client" or "admin".
	CancelledBy string `json:"cancelled_by"`
	// AlreadyCancelled is true when the task had been cancelled before this call.
	AlreadyCancelled bool `json:"already_cancelled"`
}

// CancelTask godoc
//
//	@Summary		Cancel a task that has not started
//	@Description	Cancels a pending, scheduled or retry task. It is not deleted: it is archived with "cancelled by client" (or admin) as its last error and kept for its ttl_archived, so GET /queue/{uuid} still answers and says why it never ran.
//	@Description	A running task cannot be cancelled (409): workers do not interrupt tasks. A completed or failed task cannot either (409). Cancelling an already cancelled task succeeds and changes nothing.
//	@Tags			queue
//	@Produce		json
//	@Param			uuid	path		string	true	"The uuid of the task"
//	@Success		200		{object}	CancelTaskResponse
//	@Failure		404		{object}	models.APIErrorResponse
//	@Failure		409		{object}	models.APIErrorResponse
//	@Router			/queue/{uuid}/cancel [post]
//
// CancelTask serves both POST /queue/{uuid}/cancel (client or admin key) and
// POST /api/tasks/{task_id}/cancel (admin key).
func CancelTask(inspector *asynq.Inspector) gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.Param("uuid")
		if id == "" {
			id = c.Param("task_id")
		}
		rdbVal, ok := c.Get("rdb")
		if !ok {
			c.JSON(http.StatusInternalServerError, models.APIErrorResponse{Errors: []string{"Redis client not available"}})
			return
		}
		rdb, ok := rdbVal.(*redis.Client)
		if !ok {
			c.JSON(http.StatusInternalServerError, models.APIErrorResponse{Errors: []string{"invalid Redis client type"}})
			return
		}

		// The admin routes (/api) do not record a role: only the public one can be a client.
		by := taskcancel.ByAdmin
		if role, ok := c.Get(RoleContextKey); ok && role == RoleClient {
			by = taskcancel.ByClient
		}

		queue, already, err := taskcancel.CancelByID(c.Request.Context(), inspector, rdb, id, by)
		switch {
		case errors.Is(err, taskcancel.ErrNotFound):
			c.JSON(http.StatusNotFound, models.APIErrorResponse{Errors: []string{"task not found"}})
			return
		case errors.Is(err, taskcancel.ErrRunning), errors.Is(err, taskcancel.ErrFinished), errors.Is(err, taskcancel.ErrNotCancellable):
			c.JSON(http.StatusConflict, models.APIErrorResponse{Errors: []string{err.Error()}})
			return
		case err != nil:
			c.JSON(http.StatusInternalServerError, models.APIErrorResponse{Errors: []string{err.Error()}})
			return
		}

		resp := CancelTaskResponse{Message: "task cancelled", TaskID: id, Queue: queue, State: "archived", CancelledBy: by, AlreadyCancelled: already}
		if already {
			resp.Message = "task already cancelled"
			// Report who really cancelled it.
			if who, err := rdb.HGet(c.Request.Context(), "asynq:{"+queue+"}:t:"+id, "cancelled_by").Result(); err == nil && who != "" {
				resp.CancelledBy = who
			}
		}
		c.JSON(http.StatusOK, resp)
	}
}
