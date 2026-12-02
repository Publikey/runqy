package monitoring

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"

	"github.com/gorilla/mux"
	"github.com/redis/go-redis/v9"

	"github.com/Publikey/runqy/taskcancel"
	"github.com/Publikey/runqy/third_party/asynq"
)

// ****************************************************************************
// This file defines the dashboard's "cancel" actions on tasks that have not started
// (pending, scheduled, retry): the task is archived as cancelled by an admin and kept
// for its ttl_archived, see package taskcancel. They are served on the :archive routes
// the dashboard already used, and on :cancel.
//
// Running tasks cannot be cancelled: runqy workers do not interrupt a task.
// ****************************************************************************

const runningNotCancellable = "a running task cannot be cancelled: workers do not interrupt tasks. It ends on its own or at its active timeout."

func cancelStatus(err error) int {
	switch {
	case errors.Is(err, taskcancel.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, taskcancel.ErrRunning), errors.Is(err, taskcancel.ErrFinished), errors.Is(err, taskcancel.ErrNotCancellable):
		return http.StatusConflict
	}
	return http.StatusInternalServerError
}

func newCancelTaskHandlerFunc(rc redis.UniversalClient, inspector *asynq.Inspector) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		vars := mux.Vars(r)
		qname, taskid := vars["qname"], vars["task_id"]
		if qname == "" || taskid == "" {
			writeJSONError(w, "route parameters should not be empty", http.StatusBadRequest)
			return
		}
		if _, err := taskcancel.Cancel(r.Context(), inspector, rc, qname, taskid, taskcancel.ByAdmin); err != nil {
			writeJSONError(w, err.Error(), cancelStatus(err))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func newBatchCancelTasksHandlerFunc(rc redis.UniversalClient, inspector *asynq.Inspector) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodySize)
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()

		var req batchArchiveTasksRequest
		if err := dec.Decode(&req); err != nil {
			writeJSONError(w, err.Error(), http.StatusBadRequest)
			return
		}

		qname := mux.Vars(r)["qname"]
		resp := batchArchiveTasksResponse{
			// avoid null in the json response
			ArchivedIDs: make([]string, 0),
			ErrorIDs:    make([]string, 0),
		}
		for _, taskid := range req.TaskIDs {
			if _, err := taskcancel.Cancel(r.Context(), inspector, rc, qname, taskid, taskcancel.ByAdmin); err != nil {
				log.Printf("error: could not cancel task with id %q: %v", taskid, err)
				resp.ErrorIDs = append(resp.ErrorIDs, taskid)
			} else {
				resp.ArchivedIDs = append(resp.ArchivedIDs, taskid)
			}
		}
		writeResponseJSON(w, resp)
	}
}

// newCancelAllTasksHandlerFunc cancels every task of the queue in one state.
func newCancelAllTasksHandlerFunc(rc redis.UniversalClient, inspector *asynq.Inspector, state string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		qname := mux.Vars(r)["qname"]
		n, err := taskcancel.All(r.Context(), inspector, rc, qname, state, taskcancel.ByAdmin)
		if err != nil {
			writeJSONError(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeResponseJSON(w, archiveAllTasksResponse{n})
	}
}

// newRunningNotCancellableHandlerFunc answers the cancel routes of active tasks. They used
// to publish a signal no runqy worker listens to, and report success.
func newRunningNotCancellableHandlerFunc() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		writeJSONError(w, runningNotCancellable, http.StatusConflict)
	}
}
