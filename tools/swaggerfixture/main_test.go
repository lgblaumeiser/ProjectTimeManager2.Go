package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFixtureRoutes(t *testing.T) {
	handler, cleanup, err := newFixture()
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	for _, prefix := range []string{"", "/prefix"} {
		for _, test := range []struct {
			path   string
			token  string
			status int
		}{
			{"/docs", "", http.StatusOK},
			{"/activities", "", http.StatusUnauthorized},
			{"/activities", "alice", http.StatusOK},
		} {
			request := httptest.NewRequest(http.MethodGet, prefix+test.path, nil)
			if test.token != "" {
				request.Header.Set("Authorization", "Bearer "+test.token)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != test.status {
				t.Errorf("GET %s%s = %d, want %d", prefix, test.path, response.Code, test.status)
			}
		}
	}
}
