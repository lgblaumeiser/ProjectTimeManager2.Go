package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/domain"
)

func TestVerifyAccessToken(t *testing.T) {
	key := newTestKey(t)
	otherKey := newTestKey(t)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") != "" || request.URL.RawQuery != "" {
			t.Error("JWKS request contains credentials or query parameters")
		}
		json.NewEncoder(writer).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "key-1", Use: "sig", Algorithm: "RS256"}}})
	}))
	defer server.Close()
	verifier, err := NewVerifier(Config{
		Issuer: "https://issuer.example", Audience: "ptm-api", JWKSURL: server.URL,
		Algorithm: "RS256", Scope: "ptm:access", AccessTokenType: "at+jwt",
		UserClaim: "principal_type", UserClaimValue: "user", CacheTTL: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	valid := map[string]any{
		"iss": "https://issuer.example", "aud": "ptm-api", "sub": "user-123",
		"exp": time.Now().Add(time.Hour).Unix(), "scope": "openid ptm:access",
		"principal_type": "user",
	}
	tests := []struct {
		name      string
		change    func(map[string]any)
		key       *rsa.PrivateKey
		tokenType string
		want      bool
	}{
		{name: "valid user access token", key: key, tokenType: "at+jwt", want: true},
		{name: "invalid signature", key: otherKey, tokenType: "at+jwt"},
		{name: "wrong issuer", key: key, tokenType: "at+jwt", change: func(claims map[string]any) { claims["iss"] = "https://other.example" }},
		{name: "wrong audience", key: key, tokenType: "at+jwt", change: func(claims map[string]any) { claims["aud"] = "other" }},
		{name: "expired", key: key, tokenType: "at+jwt", change: func(claims map[string]any) { claims["exp"] = time.Now().Add(-time.Minute).Unix() }},
		{name: "not yet valid", key: key, tokenType: "at+jwt", change: func(claims map[string]any) { claims["nbf"] = time.Now().Add(time.Hour).Unix() }},
		{name: "missing expiry", key: key, tokenType: "at+jwt", change: func(claims map[string]any) { delete(claims, "exp") }},
		{name: "wrong scope", key: key, tokenType: "at+jwt", change: func(claims map[string]any) { claims["scope"] = "ptm:access-other" }},
		{name: "missing subject", key: key, tokenType: "at+jwt", change: func(claims map[string]any) { delete(claims, "sub") }},
		{name: "client credentials", key: key, tokenType: "at+jwt", change: func(claims map[string]any) { claims["sub"] = "client-example"; delete(claims, "principal_type") }},
		{name: "client identity with user marker", key: key, tokenType: "at+jwt", change: func(claims map[string]any) { claims["sub"] = "client-example" }},
		{name: "missing user marker", key: key, tokenType: "at+jwt", change: func(claims map[string]any) { delete(claims, "principal_type") }},
		{name: "id token with overlapping audience", key: key, tokenType: "JWT"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			claims := make(map[string]any, len(valid))
			for name, value := range valid {
				claims[name] = value
			}
			if test.change != nil {
				test.change(claims)
			}
			token := signTestToken(t, test.key, "key-1", test.tokenType, claims)
			user, err := verifier.Verify(context.Background(), token)
			if test.want {
				if err != nil || user != "user-123" {
					t.Fatalf("got user %q, error %v", user, err)
				}
			} else if err == nil || user != "" {
				t.Fatalf("unverified token accepted: user %q, error %v", user, err)
			} else if strings.Contains(err.Error(), token) {
				t.Fatal("error contains token")
			}
		})
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.PS256, Key: jose.JSONWebKey{Key: key, KeyID: "key-1"}}, (&jose.SignerOptions{}).WithType("at+jwt"))
	if err != nil {
		t.Fatal(err)
	}
	wrongAlgorithm, err := jwt.Signed(signer).Claims(valid).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	if user, err := verifier.Verify(context.Background(), wrongAlgorithm); err == nil || user != "" {
		t.Fatalf("unconfigured signing algorithm accepted: %q, %v", user, err)
	}
}

func TestRejectUnsafeProfileConfiguration(t *testing.T) {
	valid := Config{Issuer: "issuer", Audience: "api", JWKSURL: "http://127.0.0.1/jwks", Algorithm: "RS256", Scope: "read", AccessTokenType: "at+jwt", UserClaim: "principal_type", UserClaimValue: "user", CacheTTL: time.Minute}
	for _, test := range []struct {
		name   string
		change func(*Config)
	}{
		{"ID token type", func(config *Config) { config.AccessTokenType = "JWT" }},
		{"missing user claim", func(config *Config) { config.UserClaim = "" }},
		{"issuer as user marker", func(config *Config) { config.UserClaim = "iss" }},
		{"scope as user marker", func(config *Config) { config.UserClaim = "scope" }},
		{"client identity as user marker", func(config *Config) { config.UserClaim = "client_id" }},
		{"symmetric algorithm", func(config *Config) { config.Algorithm = "HS256" }},
		{"unbounded cache", func(config *Config) { config.CacheTTL = 25 * time.Hour }},
		{"insecure remote JWKS", func(config *Config) { config.JWKSURL = "http://example.com/jwks" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := valid
			test.change(&config)
			if _, err := NewVerifier(config); err == nil {
				t.Fatal("unsafe configuration accepted")
			}
		})
	}
}

func newTestKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func signTestToken(t *testing.T, key *rsa.PrivateKey, keyID, tokenType string, claims map[string]any) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: key, KeyID: keyID}}, (&jose.SignerOptions{}).WithType(jose.ContentType(tokenType)))
	if err != nil {
		t.Fatal(err)
	}
	token, err := jwt.Signed(signer).Claims(claims).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func TestJWKSRotationAndUnavailableProvider(t *testing.T) {
	firstKey := newTestKey(t)
	secondKey := newTestKey(t)
	var mutex sync.Mutex
	available := true
	keys := []jose.JSONWebKey{{Key: &firstKey.PublicKey, KeyID: "first", Use: "sig"}}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		mutex.Lock()
		defer mutex.Unlock()
		if !available {
			writer.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		json.NewEncoder(writer).Encode(jose.JSONWebKeySet{Keys: keys})
	}))
	defer server.Close()
	verifier, err := NewVerifier(Config{Issuer: "issuer", Audience: "api", JWKSURL: server.URL, Algorithm: "RS256", Scope: "read", AccessTokenType: "at+jwt", UserClaim: "kind", UserClaimValue: "user", CacheTTL: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	claims := map[string]any{"iss": "issuer", "aud": "api", "sub": "alice", "exp": time.Now().Add(time.Hour).Unix(), "scope": "read", "kind": "user"}
	first := signTestToken(t, firstKey, "first", "at+jwt", claims)
	second := signTestToken(t, secondKey, "second", "at+jwt", claims)
	if user, err := verifier.Verify(context.Background(), first); err != nil || user != "alice" {
		t.Fatalf("initial: %q, %v", user, err)
	}
	mutex.Lock()
	keys = []jose.JSONWebKey{{Key: &secondKey.PublicKey, KeyID: "second", Use: "sig"}}
	mutex.Unlock()
	if user, err := verifier.Verify(context.Background(), second); err != nil || user != "alice" {
		t.Fatalf("rotated key: %q, %v", user, err)
	}
	mutex.Lock()
	available = false
	mutex.Unlock()
	coldVerifier, err := NewVerifier(Config{Issuer: "issuer", Audience: "api", JWKSURL: server.URL, Algorithm: "RS256", Scope: "read", AccessTokenType: "at+jwt", UserClaim: "kind", UserClaimValue: "user", CacheTTL: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if user, err := coldVerifier.Verify(context.Background(), second); err == nil || user != "" {
		t.Fatalf("unavailable provider with cold cache: %q, %v", user, err)
	}
	if user, err := verifier.Verify(context.Background(), second); err != nil || user != "alice" {
		t.Fatalf("cached key: %q, %v", user, err)
	}
	if user, err := verifier.Verify(context.Background(), first); err == nil || user != "" {
		t.Fatalf("unknown key accepted during outage: %q, %v", user, err)
	}
	<-time.After(1100 * time.Millisecond)
	if user, err := verifier.Verify(context.Background(), second); err == nil || user != "" {
		t.Fatalf("expired cached key accepted: %q, %v", user, err)
	}
}

func TestJWKSRefreshDoesNotBlockCacheOrCanceledWaiters(t *testing.T) {
	key := newTestKey(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var mutex sync.Mutex
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		mutex.Lock()
		requests++
		current := requests
		mutex.Unlock()
		if current > 1 {
			close(started)
			<-release
		}
		json.NewEncoder(writer).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "known", Use: "sig"}}})
	}))
	defer server.Close()
	defer close(release)
	verifier, err := NewVerifier(Config{Issuer: "issuer", Audience: "api", JWKSURL: server.URL, Algorithm: "RS256", Scope: "read", AccessTokenType: "at+jwt", UserClaim: "kind", UserClaimValue: "user", CacheTTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	claims := map[string]any{"iss": "issuer", "aud": "api", "sub": "alice", "exp": time.Now().Add(time.Hour).Unix(), "scope": "read", "kind": "user"}
	known := signTestToken(t, key, "known", "at+jwt", claims)
	unknown := signTestToken(t, key, "unknown", "at+jwt", claims)
	if _, err := verifier.Verify(context.Background(), known); err != nil {
		t.Fatal(err)
	}
	alreadyCanceled, cancelAlreadyCanceled := context.WithCancel(context.Background())
	cancelAlreadyCanceled()
	if user, err := verifier.Verify(alreadyCanceled, known); err == nil || user != "" {
		t.Fatalf("canceled cached verification accepted: %q, %v", user, err)
	}
	go verifier.Verify(context.Background(), unknown)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("refresh did not start")
	}
	cached := make(chan error, 1)
	go func() {
		_, err := verifier.Verify(context.Background(), known)
		cached <- err
	}()
	select {
	case err := <-cached:
		if err != nil {
			t.Errorf("valid cached key rejected during refresh: %v", err)
		}
	case <-time.After(250 * time.Millisecond):
		t.Error("valid cached key blocked by refresh")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	canceled := make(chan error, 1)
	go func() {
		_, err := verifier.Verify(ctx, unknown)
		canceled <- err
	}()
	select {
	case err := <-canceled:
		if err == nil {
			t.Error("canceled request accepted")
		}
	case <-time.After(250 * time.Millisecond):
		t.Error("canceled request blocked by refresh")
	}
}

func TestJWKSRefreshWithShortCacheTTL(t *testing.T) {
	key := newTestKey(t)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if requests.Add(1) > 1 {
			writer.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		json.NewEncoder(writer).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "key"}}})
	}))
	defer server.Close()
	verifier, err := NewVerifier(Config{Issuer: "issuer", Audience: "api", JWKSURL: server.URL, Algorithm: "RS256", Scope: "read", AccessTokenType: "at+jwt", UserClaim: "kind", UserClaimValue: "user", CacheTTL: time.Nanosecond})
	if err != nil {
		t.Fatal(err)
	}
	claims := map[string]any{"iss": "issuer", "aud": "api", "sub": "alice", "exp": time.Now().Add(time.Hour).Unix(), "scope": "read", "kind": "user"}
	token := signTestToken(t, key, "key", "at+jwt", claims)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	user, err := verifier.Verify(ctx, token)
	if err != nil || user != "alice" {
		t.Errorf("verification with short cache TTL: %q, %v", user, err)
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("verification caused %d JWKS requests, want 1", got)
	}
	if user, err := verifier.Verify(ctx, token); err == nil || user != "" {
		t.Errorf("expired cache accepted after provider failure: %q, %v", user, err)
	}
	if got := requests.Load(); got != 2 {
		t.Errorf("second verification caused %d total JWKS requests, want 2", got)
	}
}

