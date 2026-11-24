package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestLivenessEndpoints checks that /alive and /health answer like OBP-API's, without logging in and without touching any dependency.
func TestLivenessEndpoints(t *testing.T) {
	// An empty App is enough: these handlers must not need configuration, OBP-API or Stripe.
	handler := (&App{}).routes()
	cases := map[string]string{
		"/alive":  "true",
		"/health": `{"status":"ok"}`,
	}
	for path, wantBody := range cases {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusOK {
			t.Errorf("GET %s answered %d, want 200", path, recorder.Code)
		}
		if contentType := recorder.Header().Get("Content-Type"); contentType != "application/json" {
			t.Errorf("GET %s Content-Type = %q, want application/json", path, contentType)
		}
		if cacheControl := recorder.Header().Get("Cache-Control"); cacheControl != "no-store" {
			t.Errorf("GET %s Cache-Control = %q, want no-store", path, cacheControl)
		}
		if gotBody := recorder.Body.String(); gotBody != wantBody {
			t.Errorf("GET %s body = %q, want %q", path, gotBody, wantBody)
		}
	}
}
