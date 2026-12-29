package observability

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"strings"
	"time"
)

type responseWriter struct {
	http.ResponseWriter
	status int
}

func (writer *responseWriter) WriteHeader(status int) {
	if writer.status != 0 {
		return
	}
	writer.status = status
	writer.ResponseWriter.WriteHeader(status)
}

func (writer *responseWriter) Write(data []byte) (int, error) {
	if writer.status == 0 {
		writer.WriteHeader(http.StatusOK)
	}
	return writer.ResponseWriter.Write(data)
}

func (observer *Observer) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var random [16]byte
		if _, err := rand.Read(random[:]); err != nil {
			http.Error(writer, "service unavailable", http.StatusServiceUnavailable)
			return
		}
		requestID := hex.EncodeToString(random[:])
		writer.Header().Set("X-Request-ID", requestID)
		started := time.Now()
		response := &responseWriter{ResponseWriter: writer}
		defer func() {
			panicked := recover() != nil
			abort := panicked && response.status != 0
			if panicked && !abort {
				http.Error(response, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			}
			status := response.status
			if panicked {
				status = http.StatusInternalServerError
			}
			if status == 0 {
				status = http.StatusOK
			}
			elapsed := time.Since(started)
			observer.mutex.Lock()
			observer.requests++
			if status >= 400 {
				observer.errors++
			}
			observer.duration += elapsed.Seconds()
			observer.mutex.Unlock()
			if status >= 500 {
				observer.logger.Error("http request", "request_id", requestID, "route", route(request.URL.Path), "status", status, "duration_ms", elapsed.Seconds()*1000)
			} else {
				observer.logger.Info("http request", "request_id", requestID, "route", route(request.URL.Path), "status", status, "duration_ms", elapsed.Seconds()*1000)
			}
			if abort {
				panic(http.ErrAbortHandler)
			}
		}()
		next.ServeHTTP(response, request)
	})
}

func route(path string) string {
	switch {
	case path == "/activities" || strings.HasPrefix(path, "/activities/"):
		return "/activities"
	case path == "/bookings" || strings.HasPrefix(path, "/bookings/"):
		return "/bookings"
	case strings.HasPrefix(path, "/analysis/"):
		return "/analysis/{analyzer}"
	case path == "/backup", path == "/licenses", path == "/livez", path == "/readyz":
		return path
	default:
		return "other"
	}
}