func TestJWKSShortTTLSharedRefreshUsesOneResult(t *testing.T) {
	key := newTestKey(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseServer := func() { releaseOnce.Do(func() { close(release) }) }
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if requests.Add(1) == 1 {
			close(started)
		}
		<-release
		json.NewEncoder(writer).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "known"}}})
	}))
	defer server.Close()
	defer releaseServer()
	verifier, err := NewVerifier(Config{Issuer: "issuer", Audience: "api", JWKSURL: server.URL, Algorithm: "RS256", Scope: "read", AccessTokenType: "at+jwt", UserClaim: "kind", UserClaimValue: "user", CacheTTL: time.Nanosecond})
	if err != nil {
		t.Fatal(err)
	}
	claims := map[string]any{"iss": "issuer", "aud": "api", "sub": "alice", "exp": time.Now().Add(time.Hour).Unix(), "scope": "read", "kind": "user"}
	known := signTestToken(t, key, "known", "at+jwt", claims)
	unknown := signTestToken(t, key, "unknown", "at+jwt", claims)
	knownResult := make(chan error, 1)
	go func() {
		user, err := verifier.Verify(context.Background(), known)
		if err == nil && user != "alice" {
			err = errors.New("unexpected user")
		}
		knownResult <- err
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("refresh did not start")
	}
	waiter := &observedWaitContext{Context: context.Background(), waiting: make(chan struct{})}
	unknownResult := make(chan error, 1)
	go func() {
		_, err := verifier.Verify(waiter, unknown)
		unknownResult <- err
	}()
	select {
	case <-waiter.waiting:
	case <-time.After(time.Second):
		t.Fatal("unknown-key caller did not join refresh")
	}
	releaseServer()
	if err := <-knownResult; err != nil {
		t.Errorf("known key rejected: %v", err)
	}
	if err := <-unknownResult; err == nil {
		t.Error("unknown key accepted")
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("shared refresh caused %d JWKS requests, want 1", got)
	}
}

