package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"
)

// SyncState records the last sync cycle, for the status page.
type SyncState struct {
	mutex    sync.RWMutex
	lastRun  time.Time
	duration time.Duration
	checked  int
	failed   int
}

func (state *SyncState) record(started time.Time, checked, failed int) {
	state.mutex.Lock()
	defer state.mutex.Unlock()
	state.lastRun = started
	state.duration = time.Since(started)
	state.checked = checked
	state.failed = failed
}

// StatusSetting says whether one setting is set. Values are never shown.
type StatusSetting struct {
	Name     string `json:"name"`
	Set      bool   `json:"set"`
	Required bool   `json:"required"`
}

type StatusScope struct {
	Scope    string `json:"scope"`
	Optional bool   `json:"optional"`
	Held     bool   `json:"held"`
}

type StatusProduct struct {
	Key     string `json:"key"`
	Name    string `json:"name"`
	Price   string `json:"price,omitempty"`
	PriceID string `json:"stripe_price_id,omitempty"`
	Problem string `json:"problem,omitempty"`
}

// StatusPage is what an operator needs to see to set OBP-Stripe up. It shows the Consumer's consumer_id,
// never its client_id, and no secret.
type StatusPage struct {
	OK       bool            `json:"ok"`
	Version  string          `json:"version"`
	Settings []StatusSetting `json:"settings"`

	PlatformAppOK      bool          `json:"platform_app_ok"`
	PlatformAppState   string        `json:"platform_app_state"`
	ConsumerID         string        `json:"consumer_id,omitempty"`
	PlatformAppProblem string        `json:"platform_app_problem,omitempty"`
	NotMarkedYet       bool          `json:"not_marked_yet"`
	Scopes             []StatusScope `json:"scopes"`

	CatalogueLoaded bool            `json:"catalogue_loaded"`
	CatalogueSynced string          `json:"catalogue_synced,omitempty"`
	CatalogueError  string          `json:"catalogue_error,omitempty"`
	Products        []StatusProduct `json:"products"`

	LastSync        string `json:"last_sync,omitempty"`
	LastSyncChecked int    `json:"last_sync_checked"`
	LastSyncFailed  int    `json:"last_sync_failed"`

	// The /monitoring endpoints (log cache and Telemetry, for a monitor such as Senti) and the Roles each needs
	Monitoring []MonitoringEndpoint `json:"monitoring"`
}

func formatTime(moment time.Time) string {
	if moment.IsZero() {
		return ""
	}
	return moment.UTC().Format(time.RFC3339)
}

func (app *App) statusPage() StatusPage {
	page := StatusPage{OK: true, Version: appVersion, Scopes: []StatusScope{}, Products: []StatusProduct{}, Monitoring: monitoringEndpoints()}
	for _, item := range app.config.settings() {
		page.Settings = append(page.Settings, StatusSetting{Name: item.name, Set: *item.target != "", Required: item.required})
	}

	app.platformApp.mutex.RLock()
	platformApp := app.platformApp.platformApp
	page.PlatformAppProblem = app.platformApp.lastError
	page.NotMarkedYet = app.platformApp.notMarkedYet
	app.platformApp.mutex.RUnlock()
	if platformApp != nil {
		page.ConsumerID = platformApp.ConsumerID
		page.PlatformAppState = platformApp.State
		page.PlatformAppOK = true
		for _, scope := range platformApp.RequiredScopes {
			page.Scopes = append(page.Scopes, StatusScope{Scope: scopeName(scope), Optional: scope.Optional, Held: scope.Held})
			if !scope.Held && !scope.Optional {
				page.PlatformAppOK = false
			}
		}
	}

	entries, lastSync, lastError, everLoaded := app.catalogue.snapshot()
	page.CatalogueLoaded = everLoaded
	page.CatalogueSynced = formatTime(lastSync)
	page.CatalogueError = lastError
	for _, entry := range entries {
		page.Products = append(page.Products, StatusProduct{
			Key: productKey(entry.Product.BankID, entry.Product.APIProductCode), Name: stripeProductName(&entry.Product),
			Price: entry.AmountText(), PriceID: entry.PriceID, Problem: entry.Problem,
		})
	}

	app.syncState.mutex.RLock()
	page.LastSync = formatTime(app.syncState.lastRun)
	page.LastSyncChecked = app.syncState.checked
	page.LastSyncFailed = app.syncState.failed
	app.syncState.mutex.RUnlock()

	page.OK = page.PlatformAppOK && everLoaded && lastError == "" && page.LastSyncFailed == 0
	for _, product := range page.Products {
		if product.Problem != "" {
			page.OK = false
		}
	}
	return page
}

func (app *App) handleStatus(writer http.ResponseWriter, request *http.Request) {
	page := app.statusPage()
	if strings.HasSuffix(request.URL.Path, ".json") || strings.Contains(request.Header.Get("Accept"), "application/json") {
		writer.Header().Set("Content-Type", "application/json")
		writer.Header().Set("Cache-Control", "no-store")
		encoder := json.NewEncoder(writer)
		encoder.SetIndent("", "  ")
		_ = encoder.Encode(page)
		return
	}
	app.render(writer, http.StatusOK, "status", page)
}
