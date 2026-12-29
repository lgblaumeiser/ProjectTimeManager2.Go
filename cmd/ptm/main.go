package main

import (
	"context"
	"errors"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/activity"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/analysis"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/auth"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/backup"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/booking"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/httpapi"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/observability"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/sqlite"
)

type config struct {
	listen, metrics, database string
	auth                      auth.Config
}

func loadConfig(get func(string) string) (config, error) {
	value := func(key, fallback string) string {
		if result := get(key); result != "" {
			return result
		}
		return fallback
	}
	ttl, err := time.ParseDuration(value("PTM_JWKS_CACHE_TTL", "1h"))
	if err != nil {
		return config{}, errors.New("invalid JWKS cache duration")
	}
	settings := config{
		listen:   value("PTM_LISTEN_ADDR", "127.0.0.1:8080"),
		metrics:  value("PTM_METRICS_ADDR", "127.0.0.1:9090"),
		database: value("PTM_DATABASE", "ptm.db"),
		auth: auth.Config{Issuer: get("PTM_ISSUER"), Audience: get("PTM_AUDIENCE"), JWKSURL: get("PTM_JWKS_URL"),
			Algorithm: value("PTM_JWT_ALGORITHM", "RS256"), Scope: get("PTM_SCOPE"), AccessTokenType: "at+jwt",
			UserClaim: get("PTM_USER_CLAIM"), UserClaimValue: get("PTM_USER_CLAIM_VALUE"), CacheTTL: ttl},
	}
	host, port, err := net.SplitHostPort(settings.metrics)
	if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() || port == "" {
		return config{}, errors.New("metrics address must be an IP loopback address and port")
	}
	if _, _, err := net.SplitHostPort(settings.listen); err != nil {
		return config{}, errors.New("invalid API listen address")
	}
	issuer, err := url.Parse(settings.auth.Issuer)
	if err != nil || issuer.Hostname() == "" || issuer.User != nil || issuer.RawQuery != "" || issuer.Fragment != "" {
		return config{}, errors.New("invalid issuer URL")
	}
	issuerIP := net.ParseIP(issuer.Hostname())
	if issuer.Scheme != "https" && !(issuer.Scheme == "http" && (strings.EqualFold(issuer.Hostname(), "localhost") || issuerIP != nil && issuerIP.IsLoopback())) {
		return config{}, errors.New("issuer requires HTTPS outside loopback")
	}
	if _, err := auth.NewVerifier(settings.auth); err != nil {
		return config{}, err
	}
	return settings, nil
}

func publicHandler(observer *observability.Observer, api http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/livez", observer.Health())
	mux.Handle("/readyz", observer.Health())
	mux.HandleFunc("/metrics", func(writer http.ResponseWriter, request *http.Request) { http.NotFound(writer, request) })
	mux.Handle("/", api)
	return observer.Wrap(mux)
}

func run(ctx context.Context, settings config, logger *slog.Logger) error {
	store, err := sqlite.Open(ctx, settings.database)
	if err != nil {
		return errors.New("database initialization failed")
	}
	database := store.(*sqlite.Store)
	defer database.Close()
	verifier, err := auth.NewVerifier(settings.auth)
	if err != nil {
		return errors.New("invalid authentication configuration")
	}
	observer := observability.New(logger, database.PingContext)
	api := httpapi.NewRouter(verifier, activity.New(store), booking.New(store), analysis.New(store), backup.New(store))
	publicListener, err := net.Listen("tcp", settings.listen)
	if err != nil {
		return errors.New("cannot open API listener")
	}
	defer publicListener.Close()
	metricsListener, err := net.Listen("tcp", settings.metrics)
	if err != nil {
		return errors.New("cannot open metrics listener")
	}
	defer metricsListener.Close()
	newServer := func(handler http.Handler) *http.Server {
		return &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 60 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10, ErrorLog: log.New(io.Discard, "", 0)}
	}
	publicServer := newServer(publicHandler(observer, api))
	metricsServer := newServer(observer.Metrics())
	failures := make(chan error, 2)
	go func() { failures <- publicServer.Serve(publicListener) }()
	go func() { failures <- metricsServer.Serve(metricsListener) }()
	logger.Info("servers started")
	var result error
	select {
	case <-ctx.Done():
	case err := <-failures:
		if !errors.Is(err, http.ErrServerClosed) {
			result = errors.New("HTTP server stopped unexpectedly")
		}
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if publicServer.Shutdown(shutdownCtx) != nil {
		_ = publicServer.Close()
		result = errors.New("HTTP shutdown timed out")
	}
	if metricsServer.Shutdown(shutdownCtx) != nil {
		_ = metricsServer.Close()
		result = errors.New("HTTP shutdown timed out")
	}
	return result
}

func healthcheck() error {
	address := os.Getenv("PTM_LISTEN_ADDR")
	if address == "" {
		address = "127.0.0.1:8080"
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if host == "" || ip != nil && ip.IsUnspecified() && ip.To4() != nil {
		host = "127.0.0.1"
	} else if ip != nil && ip.IsUnspecified() {
		host = "::1"
	}
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	response, err := client.Get("http://" + net.JoinHostPort(host, port) + "/readyz")
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return errors.New("not ready")
	}
	return nil
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "healthcheck" {
		if healthcheck() != nil {
			os.Exit(1)
		}
		return
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	settings, err := loadConfig(os.Getenv)
	if err == nil {
		ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer cancel()
		err = run(ctx, settings, logger)
	}
	if err != nil {
		logger.Error("service stopped", "reason", err.Error())
		os.Exit(1)
	}
}
