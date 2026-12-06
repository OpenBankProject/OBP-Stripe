package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/stripe/stripe-go/v76"
	"github.com/stripe/stripe-go/v76/balance"
	portalconfiguration "github.com/stripe/stripe-go/v76/billingportal/configuration"
	"github.com/stripe/stripe-go/v76/webhookendpoint"
)

// The /setup page walks an operator through making OBP-Stripe work: its Consumer, marking it as a Platform App, granting its Scopes, the products billed by Stripe, Stripe itself, and the Portal.
// OBP-Stripe never marks or grants anything itself. It shows what is missing and links to the API Manager's Platform Apps page, where an administrator does it with their own login.
// Like /status, the page shows the Consumer's consumer_id, never its client_id, and no secret.

// stripeWebhookEvents are the events handleWebhook acts on. The Stripe webhook endpoint must send them all.
var stripeWebhookEvents = []string{
	"checkout.session.completed",
	"customer.subscription.created",
	"customer.subscription.updated",
	"customer.subscription.deleted",
	"invoice.paid",
	"invoice.payment_failed",
}

// apiManagerDirectoryName is the entry in OBP-API's app directory that holds the API Manager's URL.
const apiManagerDirectoryName = "public_obp_api_manager_url"

// setupCheckMinimumInterval stops the "Check again" button from being used to call OBP-API and Stripe over and over.
const setupCheckMinimumInterval = 10 * time.Second

// StripeCheck is what OBP-Stripe found out about the Stripe account. A *bool is nil when it could not be checked.
type StripeCheck struct {
	KeyWorks   bool
	KeyProblem string
	Livemode   bool

	PortalActive  *bool
	PortalProblem string

	WebhookFound         *bool
	WebhookMissingEvents []string
	WebhookProblem       string
}

// SetupState is the last setup check: the parts of setup that neither the sync nor the Platform App declaration already records.
type SetupState struct {
	mutex sync.RWMutex

	checkedAt time.Time

	consumerID      string
	consumerName    string
	consumerProblem string

	// apiManagerURL is empty when OBP-API's app directory has no entry for the API Manager, or could not be read.
	apiManagerURL string

	stripe StripeCheck

	// lastWebhookAt is when a Stripe event with a good signature last arrived, which proves STRIPE_WEBHOOK_SECRET is right.
	lastWebhookAt time.Time

	// lastManualCheck is when the "Check again" button was last used.
	lastManualCheck time.Time
}

// recordWebhook notes that a Stripe event with a good signature arrived.
func (state *SetupState) recordWebhook() {
	state.mutex.Lock()
	state.lastWebhookAt = time.Now()
	state.mutex.Unlock()
}

// allowManualCheck reports whether a manual check may run now, and if so records it.
func (state *SetupState) allowManualCheck() bool {
	state.mutex.Lock()
	defer state.mutex.Unlock()
	if time.Since(state.lastManualCheck) < setupCheckMinimumInterval {
		return false
	}
	state.lastManualCheck = time.Now()
	return true
}

// refresh checks OBP-Stripe's Consumer, the API Manager's URL and the Stripe account.
func (state *SetupState) refresh(ctx context.Context, obpClient *OBPClient, config *Config) {
	identity, identityErr := obpClient.getConsumerIdentity(ctx)
	apiManagerURL := obpClient.appDirectoryEntry(ctx, apiManagerDirectoryName)
	stripeCheck := checkStripe(config.Domain + "/webhook/subscriptions")

	state.mutex.Lock()
	defer state.mutex.Unlock()
	state.checkedAt = time.Now()
	if identityErr != nil {
		state.consumerProblem = identityErr.Error()
	} else {
		state.consumerID = identity.ConsumerID
		state.consumerName = identity.ConsumerName
		state.consumerProblem = ""
	}
	state.apiManagerURL = strings.TrimRight(apiManagerURL, "/")
	state.stripe = stripeCheck
}

