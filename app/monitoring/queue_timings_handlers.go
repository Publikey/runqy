package monitoring

import (
	"net/http"
	"sort"
	"strings"

	"github.com/Publikey/runqy/eta"
	"github.com/Publikey/runqy/third_party/asynq"
)

// ****************************************************************************
// This file defines:
//   - GET /api/queue_timings: recent wait and run times of every sub-queue, the
//     estimated wait of a task enqueued now and how accurate the estimates were.
//     ?queue=<parent or full name> limits it to one queue.
// ****************************************************************************

type queueTimingsResponse struct {
	Queues []eta.QueueTimings `json:"queues"`
}

func newQueueTimingsHandlerFunc(inspector *asynq.Inspector, estimator *eta.Estimator) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		resp := queueTimingsResponse{Queues: []eta.QueueTimings{}}
		if estimator == nil {
			writeResponseJSON(w, resp)
			return
		}
		queues, err := inspector.Queues()
		if err != nil {
			writeJSONError(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if filter := r.URL.Query().Get("queue"); filter != "" {
			kept := queues[:0]
			for _, q := range queues {
				if q == filter || strings.HasPrefix(q, filter+".") {
					kept = append(kept, q)
				}
			}
			queues = kept
		}
		sort.Strings(queues)
		all, err := estimator.QueueTimings(r.Context(), queues)
		if err != nil {
			writeJSONError(w, err.Error(), http.StatusInternalServerError)
			return
		}
		resp.Queues = all
		writeResponseJSON(w, resp)
	}
}
