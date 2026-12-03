package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeOBPRoles is an OBP-API that allows the token "senti" every Role, knows "stranger" but gives it no Role, and refuses any other token. It counts the Role checks it answers.
func fakeOBPRoles(t *testing.T, checks *int32) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		atomic.AddInt32(checks, 1)
		if !strings.HasPrefix(request.URL.Path, "/obp/v7.0.0/banks/SYS/my/roles/") {
			http.NotFound(writer, request)
			return
		}
		switch request.Header.Get("Authorization") {
		case "Bearer senti":
			_, _ = writer.Write([]byte(`{"allowed": true}`))
		case "Bearer stranger":
			_, _ = writer.Write([]byte(`{"allowed": false}`))
		default:
			writer.WriteHeader(http.StatusUnauthorized)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// monitoredApp is an App whose OBP-API is apiHost, serving only its routes, with a fresh Monitor.
func monitoredApp(t *testing.T, apiHost string) http.Handler {
	t.Helper()
	monitor = newMonitor()
	app := &App{config: &Config{APIHost: apiHost}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /monitoring/log-cache/{level}", app.handleLogCache)
	mux.HandleFunc("GET /monitoring/telemetry", app.handleTelemetry)
	mux.HandleFunc("GET /checkout/{product}", func(writer http.ResponseWriter, request *http.Request) {})
	return timeRequests(mux)
}

// get makes one request as the holder of token ("" for none) and decodes the JSON answer.
func get(t *testing.T, handler http.Handler, path string, token string) (int, map[string]any) {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	body := map[string]any{}
	_ = json.Unmarshal(recorder.Body.Bytes(), &body)
	return recorder.Code, body
}

func TestTheLogCacheKeepsLinesByTheLevelTheirPrefixNames(t *testing.T) {
	var checks int32
	handler := monitoredApp(t, fakeOBPRoles(t, &checks).URL)
	writer := logCacheWriter{monitor: monitor}
	_, _ = writer.Write([]byte("2026/12/03 11:22:33 INFO: listening\n"))
	_, _ = writer.Write([]byte("2026/12/03 11:22:34 WARNING: sync: OBP-API answered 503\n"))
	_, _ = writer.Write([]byte("2026/12/03 11:22:35 reading .env: no such file\n"))
	status, body := get(t, handler, "/monitoring/log-cache/warning", "senti")
	entries := body["entries"].([]any)
	if status != http.StatusOK || len(entries) != 1 || entries[0].(map[string]any)["message"] != "2026/12/03 11:22:34 WARNING: sync: OBP-API answered 503" {
		t.Fatalf("warning lines: %d %v", status, body)
	}
	_, body = get(t, handler, "/monitoring/log-cache/all?limit=2", "senti")
	entries = body["entries"].([]any)
	// Newest first; a line without a prefix is kept as info
	if len(entries) != 2 || entries[0].(map[string]any)["level"] != "INFO" || !strings.Contains(entries[0].(map[string]any)["message"].(string), "reading .env") {
		t.Fatalf("every level: %v", body)
	}
}

func TestOnlyATokenWithTheRoleMayReadTheMonitoringEndpoints(t *testing.T) {
	var checks int32
	handler := monitoredApp(t, fakeOBPRoles(t, &checks).URL)
	if status, _ := get(t, handler, "/monitoring/telemetry", ""); status != http.StatusUnauthorized {
		t.Fatalf("no token: %d", status)
	}
	if status, _ := get(t, handler, "/monitoring/telemetry", "made-up"); status != http.StatusUnauthorized {
		t.Fatalf("a token OBP-API refuses: %d", status)
	}
	if status, body := get(t, handler, "/monitoring/log-cache/error", "stranger"); status != http.StatusForbidden || !strings.Contains(body["error"].(string), "CanGetSystemLogCacheError, CanGetSystemLogCacheAll") {
		t.Fatalf("a token without the Role: %d %v", status, body)
	}
	if status, _ := get(t, handler, "/monitoring/log-cache/loud", "senti"); status != http.StatusNotFound {
		t.Fatalf("an unknown level: %d", status)
	}
	before := atomic.LoadInt32(&checks)
	get(t, handler, "/monitoring/telemetry", "senti")
	get(t, handler, "/monitoring/telemetry", "senti")
	if after := atomic.LoadInt32(&checks); after-before != 1 {
		t.Fatalf("OBP-API's answer should be kept for a minute, but it was asked %d times", after-before)
	}
}

func TestTelemetryTimesRequestsByTheirRoutePattern(t *testing.T) {
	var checks int32
	handler := monitoredApp(t, fakeOBPRoles(t, &checks).URL)
	get(t, handler, "/checkout/gold", "")
	get(t, handler, "/checkout/silver", "")
	get(t, handler, "/nowhere", "")
	_, body := get(t, handler, "/monitoring/telemetry?name_prefix=stripe.", "senti")
	meters := body["meters"].([]any)
	routes := map[string]float64{}
	for _, meter := range meters {
		tags := meter.(map[string]any)["tags"].(map[string]any)
		routes[tags["route"].(string)+" "+tags["status"].(string)] = meter.(map[string]any)["measurements"].(map[string]any)["count"].(float64)
	}
	if routes["GET /checkout/{product} 2xx"] != 2 || routes["unmatched 4xx"] != 1 {
		t.Fatalf("timers: %v", routes)
	}
	if body["api_instance_id"] == "" || !strings.HasPrefix(body["api_instance_id"].(string), "obp-stripe_") {
		t.Fatalf("instance id: %v", body["api_instance_id"])
	}
}

func TestALongLineIsCutAtTheStartOfACharacter(t *testing.T) {
	monitor = newMonitor()
	monitor.recordLine("info", strings.Repeat("a", monitoringMaxMessageLength-1)+"é and more", time.Now())
	kept := monitor.logTail("info", -1, 0)[0].Message
	if len(kept) != monitoringMaxMessageLength-1 || !strings.HasSuffix(kept, "a") {
		t.Fatalf("kept %d bytes ending %q", len(kept), kept[len(kept)-3:])
	}
}

func TestCallsToOBPAPIAreTimedByOutcome(t *testing.T) {
	monitor = newMonitor()
	obpAPI := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/obp/v6.0.0/banks" {
			_, _ = writer.Write([]byte(`{"banks": []}`))
			return
		}
		writer.WriteHeader(http.StatusServiceUnavailable)
	}))
	client := newOBPClient(&Config{APIHost: obpAPI.URL})
	_ = client.call(context.Background(), "t", http.MethodGet, "/obp/v6.0.0/banks", nil, nil)
	_ = client.call(context.Background(), "t", http.MethodGet, "/obp/v6.0.0/products", nil, nil)
	obpAPI.Close()
	_ = client.call(context.Background(), "t", http.MethodGet, "/obp/v6.0.0/banks", nil, nil)
	outcomes := map[string]float64{}
	for _, meter := range monitor.telemetryReport("stripe.obp_api.").Meters {
		outcomes[meter.Tags["outcome"]] = meter.Measurements["count"]
	}
	if outcomes["2xx"] != 1 || outcomes["5xx"] != 1 || outcomes["network_error"] != 1 {
		t.Fatalf("outcomes: %v", outcomes)
	}
}

func TestTheStatusPageListsTheMonitoringEndpointsAndTheirRoles(t *testing.T) {
	endpoints := monitoringEndpoints()
	listed := map[string]string{}
	for _, endpoint := range endpoints {
		listed[endpoint.Path] = endpoint.Roles
	}
	if len(endpoints) != 7 || listed["/monitoring/log-cache/warning"] != "CanGetSystemLogCacheWarning or CanGetSystemLogCacheAll" ||
		listed["/monitoring/log-cache/all"] != "CanGetSystemLogCacheAll" || listed["/monitoring/telemetry"] != "CanGetTelemetry" {
		t.Fatalf("listed: %v", listed)
	}
}

func TestTheStatusPageShowsTheMonitoringSection(t *testing.T) {
	pages, err := parsePages()
	if err != nil {
		t.Fatal(err)
	}
	var page strings.Builder
	data := StatusPage{OK: true, Version: "test", Monitoring: monitoringEndpoints()}
	if err := pages["status"].ExecuteTemplate(&page, "layout.html", data); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page.String(), "<h2>Monitoring</h2>") || !strings.Contains(page.String(), "GET /monitoring/telemetry") {
		t.Fatalf("the status page has no Monitoring section")
	}
}