// checkStripe checks that the secret key works, that the customer portal is active, and that a webhook endpoint at webhookURL sends every event OBP-Stripe needs.
func checkStripe(webhookURL string) StripeCheck {
	var check StripeCheck
	accountBalance, err := balance.Get(nil)
	if err != nil {
		check.KeyProblem = stripeErrorText(err)
		return check
	}
	check.KeyWorks = true
	check.Livemode = accountBalance.Livemode

	active := true
	portalIterator := portalconfiguration.List(&stripe.BillingPortalConfigurationListParams{Active: &active})
	portalActive := portalIterator.Next()
	if err := portalIterator.Err(); err != nil {
		check.PortalProblem = stripeErrorText(err)
	} else {
		check.PortalActive = &portalActive
	}

	webhookIterator := webhookendpoint.List(&stripe.WebhookEndpointListParams{})
	webhookFound := false
	for webhookIterator.Next() {
		endpoint := webhookIterator.WebhookEndpoint()
		if strings.TrimRight(endpoint.URL, "/") != webhookURL || endpoint.Status != "enabled" {
			continue
		}
		webhookFound = true
		check.WebhookMissingEvents = missingWebhookEvents(endpoint.EnabledEvents)
		break
	}
	if err := webhookIterator.Err(); err != nil {
		check.WebhookProblem = stripeErrorText(err)
	} else {
		check.WebhookFound = &webhookFound
	}
	return check
}

// missingWebhookEvents returns the events OBP-Stripe needs that a webhook endpoint does not send. "*" sends every event.
func missingWebhookEvents(enabledEvents []string) []string {
	enabled := map[string]bool{}
	for _, eventName := range enabledEvents {
		enabled[eventName] = true
	}
	if enabled["*"] {
		return nil
	}
	var missing []string
	for _, eventName := range stripeWebhookEvents {
		if !enabled[eventName] {
			missing = append(missing, eventName)
		}
	}
	return missing
}

// stripeErrorText is Stripe's own message for an error, without the request details.
func stripeErrorText(err error) string {
	var stripeError *stripe.Error
	if errors.As(err, &stripeError) && stripeError.Msg != "" {
		return stripeError.Msg
	}
	return err.Error()
}

// ConsumerIdentity is the answer to GET /consumers/current/identity.
type ConsumerIdentity struct {
	ConsumerID   string `json:"consumer_id"`
	ConsumerName string `json:"consumer_name"`
}

// getConsumerIdentity asks OBP-API which Consumer OBP-Stripe is. It needs no Role, so it works before the Consumer is a Platform App.
func (client *OBPClient) getConsumerIdentity(ctx context.Context) (*ConsumerIdentity, error) {
	var identity ConsumerIdentity
	err := client.asApp(ctx, http.MethodGet, obpV700+"/consumers/current/identity", nil, &identity)
	return &identity, err
}