func TestJWKSConcurrentRefreshSharesResult(t *testing.T) {
	key := newTestKey(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if requests.Add(1) == 1 {
			close(started)
		}
		<-release
		json.NewEncoder(writer).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "key"}}})
	}))
	defer server.Close()
	verifier, err := NewVerifier(Config{Issuer: "issuer", Audience: "api", JWKSURL: server.URL, Algorithm: "RS256", Scope: "read", AccessTokenType: "at+jwt", UserClaim: "kind", UserClaimValue: "user", CacheTTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	claims := map[string]any{"iss": "issuer", "aud": "api", "sub": "alice", "exp": time.Now().Add(time.Hour).Unix(), "scope": "read", "kind": "user"}
	token := signTestToken(t, key, "key", "at+jwt", claims)
	results := make(chan error, 20)
	for range 20 {
		go func() {
			user, err := verifier.Verify(context.Background(), token)
			if err == nil && user != "alice" {
				err = errors.New("unexpected user")
			}
			results <- err
		}()
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("refresh did not start")
	}
	close(release)
	for range 20 {
		if err := <-results; err != nil {
			t.Errorf("concurrent verification failed: %v", err)
		}
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("concurrent verifications caused %d refreshes, want 1", got)
	}
}

func TestJWKSRefreshThrottleAndRecovery(t *testing.T) {
	key := newTestKey(t)
	var requests atomic.Int32
	var unavailable atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		if unavailable.Load() {
			writer.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		json.NewEncoder(writer).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "known"}}})
	}))
	defer server.Close()
	verifier, err := NewVerifier(Config{Issuer: "issuer", Audience: "api", JWKSURL: server.URL, Algorithm: "RS256", Scope: "read", AccessTokenType: "at+jwt", UserClaim: "kind", UserClaimValue: "user", CacheTTL: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	claims := map[string]any{"iss": "issuer", "aud": "api", "sub": "alice", "exp": time.Now().Add(time.Hour).Unix(), "scope": "read", "kind": "user"}
	known := signTestToken(t, key, "known", "at+jwt", claims)
	missing := signTestToken(t, key, "", "at+jwt", claims)
	if _, err := verifier.Verify(context.Background(), missing); err == nil || requests.Load() != 0 {
		t.Fatal("missing kid must fail without fetching JWKS")
	}
	for _, keyID := range []string{"unknown-1", "unknown-2", "unknown-3"} {
		token := signTestToken(t, key, keyID, "at+jwt", claims)
		if user, err := verifier.Verify(context.Background(), token); err == nil || user != "" {
			t.Fatalf("unknown key accepted: %q, %v", user, err)
		}
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("cold missing keys caused %d requests, want 1", got)
	}
	time.Sleep(1100 * time.Millisecond)
	unavailable.Store(true)
	unknown := signTestToken(t, key, "unknown-4", "at+jwt", claims)
	for range 3 {
		if user, err := verifier.Verify(context.Background(), unknown); err == nil || user != "" {
			t.Fatalf("unknown key accepted during outage: %q, %v", user, err)
		}
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("failed refreshes caused %d requests, want 2 total", got)
	}
	if user, err := verifier.Verify(context.Background(), known); err != nil || user != "alice" {
		t.Fatalf("valid cache rejected during outage: %q, %v", user, err)
	}
	time.Sleep(1100 * time.Millisecond)
	if user, err := verifier.Verify(context.Background(), known); err == nil || user != "" {
		t.Fatalf("expired key accepted during outage: %q, %v", user, err)
	}
	unavailable.Store(false)
	if user, err := verifier.Verify(context.Background(), known); err == nil || user != "" {
		t.Fatalf("expired key accepted during failed-refresh cooldown: %q, %v", user, err)
	}
	if got := requests.Load(); got != 3 {
		t.Fatalf("expired cache caused %d requests, want 3 total", got)
	}
	time.Sleep(1100 * time.Millisecond)
	if user, err := verifier.Verify(context.Background(), known); err != nil || user != "alice" {
		t.Fatalf("verification did not recover: %q, %v", user, err)
	}
	if got := requests.Load(); got != 4 {
		t.Fatalf("recovery caused %d requests, want 4 total", got)
	}
}

func TestJWKSFailedColdFetchIsThrottled(t *testing.T) {
	key := newTestKey(t)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		writer.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	verifier, err := NewVerifier(Config{Issuer: "issuer", Audience: "api", JWKSURL: server.URL, Algorithm: "RS256", Scope: "read", AccessTokenType: "at+jwt", UserClaim: "kind", UserClaimValue: "user", CacheTTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	claims := map[string]any{"iss": "issuer", "aud": "api", "sub": "alice", "exp": time.Now().Add(time.Hour).Unix(), "scope": "read", "kind": "user"}
	for _, keyID := range []string{"first", "second", "third"} {
		token := signTestToken(t, key, keyID, "at+jwt", claims)
		if user, err := verifier.Verify(context.Background(), token); err == nil || user != "" {
			t.Fatalf("token accepted during outage: %q, %v", user, err)
		}
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("cold cache caused %d failed requests, want 1", got)
	}
}

func TestJWKSCanceledRefreshAndWaiters(t *testing.T) {
	key := newTestKey(t)
	started := make(chan struct{})
	serverCanceled := make(chan struct{})
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		close(started)
		<-request.Context().Done()
		close(serverCanceled)
	}))
	defer server.Close()
	verifier, err := NewVerifier(Config{Issuer: "issuer", Audience: "api", JWKSURL: server.URL, Algorithm: "RS256", Scope: "read", AccessTokenType: "at+jwt", UserClaim: "kind", UserClaimValue: "user", CacheTTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	claims := map[string]any{"iss": "issuer", "aud": "api", "sub": "alice", "exp": time.Now().Add(time.Hour).Unix(), "scope": "read", "kind": "user"}
	token := signTestToken(t, key, "key", "at+jwt", claims)
	refreshCtx, cancelRefresh := context.WithCancel(context.Background())
	defer cancelRefresh()
	refreshDone := make(chan error, 1)
	go func() {
		_, err := verifier.Verify(refreshCtx, token)
		refreshDone <- err
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("refresh did not start")
	}
	var waiters sync.WaitGroup
	for range 10 {
		waiters.Add(1)
		go func() {
			defer waiters.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			if user, err := verifier.Verify(ctx, token); err == nil || user != "" {
				t.Errorf("canceled waiter accepted: %q, %v", user, err)
			}
		}()
	}
	waiters.Wait()
	if got := requests.Load(); got != 1 {
		t.Errorf("concurrent waiters started %d refreshes", got)
	}
	cancelRefresh()
	select {
	case err := <-refreshDone:
		if err == nil {
			t.Error("canceled refresh accepted")
		}
	case <-time.After(time.Second):
		t.Error("canceled refresh did not return")
	}
	select {
	case <-serverCanceled:
	case <-time.After(time.Second):
		t.Error("cancellation did not reach JWKS server")
	}
}

type observedWaitContext struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (ctx *observedWaitContext) Done() <-chan struct{} {
	ctx.once.Do(func() { close(ctx.waiting) })
	return ctx.Context.Done()
}

func TestJWKSInitiatorCancellationDoesNotFailActiveWaiters(t *testing.T) {
	key := newTestKey(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseServer := func() { releaseOnce.Do(func() { close(release) }) }
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if requests.Add(1) == 1 {
			close(started)
		}
		select {
		case <-release:
			json.NewEncoder(writer).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "key"}}})
		case <-request.Context().Done():
		}
	}))
	defer server.Close()
	defer releaseServer()
	verifier, err := NewVerifier(Config{Issuer: "issuer", Audience: "api", JWKSURL: server.URL, Algorithm: "RS256", Scope: "read", AccessTokenType: "at+jwt", UserClaim: "kind", UserClaimValue: "user", CacheTTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	claims := map[string]any{"iss": "issuer", "aud": "api", "sub": "alice", "exp": time.Now().Add(time.Hour).Unix(), "scope": "read", "kind": "user"}
	token := signTestToken(t, key, "key", "at+jwt", claims)
	initiator, cancel := context.WithCancel(context.Background())
	defer cancel()
	initiatorDone := make(chan error, 1)
	go func() {
		_, err := verifier.Verify(initiator, token)
		initiatorDone <- err
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("refresh did not start")
	}
	results := make(chan error, 2)
	for range 2 {
		ctx := &observedWaitContext{Context: context.Background(), waiting: make(chan struct{})}
		go func() {
			user, err := verifier.Verify(ctx, token)
			if err == nil && user != "alice" {
				err = errors.New("unexpected user")
			}
			results <- err
		}()
		select {
		case <-ctx.waiting:
		case <-time.After(time.Second):
			t.Fatal("caller did not wait for refresh")
		}
	}
	cancel()
	select {
	case err := <-initiatorDone:
		if err == nil {
			t.Error("canceled initiator accepted")
		}
	case <-time.After(time.Second):
		t.Fatal("canceled initiator did not return promptly")
	}
	for range 2 {
		select {
		case err := <-results:
			t.Fatalf("active waiter returned before JWKS response: %v", err)
		default:
		}
	}
	releaseServer()
	for range 2 {
		select {
		case err := <-results:
			if err != nil {
				t.Errorf("active waiter failed after initiator cancellation: %v", err)
			}
		case <-time.After(time.Second):
			t.Error("active waiter did not complete")
		}
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("got %d JWKS requests, want 1", got)
	}
}

func TestJWKSAbandonedRefreshIsThrottledAndRecovers(t *testing.T) {
	key := newTestKey(t)
	started := make(chan struct{}, 2)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if requests.Add(1) <= 2 {
			started <- struct{}{}
			<-request.Context().Done()
			return
		}
		json.NewEncoder(writer).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "key"}}})
	}))
	defer server.Close()
	verifier, err := NewVerifier(Config{Issuer: "issuer", Audience: "api", JWKSURL: server.URL, Algorithm: "RS256", Scope: "read", AccessTokenType: "at+jwt", UserClaim: "kind", UserClaimValue: "user", CacheTTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	claims := map[string]any{"iss": "issuer", "aud": "api", "sub": "alice", "exp": time.Now().Add(time.Hour).Unix(), "scope": "read", "kind": "user"}
	token := signTestToken(t, key, "key", "at+jwt", claims)
	for attempt := int32(1); attempt <= 2; attempt++ {
		ctx, cancel := context.WithCancel(context.Background())
		result := make(chan error, 1)
		go func() {
			_, err := verifier.Verify(ctx, token)
			result <- err
		}()
		select {
		case <-started:
		case <-time.After(time.Second):
			cancel()
			t.Fatal("refresh did not start")
		}
		cancel()
		select {
		case err := <-result:
			if err == nil {
				t.Fatal("canceled caller accepted")
			}
		case <-time.After(time.Second):
			t.Fatal("canceled caller did not return")
		}
		for range 3 {
			if user, err := verifier.Verify(context.Background(), token); err == nil || user != "" {
				t.Errorf("verification accepted during abandoned-refresh cooldown: %q, %v", user, err)
			}
		}
		if got := requests.Load(); got != attempt {
			t.Fatalf("abandoned refresh caused %d requests during cooldown, want %d", got, attempt)
		}
		time.Sleep(1100 * time.Millisecond)
	}
	if user, err := verifier.Verify(context.Background(), token); err != nil || user != "alice" {
		t.Fatalf("verification did not recover after abandoned refresh: %q, %v", user, err)
	}
	if got := requests.Load(); got != 3 {
		t.Errorf("got %d JWKS requests, want 3", got)
	}
}

func TestJWKSUnknownKeyThrottleSurvivesCacheExpiry(t *testing.T) {
	key := newTestKey(t)
	rotatedKey := newTestKey(t)
	var requests atomic.Int32
	var rotated atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		keys := []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "known"}}
		if rotated.Load() {
			keys = append(keys, jose.JSONWebKey{Key: &rotatedKey.PublicKey, KeyID: "unknown"})
		}
		json.NewEncoder(writer).Encode(jose.JSONWebKeySet{Keys: keys})
	}))
	defer server.Close()
	verifier, err := NewVerifier(Config{Issuer: "issuer", Audience: "api", JWKSURL: server.URL, Algorithm: "RS256", Scope: "read", AccessTokenType: "at+jwt", UserClaim: "kind", UserClaimValue: "user", CacheTTL: 20 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	claims := map[string]any{"iss": "issuer", "aud": "api", "sub": "alice", "exp": time.Now().Add(time.Hour).Unix(), "scope": "read", "kind": "user"}
	unknown := signTestToken(t, key, "unknown", "at+jwt", claims)
	known := signTestToken(t, key, "known", "at+jwt", claims)
	if user, err := verifier.Verify(context.Background(), unknown); err == nil || user != "" {
		t.Fatalf("unknown key accepted: %q, %v", user, err)
	}
	time.Sleep(40 * time.Millisecond)
	for range 3 {
		if user, err := verifier.Verify(context.Background(), unknown); err == nil || user != "" {
			t.Errorf("unknown key accepted after cache expiry: %q, %v", user, err)
		}
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("unknown key caused %d requests after cache expiry, want 1", got)
	}
	if user, err := verifier.Verify(context.Background(), known); err != nil || user != "alice" {
		t.Fatalf("expired known key did not refresh: %q, %v", user, err)
	}
	if got := requests.Load(); got != 2 {
		t.Errorf("known key caused %d requests, want 2", got)
	}
	rotated.Store(true)
	rotatedToken := signTestToken(t, rotatedKey, "unknown", "at+jwt", claims)
	time.Sleep(40 * time.Millisecond)
	if user, err := verifier.Verify(context.Background(), rotatedToken); err == nil || user != "" {
		t.Fatalf("rotated key accepted before cooldown ended: %q, %v", user, err)
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("unknown key caused %d requests during cooldown, want 2", got)
	}
	time.Sleep(1100 * time.Millisecond)
	if user, err := verifier.Verify(context.Background(), rotatedToken); err != nil || user != "alice" {
		t.Fatalf("rotated key not accepted after cooldown: %q, %v", user, err)
	}
	if got := requests.Load(); got != 3 {
		t.Errorf("rotation caused %d requests, want 3", got)
	}
}

func TestJWKSTimeoutFailsClosed(t *testing.T) {
	key := newTestKey(t)
	canceled := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		<-request.Context().Done()
		close(canceled)
	}))
	defer server.Close()
	verifier, err := NewVerifier(Config{Issuer: "issuer", Audience: "api", JWKSURL: server.URL, Algorithm: "RS256", Scope: "read", AccessTokenType: "at+jwt", UserClaim: "kind", UserClaimValue: "user", CacheTTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	verifier.client.Timeout = 100 * time.Millisecond
	claims := map[string]any{"iss": "issuer", "aud": "api", "sub": "alice", "exp": time.Now().Add(time.Hour).Unix(), "scope": "read", "kind": "user"}
	token := signTestToken(t, key, "key", "at+jwt", claims)
	if user, err := verifier.Verify(context.Background(), token); err == nil || user != "" {
		t.Fatalf("verification accepted timed-out JWKS: %q, %v", user, err)
	}
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Error("network timeout did not cancel JWKS request")
	}
}

