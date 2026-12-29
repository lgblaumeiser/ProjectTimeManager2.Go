package auth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/domain"
)

type Verifier interface {
	Verify(ctx context.Context, raw string) (domain.UserID, error)
}

type Config struct {
	Issuer          string
	Audience        string
	JWKSURL         string
	Algorithm       string
	Scope           string
	AccessTokenType string
	UserClaim       string
	UserClaimValue  string
	CacheTTL        time.Duration
}

type JWTVerifier struct {
	config             Config
	client             *http.Client
	mutex              sync.Mutex
	keys               jose.JSONWebKeySet
	expires            time.Time
	lastUnknownRefresh time.Time
	lastFailedRefresh  time.Time
	refreshing         *jwksRefresh
}

type jwksRefresh struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	keys    jose.JSONWebKeySet
}

var errInvalidToken = errors.New("invalid access token")

func NewVerifier(config Config) (*JWTVerifier, error) {
	if config.Issuer == "" || config.Audience == "" || config.Scope == "" || len(strings.Fields(config.Scope)) != 1 ||
		config.AccessTokenType != "at+jwt" || !validUserClaim(config.UserClaim) || config.UserClaimValue == "" ||
		config.CacheTTL <= 0 || config.CacheTTL > 24*time.Hour || !safeJWKSURL(config.JWKSURL) {
		return nil, errors.New("invalid authentication configuration")
	}
	switch jose.SignatureAlgorithm(config.Algorithm) {
	case jose.RS256, jose.RS384, jose.RS512, jose.PS256, jose.PS384, jose.PS512, jose.ES256, jose.ES384, jose.ES512, jose.EdDSA:
	default:
		return nil, errors.New("invalid authentication configuration")
	}
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(request *http.Request, via []*http.Request) error {
		if len(via) >= 3 || !safeJWKSURL(request.URL.String()) || request.URL.Scheme != via[0].URL.Scheme || !strings.EqualFold(request.URL.Hostname(), via[0].URL.Hostname()) || effectivePort(request.URL) != effectivePort(via[0].URL) {
			return errors.New("invalid JWKS redirect")
		}
		return nil
	}}
	return &JWTVerifier{config: config, client: client}, nil
}

func validUserClaim(name string) bool {
	if name == "" || name != strings.TrimSpace(name) {
		return false
	}
	switch name {
	case "iss", "sub", "aud", "exp", "nbf", "iat", "jti", "scope", "scp", "client_id", "azp", "auth_time", "nonce", "sid", "cnf":
		return false
	default:
		return true
	}
}

func safeJWKSURL(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() == "" || parsed.User != nil || parsed.Fragment != "" {
		return false
	}
	if parsed.Scheme == "https" {
		return true
	}
	ip := net.ParseIP(parsed.Hostname())
	return parsed.Scheme == "http" && (strings.EqualFold(parsed.Hostname(), "localhost") || (ip != nil && ip.IsLoopback()))
}

func effectivePort(address *url.URL) string {
	if port := address.Port(); port != "" {
		return port
	}
	if address.Scheme == "https" {
		return "443"
	}
	return "80"
}

func (verifier *JWTVerifier) Verify(ctx context.Context, raw string) (domain.UserID, error) {
	if len(raw) == 0 || len(raw) > 16*1024 {
		return "", errInvalidToken
	}
	token, err := jwt.ParseSigned(raw, []jose.SignatureAlgorithm{jose.SignatureAlgorithm(verifier.config.Algorithm)})
	if err != nil || len(token.Headers) != 1 || token.Headers[0].KeyID == "" || token.Headers[0].ExtraHeaders[jose.HeaderType] != verifier.config.AccessTokenType {
		return "", errInvalidToken
	}
	keys, err := verifier.keysFor(ctx, token.Headers[0].KeyID)
	if err != nil {
		return "", errInvalidToken
	}
	for _, key := range keys {
		var claims jwt.Claims
		var extra map[string]any
		if err := token.Claims(key.Key, &claims, &extra); err != nil {
			continue
		}
		now := time.Now()
		if claims.Expiry == nil || !now.Before(claims.Expiry.Time()) || strings.TrimSpace(claims.Subject) == "" || claims.Subject != strings.TrimSpace(claims.Subject) || strings.HasPrefix(claims.Subject, "client-") ||
			claims.ValidateWithLeeway(jwt.Expected{Issuer: verifier.config.Issuer, AnyAudience: jwt.Audience{verifier.config.Audience}, Time: now}, 0) != nil ||
			extra[verifier.config.UserClaim] != verifier.config.UserClaimValue {
			return "", errInvalidToken
		}
		scope, ok := extra["scope"].(string)
		if !ok || !containsScope(scope, verifier.config.Scope) {
			return "", errInvalidToken
		}
		return domain.UserID(claims.Subject), nil
	}
	return "", errInvalidToken
}