// appDirectoryEntry returns one value from OBP-API's app directory, or an empty string when it is not there or the directory could not be read.
func (client *OBPClient) appDirectoryEntry(ctx context.Context, entryName string) string {
	var response struct {
		AppDirectory []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"app_directory"`
	}
	if err := client.asApp(ctx, http.MethodGet, obpV600+"/app-directory", nil, &response); err != nil {
		return ""
	}
	for _, entry := range response.AppDirectory {
		if entry.Name == entryName {
			return strings.TrimSpace(entry.Value)
		}
	}
	return ""
}

// SetupScope is one Scope on the setup page.
type SetupScope struct {
	RoleName  string
	BankID    string
	NeededFor string
	Optional  bool
	Held      bool
}

// SetupPage is what the setup template shows. Each step has a Done flag.
type SetupPage struct {
	CheckedAt string
	// Notice says what the last button did, and Problem why it failed.
	Notice  string
	Problem string

	// LoggedIn is true when a person is logged in. Step 4 then offers to create a product or bill an existing one, with their own Roles.
	LoggedIn bool
	Admin    SetupAdmin

	// EnvFilePath is the .env file OBP-Stripe read its settings from, or empty when there is none, as in Kubernetes.
	EnvFilePath string

	Domain      string
	CallbackURL string
	WebhookURL  string
	// LocalDomain is true when DOMAIN is on this machine, so Stripe cannot send webhooks to it.
	LocalDomain   bool
	WebhookEvents []string

	ConsumerDone    bool
	ConsumerID      string
	ConsumerName    string
	ConsumerProblem string

	APIManagerURL   string
	PlatformAppsURL string
	ProductsURL     string

	MarkedDone     bool
	DeclareProblem string

	ScopesDone    bool
	Scopes        []SetupScope
	MissingScopes int

	ProductsDone    bool
	CatalogueLoaded bool
	CatalogueError  string
	Products        []StatusProduct

	StripeKeyDone     bool
	Stripe            StripeCheck
	PortalDone        bool
	WebhookDone       bool
	LastWebhookAt     string
	WebhookSecretDone bool

	AllDone bool
}

func (app *App) setupPage() SetupPage {
	page := SetupPage{
		Domain:        app.config.Domain,
		CallbackURL:   app.config.Domain + "/callback",
		WebhookURL:    app.config.Domain + "/webhook/subscriptions",
		LocalDomain:   isLocalURL(app.config.Domain),
		WebhookEvents: stripeWebhookEvents,
		EnvFilePath:   envFilePath(),
	}

	app.setup.mutex.RLock()
	page.CheckedAt = formatTime(app.setup.checkedAt)
	page.ConsumerID = app.setup.consumerID
	page.ConsumerName = app.setup.consumerName
	page.ConsumerProblem = app.setup.consumerProblem
	page.APIManagerURL = app.setup.apiManagerURL
	page.Stripe = app.setup.stripe
	page.LastWebhookAt = formatTime(app.setup.lastWebhookAt)
	app.setup.mutex.RUnlock()
	page.ConsumerDone = page.ConsumerID != "" && page.ConsumerProblem == ""

	app.platformApp.mutex.RLock()
	platformApp := app.platformApp.platformApp
	notMarkedYet := app.platformApp.notMarkedYet
	page.DeclareProblem = app.platformApp.lastError
	app.platformApp.mutex.RUnlock()
	page.MarkedDone = platformApp != nil
	if notMarkedYet {
		// Not being marked yet is the step itself, not a problem to show.
		page.DeclareProblem = ""
	}
	if platformApp != nil {
		if page.ConsumerID == "" {
			page.ConsumerID = platformApp.ConsumerID
		}
		page.ScopesDone = true
		for _, scope := range platformApp.RequiredScopes {
			page.Scopes = append(page.Scopes, SetupScope{RoleName: scope.RoleName, BankID: scope.BankID, NeededFor: scope.NeededFor, Optional: scope.Optional, Held: scope.Held})
			if !scope.Held {
				page.MissingScopes++
				if !scope.Optional {
					page.ScopesDone = false
				}
			}
		}
		sort.SliceStable(page.Scopes, func(left, right int) bool { return !page.Scopes[left].Held && page.Scopes[right].Held })
	}

	if page.APIManagerURL != "" {
		query := url.Values{"label": {"OBP-Stripe"}}
		if page.ConsumerID != "" {
			query.Set("consumer_id", page.ConsumerID)
		}
		page.PlatformAppsURL = page.APIManagerURL + "/consumers/platform-apps?" + query.Encode()
		page.ProductsURL = page.APIManagerURL + "/products"
	}

	entries, _, catalogueError, everLoaded := app.catalogue.snapshot()
	page.CatalogueLoaded = everLoaded
	page.CatalogueError = catalogueError
	page.ProductsDone = everLoaded && catalogueError == "" && len(entries) > 0
	for _, entry := range entries {
		page.Products = append(page.Products, StatusProduct{
			Key: productKey(entry.Product.BankID, entry.Product.APIProductCode), Name: stripeProductName(&entry.Product),
			Price: entry.AmountText(), PriceID: entry.PriceID, Problem: entry.Problem,
		})
		if entry.Problem != "" {
			page.ProductsDone = false
		}
	}

	page.StripeKeyDone = page.Stripe.KeyWorks
	page.PortalDone = page.Stripe.PortalActive != nil && *page.Stripe.PortalActive
	page.WebhookDone = page.Stripe.WebhookFound != nil && *page.Stripe.WebhookFound && len(page.Stripe.WebhookMissingEvents) == 0
	page.WebhookSecretDone = page.LastWebhookAt != ""

	// A webhook endpoint in Stripe is not needed when DOMAIN is local: the Stripe CLI forwards the events instead. An event that arrived proves the secret either way.
	webhookOK := page.WebhookDone || (page.LocalDomain && page.WebhookSecretDone)
	page.AllDone = page.ConsumerDone && page.MarkedDone && page.ScopesDone && page.ProductsDone && page.StripeKeyDone && page.PortalDone && webhookOK
	return page
}

// envFilePath returns the full path of the .env file in the working directory, which main loads at startup, or an empty string when there is none.
func envFilePath() string {
	if _, err := os.Stat(".env"); err != nil {
		return ""
	}
	absolutePath, err := filepath.Abs(".env")
	if err != nil {
		return ""
	}
	return absolutePath
}

// isLocalURL reports whether a URL points at this machine.
func isLocalURL(rawURL string) bool {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	host := parsed.Hostname()
	return host == "localhost" || host == "127.0.0.1" || host == "::1" || strings.HasSuffix(host, ".localhost")
}

func (app *App) handleSetup(writer http.ResponseWriter, request *http.Request) {
	page := app.setupPage()
	switch request.URL.Query().Get("checked") {
	case "now":
		page.Notice = "Checked just now."
	case "wait":
		page.Notice = "Checked less than 10 seconds ago. Wait a moment, then check again."
	}
	if notice, problem := app.takeSetupMessage(writer, request); notice != "" || problem != "" {
		page.Notice, page.Problem = notice, problem
	}
	session := app.session(request)
	if _, accessToken := loggedInUser(session); accessToken != "" {
		page.LoggedIn = true
		ctx, cancel := context.WithTimeout(request.Context(), 30*time.Second)
		defer cancel()
		page.Admin = app.loadSetupAdmin(ctx, accessToken)
		page.Admin.Username = sessionString(session, sessionUsername)
		page.Admin.CSRFToken = app.csrfToken(writer, request, session)
		if page.APIManagerURL != "" {
			page.Admin.EntitlementRequestsURL = page.APIManagerURL + "/rbac/entitlement-requests"
		}
	}
	app.render(writer, http.StatusOK, "setup", page)
}

// handleSetupCheck runs the setup checks now, instead of waiting for the next sync: it reads the products, declares the Scopes, and checks the Consumer and Stripe. It does not go through the Stripe subscriptions.
func (app *App) handleSetupCheck(writer http.ResponseWriter, request *http.Request) {
	if !app.setup.allowManualCheck() {
		http.Redirect(writer, request, "/setup?checked=wait", http.StatusSeeOther)
		return
	}
	ctx, cancel := context.WithTimeout(request.Context(), 60*time.Second)
	defer cancel()
	app.checkSetup(ctx)
	http.Redirect(writer, request, "/setup?checked=now", http.StatusSeeOther)
}

// checkSetup reads the products, declares the Scopes they need, and checks the rest of the setup.
func (app *App) checkSetup(ctx context.Context) {
	// A failed read is recorded in the catalogue and shown on the page; the Scopes are declared anyway.
	_ = app.catalogue.sync(ctx)
	app.platformApp.declare(ctx, app.obpClient, app.catalogue.stripeBankIDs(), app.catalogue.allProductBankIDs())
	app.setup.refresh(ctx, app.obpClient, app.config)
}