func TestJWKSRedirectOriginNormalization(t *testing.T) {
	verifier, err := NewVerifier(Config{Issuer: "issuer", Audience: "api", JWKSURL: "https://example.com/jwks", Algorithm: "RS256", Scope: "read", AccessTokenType: "at+jwt", UserClaim: "kind", UserClaimValue: "user", CacheTTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		origin string
		target string
		want   bool
	}{
		{"https implicit to explicit", "https://example.com/jwks", "https://EXAMPLE.com:443/keys", true},
		{"https explicit to implicit", "https://example.com:443/jwks", "https://example.com/keys", true},
		{"http implicit to explicit", "http://localhost/jwks", "http://LOCALHOST:80/keys", true},
		{"http explicit to implicit", "http://localhost:80/jwks", "http://localhost/keys", true},
		{"different port", "https://example.com/jwks", "https://example.com:444/keys", false},
		{"different host", "https://example.com/jwks", "https://other.example.com:443/keys", false},
		{"downgrade same host and port", "https://127.0.0.1:80/jwks", "http://127.0.0.1:80/keys", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			origin, err := url.Parse(test.origin)
			if err != nil {
				t.Fatal(err)
			}
			target, err := url.Parse(test.target)
			if err != nil {
				t.Fatal(err)
			}
			err = verifier.client.CheckRedirect(&http.Request{URL: target}, []*http.Request{{URL: origin}})
			if (err == nil) != test.want {
				t.Fatalf("redirect from %s to %s: %v, want allowed %t", test.origin, test.target, err, test.want)
			}
		})
	}
}

