package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/observability"
)

func TestConfigRejectsNonLoopbackMetrics(t *testing.T) {
	values := map[string]string{
		"PTM_ISSUER": "http://localhost:1411", "PTM_AUDIENCE": "https://api.example.test",
		"PTM_JWKS_URL": "http://localhost:1411/.well-known/jwks.json", "PTM_SCOPE": "ptm:access",
		"PTM_USER_CLAIM": "ptm_user", "PTM_USER_CLAIM_VALUE": "allowed",
	}
	lookup := func(key string) string { return values[key] }
	if _, err := loadConfig(lookup); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	for _, address := range []string{":9090", "0.0.0.0:9090", "192.0.2.1:9090", "localhost:9090"} {
		values["PTM_METRICS_ADDR"] = address
		if _, err := loadConfig(lookup); err == nil {
			t.Errorf("nonliteral or non-loopback metrics address accepted: %s", address)
		}
	}
}

func TestConfigRejectsUnsafeIssuer(t *testing.T) {
	values := map[string]string{
		"PTM_AUDIENCE": "https://api.example.test", "PTM_JWKS_URL": "https://id.example.test/.well-known/jwks.json",
		"PTM_SCOPE": "ptm:access", "PTM_USER_CLAIM": "ptm_user", "PTM_USER_CLAIM_VALUE": "allowed",
	}
	for _, issuer := range []string{"http://id.example.test", "https://user:password@id.example.test", "https://id.example.test?secret=value", "not-a-url"} {
		values["PTM_ISSUER"] = issuer
		if _, err := loadConfig(func(key string) string { return values[key] }); err == nil {
			t.Errorf("unsafe issuer accepted")
		}
	}
}

func TestMetricsAreNotOnPublicHandler(t *testing.T) {
	observer := observability.New(slog.New(slog.NewTextHandler(io.Discard, nil)), func(context.Context) error { return nil })
	handler := publicHandler(observer, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		http.Error(writer, "not found", http.StatusNotFound)
	}))
	for path, want := range map[string]int{"/metrics": 404, "/livez": 200, "/readyz": 200} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != want {
			t.Errorf("%s: got %d, want %d", path, response.Code, want)
		}
	}
}

func TestHealthcheckReachesConfiguredListener(t *testing.T) {
	for _, test := range []struct {
		name, network, host string
	}{
		{"ipv4 loopback", "tcp4", "127.0.0.1"},
		{"ipv4 specific", "tcp4", "127.0.0.2"},
		{"ipv4 wildcard", "tcp4", "0.0.0.0"},
		{"empty wildcard", "tcp4", ""},
		{"ipv6 loopback", "tcp6", "::1"},
		{"ipv6 wildcard", "tcp6", "::"},
		{"expanded ipv6 wildcard", "tcp6", "0:0:0:0:0:0:0:0"},
	} {
		t.Run(test.name, func(t *testing.T) {
			listener, err := net.Listen(test.network, net.JoinHostPort(test.host, "0"))
			if err != nil {
				if test.network == "tcp6" {
					t.Skipf("IPv6 unavailable: %v", err)
				}
				t.Fatal(err)
			}
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				if request.URL.Path != "/readyz" {
					http.NotFound(writer, request)
				}
			}))
			server.Listener.Close()
			server.Listener = listener
			server.Start()
			defer server.Close()
			_, port, err := net.SplitHostPort(listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("PTM_LISTEN_ADDR", net.JoinHostPort(test.host, port))
			if err := healthcheck(); err != nil {
				t.Errorf("healthcheck cannot reach %s: %v", test.host, err)
			}
		})
	}
}

func TestComposeKeepsBackendIndependentAndMetricsPrivate(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker is unavailable")
	}
	if err := exec.Command("docker", "compose", "version").Run(); err != nil {
		t.Skip("docker compose is unavailable")
	}
	command := exec.Command("docker", "compose", "config", "--format", "json")
	command.Dir = "../.."
	command.Env = append(os.Environ(),
		"APP_URL=https://issuer.example.test", "PTM_AUDIENCE=https://api.example.test",
		"PTM_SCOPE=ptm:access", "PTM_USER_CLAIM=ptm_user", "PTM_USER_CLAIM_VALUE=allowed",
		"PTM_JWKS_URL=https://jwks-proxy:8443/.well-known/jwks.json",
		"POCKET_ID_KEY_FILE=./pocket-id-key", "PTM_JWKS_CA_FILE=./jwks-ca.crt",
		"JWKS_TLS_CERT_FILE=./jwks.crt", "JWKS_TLS_KEY_FILE=./jwks.key")
	output, err := command.Output()
	if err != nil {
		t.Fatalf("compose config: %v", err)
	}
	var config struct {
		Services map[string]struct {
			NetworkMode string            `json:"network_mode"`
			DependsOn   map[string]any    `json:"depends_on"`
			Networks    map[string]any    `json:"networks"`
			Environment map[string]string `json:"environment"`
			Ports       []struct {
				Target int `json:"target"`
			} `json:"ports"`
		} `json:"services"`
	}
	if err := json.Unmarshal(output, &config); err != nil {
		t.Fatal(err)
	}
	backend := config.Services["ptm"]
	if backend.NetworkMode != "" || len(backend.DependsOn) != 0 {
		t.Error("backend must have its own namespace and start without provider or proxy")
	}
	if backend.Environment["PTM_ISSUER"] != "https://issuer.example.test" {
		t.Error("issuer must be the external APP_URL")
	}
	if !strings.HasPrefix(backend.Environment["PTM_JWKS_URL"], "https://") {
		t.Error("internal JWKS URL must use HTTPS")
	}
	if backend.Environment["PTM_METRICS_ADDR"] != "127.0.0.1:9090" {
		t.Error("metrics must listen only on backend loopback")
	}
	for _, port := range backend.Ports {
		if port.Target == 9090 {
			t.Error("metrics must not be published")
		}
	}
	provider := config.Services["pocket-id"]
	for _, port := range provider.Ports {
		if port.Target == 8080 || port.Target == 9090 {
			t.Error("provider must not publish backend ports")
		}
	}
	if len(backend.Networks) == 0 || len(provider.Networks) == 0 {
		t.Error("backend and provider must use Compose networks")
	}
}

func TestHealthcheckRejectsUnreadyService(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		http.Error(writer, "not ready", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	t.Setenv("PTM_LISTEN_ADDR", server.Listener.Addr().String())
	if err := healthcheck(); err == nil {
		t.Fatal("healthcheck accepted an unready service")
	}
}
