package observability

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

type Observer struct {
	logger   *slog.Logger
	ping     func(context.Context) error
	mutex    sync.Mutex
	requests uint64
	errors   uint64
	duration float64
}

func New(logger *slog.Logger, ping func(context.Context) error) *Observer {
	return &Observer{logger: logger, ping: ping}
}

func (observer *Observer) Health() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /livez", func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /readyz", func(writer http.ResponseWriter, request *http.Request) {
		ctx, cancel := context.WithTimeout(request.Context(), 2*time.Second)
		defer cancel()
		if observer.ping(ctx) != nil {
			http.Error(writer, "not ready", http.StatusServiceUnavailable)
			return
		}
		writer.WriteHeader(http.StatusOK)
	})
	return mux
}

func (observer *Observer) Metrics() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /metrics", func(writer http.ResponseWriter, request *http.Request) {
		observer.mutex.Lock()
		requests, errors, duration := observer.requests, observer.errors, observer.duration
		observer.mutex.Unlock()
		writer.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		fmt.Fprintf(writer, "# TYPE ptm_http_requests_total counter\nptm_http_requests_total %d\n# TYPE ptm_http_errors_total counter\nptm_http_errors_total %d\n# TYPE ptm_http_request_duration_seconds summary\nptm_http_request_duration_seconds_count %d\nptm_http_request_duration_seconds_sum %g\n", requests, errors, requests, duration)
	})
	return mux
}