func TestJWKSKeyOperations(t *testing.T) {
	key := newTestKey(t)
	claims := map[string]any{"iss": "issuer", "aud": "api", "sub": "alice", "exp": time.Now().Add(time.Hour).Unix(), "scope": "read", "kind": "user"}
	token := signTestToken(t, key, "key", "at+jwt", claims)
	for _, test := range []struct {
		name    string
		ops     any
		present bool
		use     string
		alg     string
		want    bool
	}{
		{name: "absent", use: "sig", alg: "RS256", want: true},
		{name: "verify", ops: []string{"verify"}, present: true, use: "sig", alg: "RS256", want: true},
		{name: "sign only", ops: []string{"sign"}, present: true},
		{name: "verify and sign", ops: []string{"verify", "sign"}, present: true},
		{name: "empty", ops: []string{}, present: true},
		{name: "null", present: true},
		{name: "wrong type", ops: "verify", present: true},
		{name: "encryption use", ops: []string{"verify"}, present: true, use: "enc"},
		{name: "wrong algorithm", ops: []string{"verify"}, present: true, alg: "RS512"},
	} {
		t.Run(test.name, func(t *testing.T) {
			encoded, err := json.Marshal(jose.JSONWebKey{Key: &key.PublicKey, KeyID: "key", Use: test.use, Algorithm: test.alg})
			if err != nil {
				t.Fatal(err)
			}
			var jwk map[string]any
			if err := json.Unmarshal(encoded, &jwk); err != nil {
				t.Fatal(err)
			}
			if test.present {
				jwk["key_ops"] = test.ops
			}
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				json.NewEncoder(writer).Encode(map[string]any{"keys": []any{jwk}})
			}))
			defer server.Close()
			verifier, err := NewVerifier(Config{Issuer: "issuer", Audience: "api", JWKSURL: server.URL, Algorithm: "RS256", Scope: "read", AccessTokenType: "at+jwt", UserClaim: "kind", UserClaimValue: "user", CacheTTL: time.Minute})
			if err != nil {
				t.Fatal(err)
			}
			user, err := verifier.Verify(context.Background(), token)
			if test.want && (err != nil || user != "alice") {
				t.Fatalf("expected verified user: %q, %v", user, err)
			}
			if !test.want && (err == nil || user != "") {
				t.Fatalf("disallowed key accepted: %q, %v", user, err)
			}
		})
	}
}

