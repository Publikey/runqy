package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestAuthorizeMetrics(t *testing.T) {
	gin.SetMode(gin.TestMode)
	serve := func(metricsKey string) *gin.Engine {
		r := gin.New()
		r.GET("/metrics", AuthorizeMetrics("admin-key", metricsKey), func(c *gin.Context) { c.String(http.StatusOK, "ok") })
		return r
	}
	get := func(r *gin.Engine, header, value string) int {
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		if header != "" {
			req.Header.Set(header, value)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code
	}

	r := serve("metrics-key")
	for _, tc := range []struct {
		name, header, value string
		want                int
	}{
		{"no key", "", "", http.StatusUnauthorized},
		{"wrong key", "Authorization", "Bearer nope", http.StatusUnauthorized},
		{"empty bearer", "Authorization", "Bearer ", http.StatusUnauthorized},
		{"metrics key, bearer", "Authorization", "Bearer metrics-key", http.StatusOK},
		{"metrics key, X-API-Key", "X-API-Key", "metrics-key", http.StatusOK},
		{"admin key", "Authorization", "Bearer admin-key", http.StatusOK},
	} {
		if got := get(r, tc.header, tc.value); got != tc.want {
			t.Errorf("%s: status %d, want %d", tc.name, got, tc.want)
		}
	}

	// Without a metrics key only the admin key opens the route; an empty key never matches.
	r = serve("")
	if got := get(r, "Authorization", "Bearer admin-key"); got != http.StatusOK {
		t.Errorf("admin key without metrics key: status %d", got)
	}
	if got := get(r, "X-API-Key", ""); got != http.StatusUnauthorized {
		t.Errorf("empty key without metrics key: status %d", got)
	}
}
