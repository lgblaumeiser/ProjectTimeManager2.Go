package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/activity"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/analysis"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/backup"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/booking"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/domain"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/httpapi"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/sqlite"
)

type testVerifier struct{}

func (testVerifier) Verify(_ context.Context, token string) (domain.UserID, error) {
	if token != "alice" {
		return "", errors.New("invalid test token")
	}
	return domain.UserID(token), nil
}

func newFixture() (http.Handler, func(), error) {
	dir, err := os.MkdirTemp("", "ptm-swagger-fixture-")
	if err != nil {
		return nil, nil, err
	}
	store, err := sqlite.Open(context.Background(), filepath.Join(dir, "fixture.db"))
	if err != nil {
		os.RemoveAll(dir)
		return nil, nil, err
	}
	cleanup := func() {
		_ = store.(interface{ Close() error }).Close()
		_ = os.RemoveAll(dir)
	}
	router := httpapi.NewRouter(testVerifier{}, activity.New(store), booking.New(store), analysis.New(store), backup.New(store))
	mux := http.NewServeMux()
	mux.Handle("/prefix/", http.StripPrefix("/prefix", router))
	mux.Handle("/", router)
	return mux, cleanup, nil
}

func main() {
	handler, cleanup, err := newFixture()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer cleanup()
	server := &http.Server{Addr: "127.0.0.1:18080", Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintln(os.Stderr, err)
	}
}