func TestJWKSRedirectTrustBoundary(t *testing.T) {
	key := newTestKey(t)
	claims := map[string]any{"iss": "issuer", "aud": "api", "sub": "alice", "exp": time.Now().Add(time.Hour).Unix(), "scope": "read", "kind": "user"}
	token := signTestToken(t, key, "key", "at+jwt", claims)
	var targetRequests atomic.Int32
	targetHandler := http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		targetRequests.Add(1)
		json.NewEncoder(writer).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "key"}}})
	})
	otherHost := httptest.NewTLSServer(targetHandler)
	defer otherHost.Close()
	downgrade := httptest.NewServer(targetHandler)
	defer downgrade.Close()
	source := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/same":
			http.Redirect(writer, request, "/jwks", http.StatusFound)
		case "/other":
			http.Redirect(writer, request, otherHost.URL, http.StatusFound)
		case "/hostname":
			http.Redirect(writer, request, "https://"+strings.Replace(request.Host, "127.0.0.1", "localhost", 1)+"/jwks", http.StatusFound)
		case "/downgrade":
			http.Redirect(writer, request, downgrade.URL, http.StatusFound)
		case "/jwks":
			json.NewEncoder(writer).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "key"}}})
		}
	}))
	defer source.Close()
	for _, test := range []struct {
		path string
		want bool
	}{{"/same", true}, {"/other", false}, {"/hostname", false}, {"/downgrade", false}} {
		t.Run(test.path, func(t *testing.T) {
			verifier, err := NewVerifier(Config{Issuer: "issuer", Audience: "api", JWKSURL: source.URL + test.path, Algorithm: "RS256", Scope: "read", AccessTokenType: "at+jwt", UserClaim: "kind", UserClaimValue: "user", CacheTTL: time.Minute})
			if err != nil {
				t.Fatal(err)
			}
			verifier.client.Transport = source.Client().Transport
			user, err := verifier.Verify(context.Background(), token)
			if test.want && (err != nil || user != "alice") {
				t.Fatalf("same-origin redirect rejected: %q, %v", user, err)
			}
			if !test.want && (err == nil || user != "") {
				t.Fatalf("untrusted redirect accepted: %q, %v", user, err)
			}
		})
	}
	if got := targetRequests.Load(); got != 0 {
		t.Errorf("untrusted redirect targets received %d requests", got)
	}
}

