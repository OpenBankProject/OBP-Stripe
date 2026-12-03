package main

// This app's log cache and Telemetry, for a monitor such as Senti, in the shape OBP-API and the other OBP apps serve them.
//
// GET /monitoring/log-cache/LEVEL (LEVEL one of trace, debug, info, warning, error, all) returns the app's recent log lines, newest first, as {"entries": [{"level", "message", "timestamp"}]}. GET /monitoring/telemetry returns how the app is running, in the shape of OBP-API's GET /obp/v7.0.0/management/telemetry. Both are guarded by the Roles OBP-API's own log cache and Telemetry endpoints need: the caller sends an OBP-API token as a Bearer header, and OBP-API says, through GET /obp/v7.0.0/banks/SYS/my/roles/ROLE_NAME, whether that token may use the Role.
//
// The log lines are those the standard log package writes (`2026/12/03 11:22:33 WARNING: ...`), kept as they are and still written to standard error. A line's level comes from its prefix (INFO:, WARNING:, ERROR:); a line without one is kept as info. Like OBP-API's Telemetry, nothing here records who made a call.

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var monitoringLogLevels = []string{"trace", "debug", "info", "warning", "error"}

const (
	monitoringMaxPerLevel      = 1000
	monitoringMaxMessageLength = 4000
	monitoringRoleCheckTTL     = time.Minute
	monitoringMaxCachedChecks  = 1000
	monitoringMeterPrefix      = "stripe"
	monitoringRoleCheckTimeout = 10 * time.Second
)

// LogEntry is one kept log line, as the log cache endpoint returns it.
type LogEntry struct {
	Level     string `json:"level"`
	Message   string `json:"message"`
	Timestamp int64  `json:"timestamp"`
}

// requestTimer counts one kind of timed event (an HTTP request, a call to OBP-API) under its name and tags.
type requestTimer struct {
	name  string
	tags  map[string]string
	count int64
	total float64
	max   float64
}

// roleCheck is OBP-API's answer about one token and set of Roles, and when it was given.
type roleCheck struct {
	result  string
	checked time.Time
}

// Monitor keeps the log lines, request timings and Role checks of this process.
type Monitor struct {
	mutex      sync.Mutex
	byLevel    map[string][]LogEntry
	everyLevel []LogEntry
	timers     map[string]*requestTimer
	roleChecks map[string]roleCheck
	instanceID string
	gitCommit  string
	started    time.Time
	httpClient *http.Client
}

// monitor is the process's one Monitor: the log package writes to it from anywhere.
var monitor = newMonitor()

// newMonitor makes an empty Monitor, named for this run and the commit it was built from.
func newMonitor() *Monitor {
	randomBytes := make([]byte, 16)
	_, _ = rand.Read(randomBytes)
	return &Monitor{
		byLevel:    map[string][]LogEntry{},
		timers:     map[string]*requestTimer{},
		roleChecks: map[string]roleCheck{},
		instanceID: "obp-stripe_" + hex.EncodeToString(randomBytes),
		gitCommit:  buildCommit(),
		started:    time.Now(),
		httpClient: &http.Client{Timeout: monitoringRoleCheckTimeout},
	}
}

// buildCommit is the commit this binary was built from: GIT_COMMIT, which a container build sets, or else what Go recorded when it was built in a git checkout.
func buildCommit() string {
	if commit := strings.TrimSpace(os.Getenv("GIT_COMMIT")); commit != "" {
		return commit
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				return setting.Value
			}
		}
	}
	return ""
}

// startMonitoring keeps every line the log package writes from now on, as well as writing it to standard error as before.
func startMonitoring() {
	log.SetOutput(io.MultiWriter(os.Stderr, logCacheWriter{monitor: monitor}))
}

// logCacheWriter keeps what the log package writes. The log package writes each line with one call.
type logCacheWriter struct {
	monitor *Monitor
}

// Write keeps one or more log lines, each at the level its prefix names.
func (writer logCacheWriter) Write(written []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimRight(string(written), "\n"), "\n") {
		if strings.TrimSpace(line) != "" {
			writer.monitor.recordLine(levelOfLine(line), line, time.Now())
		}
	}
	return len(written), nil
}

// lineLevels maps the prefix a line starts with, after the log package's date and time, to its log cache level.
var lineLevels = map[string]string{
	"ERROR:": "error", "FATAL:": "error", "WARNING:": "warning", "WARN:": "warning",
	"INFO:": "info", "DEBUG:": "debug", "TRACE:": "trace",
}