func containsScope(scopes, required string) bool {
	for _, scope := range strings.Fields(scopes) {
		if scope == required {
			return true
		}
	}
	return false
}

func (verifier *JWTVerifier) keysFor(ctx context.Context, keyID string) ([]jose.JSONWebKey, error) {
	if ctx.Err() != nil {
		return nil, errInvalidToken
	}
	verifier.mutex.Lock()
	now := time.Now()
	fresh := now.Before(verifier.expires)
	keys := verifier.keys.Key(keyID)
	if fresh {
		if len(keys) > 0 {
			verifier.mutex.Unlock()
			return keys, nil
		}
	}
	refreshing := verifier.refreshing
	if refreshing == nil {
		if now.Sub(verifier.lastFailedRefresh) < time.Second || (len(keys) == 0 && now.Sub(verifier.lastUnknownRefresh) < time.Second) {
			verifier.mutex.Unlock()
			return nil, errInvalidToken
		}
		refreshCtx, cancel := context.WithCancel(context.Background())
		refreshing = &jwksRefresh{done: make(chan struct{}), cancel: cancel}
		verifier.refreshing = refreshing
		go verifier.refreshKeys(refreshCtx, refreshing, keyID)
	}
	refreshing.waiters++
	verifier.mutex.Unlock()
	select {
	case <-ctx.Done():
		verifier.mutex.Lock()
		refreshing.waiters--
		if refreshing.waiters == 0 && verifier.refreshing == refreshing {
			verifier.refreshing = nil
			verifier.lastFailedRefresh = time.Now()
			refreshing.cancel()
		}
		verifier.mutex.Unlock()
		return nil, errInvalidToken
	case <-refreshing.done:
		if ctx.Err() != nil {
			return nil, errInvalidToken
		}
		keys := refreshing.keys.Key(keyID)
		if len(keys) == 0 {
			return nil, errInvalidToken
		}
		return keys, nil
	}
}

func (verifier *JWTVerifier) refreshKeys(ctx context.Context, refreshing *jwksRefresh, keyID string) {
	defer refreshing.cancel()
	trusted, err := verifier.fetchKeys(ctx)
	verifier.mutex.Lock()
	defer verifier.mutex.Unlock()
	if verifier.refreshing == refreshing {
		if err != nil {
			verifier.lastFailedRefresh = time.Now()
		} else {
			verifier.keys = trusted
			refreshing.keys = trusted
			verifier.expires = time.Now().Add(verifier.config.CacheTTL)
			verifier.lastFailedRefresh = time.Time{}
			if len(trusted.Key(keyID)) == 0 {
				verifier.lastUnknownRefresh = time.Now()
			}
		}
		verifier.refreshing = nil
	}
	close(refreshing.done)
}

func (verifier *JWTVerifier) fetchKeys(ctx context.Context) (jose.JSONWebKeySet, error) {
	var trusted jose.JSONWebKeySet
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, verifier.config.JWKSURL, nil)
	if err != nil {
		return trusted, errInvalidToken
	}
	response, err := verifier.client.Do(request)
	if err != nil {
		return trusted, errInvalidToken
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return trusted, errInvalidToken
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 1024*1024+1))
	if err != nil || len(data) > 1024*1024 {
		return trusted, errInvalidToken
	}
	var keySet jose.JSONWebKeySet
	if json.Unmarshal(data, &keySet) != nil || len(keySet.Keys) == 0 {
		return trusted, errInvalidToken
	}
	var rawSet struct {
		Keys []map[string]json.RawMessage `json:"keys"`
	}
	if json.Unmarshal(data, &rawSet) != nil || len(rawSet.Keys) != len(keySet.Keys) {
		return trusted, errInvalidToken
	}
	for index, key := range keySet.Keys {
		if key.KeyID != "" && key.Valid() && key.IsPublic() && (key.Use == "" || key.Use == "sig") && (key.Algorithm == "" || key.Algorithm == verifier.config.Algorithm) && validKeyOperations(rawSet.Keys[index]) {
			trusted.Keys = append(trusted.Keys, key)
		}
	}
	if len(trusted.Keys) == 0 {
		return trusted, errInvalidToken
	}
	return trusted, nil
}

func validKeyOperations(key map[string]json.RawMessage) bool {
	raw, present := key["key_ops"]
	if !present {
		return true
	}
	var operations []string
	if json.Unmarshal(raw, &operations) != nil || len(operations) != 1 {
		return false
	}
	return operations[0] == "verify"
}