func TestMiddleware(t *testing.T) {
	var logs bytes.Buffer
	previousOutput := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previousOutput)
	verifier := &stubVerifier{}
	handler := Middleware(verifier, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		user, ok := UserID(request.Context())
		if !ok || user != "alice" {
			t.Errorf("missing verified user: %q, %v", user, ok)
		}
		writer.WriteHeader(http.StatusNoContent)
	}))
	for _, test := range []struct {
		header string
		status int
	}{
		{"", http.StatusUnauthorized}, {"Basic secret-token", http.StatusUnauthorized},
		{"Bearer", http.StatusUnauthorized}, {"Bearer ", http.StatusUnauthorized},
		{"Bearer secret-token extra", http.StatusUnauthorized}, {"Bearer invalid-secret-token", http.StatusUnauthorized},
		{"Bearer valid-secret-token", http.StatusNoContent},
	} {
		t.Run(test.header, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/", nil)
			if test.header != "" {
				request.Header.Set("Authorization", test.header)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != test.status {
				t.Fatalf("status %d, want %d", response.Code, test.status)
			}
			if strings.Contains(response.Body.String(), "secret-token") || strings.Contains(response.Header().Get("WWW-Authenticate"), "secret-token") {
				t.Fatal("response leaks token")
			}
		})
	}
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Add("Authorization", "Bearer valid-secret-token")
	request.Header.Add("Authorization", "Bearer invalid-secret-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("multiple authorization headers accepted: %d", response.Code)
	}
	if strings.Contains(logs.String(), "secret-token") {
		t.Fatal("logs contain token")
	}
	if _, ok := UserID(context.Background()); ok {
		t.Fatal("unauthenticated context contains identity")
	}
}

type stubVerifier struct{}

func (*stubVerifier) Verify(ctx context.Context, raw string) (domain.UserID, error) {
	if raw != "valid-secret-token" {
		return "", errors.New("bad token: " + raw)
	}
	return "alice", nil
}