// levelOfLine is the log cache level of a line: the third word, after the date and time the log package writes first, names it. A line without a known prefix is info.
func levelOfLine(line string) string {
	words := strings.Fields(line)
	if len(words) >= 3 {
		if level, found := lineLevels[words[2]]; found {
			return level
		}
	}
	return "info"
}

// recordLine keeps one line at one level, newest first, at most monitoringMaxPerLevel of each.
func (monitor *Monitor) recordLine(level string, message string, at time.Time) {
	if len(message) > monitoringMaxMessageLength {
		cut := monitoringMaxMessageLength
		// Cut at the start of a character, never inside one
		for cut > 0 && (message[cut]&0xC0) == 0x80 {
			cut--
		}
		message = message[:cut]
	}
	entry := LogEntry{Level: strings.ToUpper(level), Message: message, Timestamp: at.UnixMilli()}
	monitor.mutex.Lock()
	defer monitor.mutex.Unlock()
	monitor.byLevel[level] = prepend(monitor.byLevel[level], entry, monitoringMaxPerLevel)
	monitor.everyLevel = prepend(monitor.everyLevel, entry, monitoringMaxPerLevel*len(monitoringLogLevels))
}

// prepend puts an entry first and drops the oldest beyond limit.
func prepend(entries []LogEntry, entry LogEntry, limit int) []LogEntry {
	entries = append([]LogEntry{entry}, entries...)
	if len(entries) > limit {
		entries = entries[:limit]
	}
	return entries
}

// logTail is the kept lines of one level, or of every level, newest first, from offset and at most limit of them (limit below 0 means all).
func (monitor *Monitor) logTail(level string, limit int, offset int) []LogEntry {
	monitor.mutex.Lock()
	defer monitor.mutex.Unlock()
	entries := monitor.everyLevel
	if level != "all" {
		entries = monitor.byLevel[level]
	}
	if offset > len(entries) {
		offset = len(entries)
	}
	end := len(entries)
	if limit >= 0 && offset+limit < end {
		end = offset + limit
	}
	tail := make([]LogEntry, end-offset)
	copy(tail, entries[offset:end])
	return tail
}

// recordRequest counts one HTTP request under its method, route and status class.
func (monitor *Monitor) recordRequest(method string, route string, status int, seconds float64) {
	monitor.recordTiming(monitoringMeterPrefix+".http.requests",
		map[string]string{"method": method, "route": route, "status": fmt.Sprintf("%dxx", status/100)}, seconds)
}

// recordOBPAPICall counts one call this app made to OBP-API by its outcome: the status class, or network_error when no response came (status 0).
func (monitor *Monitor) recordOBPAPICall(status int, seconds float64) {
	outcome := "network_error"
	if status > 0 {
		outcome = fmt.Sprintf("%dxx", status/100)
	}
	monitor.recordTiming(monitoringMeterPrefix+".obp_api.calls", map[string]string{"outcome": outcome}, seconds)
}

// recordTiming counts one timed event under its name and tags.
func (monitor *Monitor) recordTiming(name string, tags map[string]string, seconds float64) {
	key := meterSortKey(Meter{Name: name, Tags: tags})
	monitor.mutex.Lock()
	defer monitor.mutex.Unlock()
	timer, found := monitor.timers[key]
	if !found {
		timer = &requestTimer{name: name, tags: tags}
		monitor.timers[key] = timer
	}
	timer.count++
	timer.total += seconds
	if seconds > timer.max {
		timer.max = seconds
	}
}

// statusRecorder notes the status code a handler answers with.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

// WriteHeader notes the status and writes it.
func (recorder *statusRecorder) WriteHeader(status int) {
	recorder.status = status
	recorder.ResponseWriter.WriteHeader(status)
}

// timeRequests times every request by method, route pattern and status class. The route is the pattern the request matched (so ids in paths do not each become a meter), or unmatched.
func timeRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		started := time.Now()
		recorder := &statusRecorder{ResponseWriter: writer, status: http.StatusOK}
		next.ServeHTTP(recorder, request)
		route := request.Pattern
		if route == "" {
			route = "unmatched"
		}
		monitor.recordRequest(request.Method, route, recorder.status, time.Since(started).Seconds())
	})
}

// rssBytes is the process's resident memory, where /proc says it.
func rssBytes() (int64, bool) {
	statm, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return 0, false
	}
	fields := strings.Fields(string(statm))
	if len(fields) < 2 {
		return 0, false
	}
	pages, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		return 0, false
	}
	return pages * int64(os.Getpagesize()), true
}

// Meter is one Telemetry meter, in the shape of OBP-API's Telemetry.
type Meter struct {
	Name         string             `json:"name"`
	Type         string             `json:"type"`
	BaseUnit     string             `json:"base_unit"`
	Tags         map[string]string  `json:"tags"`
	Measurements map[string]float64 `json:"measurements"`
}

// TelemetryReport is how the app is running, in the shape of OBP-API's Telemetry.
type TelemetryReport struct {
	APIInstanceID string  `json:"api_instance_id"`
	GitCommit     string  `json:"git_commit"`
	Meters        []Meter `json:"meters"`
}

// telemetryReport is the request timings, uptime and memory, only the meters whose names start with namePrefix when it is given.
func (monitor *Monitor) telemetryReport(namePrefix string) TelemetryReport {
	monitor.mutex.Lock()
	meters := []Meter{}
	for _, timer := range monitor.timers {
		meters = append(meters, Meter{Name: timer.name, Type: "timer", BaseUnit: "seconds", Tags: timer.tags,
			Measurements: map[string]float64{"count": float64(timer.count), "total_time": timer.total, "max": timer.max}})
	}
	monitor.mutex.Unlock()
	meters = append(meters, Meter{Name: "process.uptime", Type: "gauge", BaseUnit: "seconds", Tags: map[string]string{},
		Measurements: map[string]float64{"value": time.Since(monitor.started).Seconds()}})
	if rss, ok := rssBytes(); ok {
		meters = append(meters, Meter{Name: "process.memory.rss", Type: "gauge", BaseUnit: "bytes", Tags: map[string]string{},
			Measurements: map[string]float64{"value": float64(rss)}})
	}
	kept := []Meter{}
	for _, meter := range meters {
		if namePrefix == "" || strings.HasPrefix(meter.Name, namePrefix) {
			kept = append(kept, meter)
		}
	}
	sort.Slice(kept, func(first, second int) bool { return meterSortKey(kept[first]) < meterSortKey(kept[second]) })
	return TelemetryReport{APIInstanceID: monitor.instanceID, GitCommit: monitor.gitCommit, Meters: kept}
}

// meterSortKey orders meters by name, then by their tags.
func meterSortKey(meter Meter) string {
	tagNames := make([]string, 0, len(meter.Tags))
	for tagName := range meter.Tags {
		tagNames = append(tagNames, tagName)
	}
	sort.Strings(tagNames)
	var key bytes.Buffer
	key.WriteString(meter.Name)
	for _, tagName := range tagNames {
		key.WriteString(" " + tagName + "=" + meter.Tags[tagName])
	}
	return key.String()
}

// checkRole is what OBP-API says about one token and one Role: allowed, unauthorized or forbidden.
func (monitor *Monitor) checkRole(apiHost string, token string, role string) (string, error) {
	request, err := http.NewRequest(http.MethodGet, apiHost+"/obp/v7.0.0/banks/SYS/my/roles/"+role, nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := monitor.httpClient.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusUnauthorized {
		return "unauthorized", nil
	}
	if response.StatusCode == http.StatusNotFound {
		log.Printf("WARNING: Role check: OBP-API does not know %s, or has no /my/roles endpoint", role)
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return "forbidden", nil
	}
	var answer struct {
		Allowed bool `json:"allowed"`
	}
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil || !answer.Allowed {
		return "forbidden", nil
	}
	return "allowed", nil
}

// tokenMayUseAnyRole is allowed if the token may use any one of the Roles, as an OBP-API endpoint needing any of them would decide. Answers are kept for a minute, by a hash of the token, never the token itself.
func (monitor *Monitor) tokenMayUseAnyRole(apiHost string, token string, roles []string) (string, error) {
	tokenHash := sha256.Sum256([]byte(token))
	key := hex.EncodeToString(tokenHash[:]) + ":" + strings.Join(roles, ",")
	monitor.mutex.Lock()
	cached, found := monitor.roleChecks[key]
	monitor.mutex.Unlock()
	if found && time.Since(cached.checked) < monitoringRoleCheckTTL {
		return cached.result, nil
	}
	result := "forbidden"
	for _, role := range roles {
		answer, err := monitor.checkRole(apiHost, token, role)
		if err != nil {
			return "", err
		}
		result = answer
		if result != "forbidden" {
			break
		}
	}
	monitor.mutex.Lock()
	if len(monitor.roleChecks) >= monitoringMaxCachedChecks {
		monitor.roleChecks = map[string]roleCheck{}
	}
	monitor.roleChecks[key] = roleCheck{result: result, checked: time.Now()}
	monitor.mutex.Unlock()
	return result, nil
}

// refusedUnlessAnyRole writes the refusal and returns true unless the request's Bearer token may use any of the Roles.
func (app *App) refusedUnlessAnyRole(writer http.ResponseWriter, request *http.Request, roles []string) bool {
	header := request.Header.Get("Authorization")
	token := ""
	if strings.HasPrefix(header, "Bearer ") {
		token = strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
	}
	if token == "" {
		writeMonitoringJSON(writer, http.StatusUnauthorized, map[string]string{"error": "Send a Bearer token from OBP-API"})
		return true
	}
	result, err := monitor.tokenMayUseAnyRole(app.config.APIHost, token, roles)
	if err != nil {
		log.Printf("ERROR: Role check: could not ask OBP-API: %v", err)
		writeMonitoringJSON(writer, http.StatusServiceUnavailable, map[string]string{"error": "Could not check the token with OBP-API"})
		return true
	}
	switch result {
	case "allowed":
		return false
	case "unauthorized":
		writeMonitoringJSON(writer, http.StatusUnauthorized, map[string]string{"error": "OBP-API did not accept the token"})
	default:
		writeMonitoringJSON(writer, http.StatusForbidden, map[string]string{"error": "Requires one of the Roles: " + strings.Join(roles, ", ")})
	}
	return true
}

// MonitoringEndpoint is one /monitoring endpoint and the OBP Roles that may use it, for the status page.
type MonitoringEndpoint struct {
	Path  string `json:"path"`
	Roles string `json:"roles"`
}

// monitoringEndpoints lists this app's /monitoring endpoints and the Roles each needs, as the other OBP apps' status pages do.
func monitoringEndpoints() []MonitoringEndpoint {
	endpoints := []MonitoringEndpoint{}
	for _, level := range monitoringLogLevels {
		endpoints = append(endpoints, MonitoringEndpoint{Path: "/monitoring/log-cache/" + level,
			Roles: "CanGetSystemLogCache" + strings.ToUpper(level[:1]) + level[1:] + " or CanGetSystemLogCacheAll"})
	}
	return append(endpoints,
		MonitoringEndpoint{Path: "/monitoring/log-cache/all", Roles: "CanGetSystemLogCacheAll"},
		MonitoringEndpoint{Path: "/monitoring/telemetry", Roles: "CanGetTelemetry"})
}

// writeMonitoringJSON writes a JSON answer that no cache keeps.
func writeMonitoringJSON(writer http.ResponseWriter, status int, body any) {
	writer.Header().Set("Content-Type", "application/json")
	writer.Header().Set("Cache-Control", "no-store")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(body)
}

// nonNegativeQueryInt is a query parameter as a whole number, or fallback when it is missing or not one.
func nonNegativeQueryInt(request *http.Request, name string, fallback int) int {
	value, err := strconv.Atoi(request.URL.Query().Get(name))
	if err != nil || value < 0 {
		return fallback
	}
	return value
}

// handleLogCache answers GET /monitoring/log-cache/{level}.
func (app *App) handleLogCache(writer http.ResponseWriter, request *http.Request) {
	level := request.PathValue("level")
	known := level == "all"
	for _, logLevel := range monitoringLogLevels {
		known = known || level == logLevel
	}
	if !known {
		writeMonitoringJSON(writer, http.StatusNotFound, map[string]string{"error": "Unknown log level: " + level})
		return
	}
	roles := []string{"CanGetSystemLogCacheAll"}
	if level != "all" {
		roles = []string{"CanGetSystemLogCache" + strings.ToUpper(level[:1]) + level[1:], "CanGetSystemLogCacheAll"}
	}
	if app.refusedUnlessAnyRole(writer, request, roles) {
		return
	}
	entries := monitor.logTail(level, nonNegativeQueryInt(request, "limit", -1), nonNegativeQueryInt(request, "offset", 0))
	writeMonitoringJSON(writer, http.StatusOK, map[string][]LogEntry{"entries": entries})
}

// handleTelemetry answers GET /monitoring/telemetry, optionally ?name_prefix=...
func (app *App) handleTelemetry(writer http.ResponseWriter, request *http.Request) {
	if app.refusedUnlessAnyRole(writer, request, []string{"CanGetTelemetry"}) {
		return
	}
	writeMonitoringJSON(writer, http.StatusOK, monitor.telemetryReport(request.URL.Query().Get("name_prefix")))
}
