package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/gob"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/sessions"
	"github.com/stripe/stripe-go/v76"
	portalsession "github.com/stripe/stripe-go/v76/billingportal/session"
	checkoutsession "github.com/stripe/stripe-go/v76/checkout/session"
	"golang.org/x/oauth2"
)

// Session keys. The session lives in an encrypted cookie, so every replica can read it.
const (
	sessionName          = "obp_stripe"
	sessionUserID        = "user_id"
	sessionUsername      = "username"
	sessionEmail         = "email"
	sessionAccessToken   = "access_token"
	sessionTokenExpiry   = "access_token_expiry"
	sessionOAuthState    = "oauth_state"
	sessionReturnTo      = "return_to"
	sessionCSRFToken     = "csrf_token"
	sessionMaxAgeSeconds = 8 * 60 * 60
)

func init() {
	gob.Register(time.Time{})
}

// App holds what the HTTP handlers share.
type App struct {
	config       *Config
	obpClient    *OBPClient
	catalogue    *Catalogue
	synchroniser *Synchroniser
	platformApp  *PlatformAppState
	setup        *SetupState
	syncState    *SyncState
	sessionStore *sessions.CookieStore
	oauthConfig  *oauth2.Config
	pages        map[string]*template.Template
}

func newApp(config *Config) (*App, error) {
	obpClient := newOBPClient(config)
	// One secret, two keys: one signs the cookie and one encrypts it.
	hashKey := sha256.Sum256([]byte("obp-stripe-session-hash:" + config.SessionSecret))
	blockKey := sha256.Sum256([]byte("obp-stripe-session-block:" + config.SessionSecret))
	sessionStore := sessions.NewCookieStore(hashKey[:], blockKey[:])
	sessionStore.Options = &sessions.Options{
		Path:     "/",
		MaxAge:   sessionMaxAgeSeconds,
		HttpOnly: true,
		Secure:   config.secureCookies(),
		SameSite: http.SameSiteLaxMode,
	}
	pages, err := parsePages()
	if err != nil {
		return nil, err
	}
	return &App{
		config:       config,
		obpClient:    obpClient,
		catalogue:    newCatalogue(obpClient),
		synchroniser: &Synchroniser{obpClient: obpClient},
		platformApp:  &PlatformAppState{},
		setup:        &SetupState{},
		syncState:    &SyncState{},
		sessionStore: sessionStore,
		oauthConfig: &oauth2.Config{
			ClientID:     config.OAuthClientID,
			ClientSecret: config.OAuthClientSecret,
			Endpoint:     oauth2.Endpoint{AuthURL: config.OAuthAuthURL, TokenURL: config.OAuthTokenURL},
			RedirectURL:  config.Domain + "/callback",
			Scopes:       []string{"openid"},
		},
		pages: pages,
	}, nil
}

// parsePages reads the templates built into the binary: each page with the shared layout.
func parsePages() (map[string]*template.Template, error) {
	templateFiles, err := fs.Sub(webFiles, "web/templates")
	if err != nil {
		return nil, err
	}
	pageNames := []string{"home", "checkout", "success", "canceled", "message", "status", "setup"}
	pages := map[string]*template.Template{}
	for _, pageName := range pageNames {
		page, err := template.New("layout.html").ParseFS(templateFiles, "layout.html", pageName+".html")
		if err != nil {
			return nil, err
		}
		pages[pageName] = page
	}
	return pages, nil
}

func (app *App) routes() http.Handler {
	mux := http.NewServeMux()
	staticFiles, _ := fs.Sub(webFiles, "web/static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(staticFiles)))
	mux.HandleFunc("GET /{$}", app.handleHome)
	mux.HandleFunc("GET /login", app.handleLogin)
	mux.HandleFunc("GET /callback", app.handleCallback)
	mux.HandleFunc("POST /logout", app.handleLogout)
	mux.HandleFunc("GET /checkout", app.handleCheckoutPage)
	mux.HandleFunc("POST /checkout", app.handleCheckout)
	mux.HandleFunc("GET /success", app.handleSuccess)
	mux.HandleFunc("GET /canceled", app.handleCanceled)
	mux.HandleFunc("POST /customer-portal", app.handleCustomerPortal)
	mux.HandleFunc("POST /webhook/subscriptions", app.handleWebhook)
	mux.HandleFunc("GET /status", app.handleStatus)
	mux.HandleFunc("GET /status.json", app.handleStatus)
	mux.HandleFunc("GET /setup", app.handleSetup)
	mux.HandleFunc("POST /setup/check", app.handleSetupCheck)
	mux.HandleFunc("POST /setup/bill-product", app.handleSetupBillProduct)
	mux.HandleFunc("POST /setup/demo-product", app.handleSetupDemoProduct)
	mux.HandleFunc("POST /setup/request-roles", app.handleSetupRequestRoles)
	mux.HandleFunc("GET /healthz", func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "text/plain")
		_, _ = writer.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /alive", handleAlive)
	mux.HandleFunc("GET /health", handleHealth)
	// This app's log cache and Telemetry for a monitor such as Senti, guarded by OBP Roles (see monitoring.go)
	mux.HandleFunc("GET /monitoring/log-cache/{level}", app.handleLogCache)
	mux.HandleFunc("GET /monitoring/telemetry", app.handleTelemetry)
	return securityHeaders(timeRequests(mux))
}

// handleAlive answers OBP-API's liveness probe: the process is up and serves HTTP. It checks nothing else, so a sick dependency never gets a healthy OBP-Stripe restarted.
func handleAlive(writer http.ResponseWriter, request *http.Request) {
	writeLivenessJSON(writer, "true")
}

// handleHealth answers OBP-API's other liveness probe, with the same meaning as /alive. Readiness and dependencies belong on /status.
func handleHealth(writer http.ResponseWriter, request *http.Request) {
	writeLivenessJSON(writer, `{"status":"ok"}`)
}

// writeLivenessJSON writes a fixed JSON body that a probe must never see from a cache.
func writeLivenessJSON(writer http.ResponseWriter, body string) {
	writer.Header().Set("Content-Type", "application/json")
	writer.Header().Set("Cache-Control", "no-store")
	_, _ = writer.Write([]byte(body))
}

// securityHeaders adds headers every page should have.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("X-Content-Type-Options", "nosniff")
		writer.Header().Set("X-Frame-Options", "DENY")
		writer.Header().Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(writer, request)
	})
}

// session returns the person's session. A cookie that cannot be read (for example after
// SESSION_SECRET changed) gives a new, empty session.
func (app *App) session(request *http.Request) *sessions.Session {
	session, err := app.sessionStore.Get(request, sessionName)
	if err != nil {
		session, _ = app.sessionStore.New(request, sessionName)
	}
	return session
}

func (app *App) saveSession(writer http.ResponseWriter, request *http.Request, session *sessions.Session) {
	if err := session.Save(request, writer); err != nil {
		log.Printf("WARNING: saving the session failed: %v", err)
	}
}

func sessionString(session *sessions.Session, key string) string {
	value, _ := session.Values[key].(string)
	return value
}

// loggedInUser returns the person's user_id and access token, or empty strings when they are not logged
// in or their token has expired.
func loggedInUser(session *sessions.Session) (string, string) {
	userID := sessionString(session, sessionUserID)
	accessToken := sessionString(session, sessionAccessToken)
	expiry, _ := session.Values[sessionTokenExpiry].(time.Time)
	if userID == "" || accessToken == "" || (!expiry.IsZero() && time.Now().After(expiry)) {
		return "", ""
	}
	return userID, accessToken
}

// requireLogin sends a person who is not logged in to the login page, and back here afterwards.
func (app *App) requireLogin(writer http.ResponseWriter, request *http.Request) (string, string, bool) {
	userID, accessToken := loggedInUser(app.session(request))
	if userID == "" {
		http.Redirect(writer, request, "/login?return_to="+url.QueryEscape(request.URL.RequestURI()), http.StatusSeeOther)
		return "", "", false
	}
	return userID, accessToken, true
}

// loginAgain clears the session and asks the person to log in again, for when OBP no longer accepts
// their token.
func (app *App) loginAgain(writer http.ResponseWriter, request *http.Request) {
	session := app.session(request)
	clearLogin(session)
	app.saveSession(writer, request, session)
	http.Redirect(writer, request, "/login?return_to="+url.QueryEscape(request.URL.RequestURI()), http.StatusSeeOther)
}

func clearLogin(session *sessions.Session) {
	for _, key := range []string{sessionUserID, sessionUsername, sessionEmail, sessionAccessToken, sessionTokenExpiry} {
		delete(session.Values, key)
	}
}

func randomToken() string {
	randomBytes := make([]byte, 32)
	if _, err := rand.Read(randomBytes); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(randomBytes)
}

// csrfToken returns the session's form token, creating it if needed.
func (app *App) csrfToken(writer http.ResponseWriter, request *http.Request, session *sessions.Session) string {
	token := sessionString(session, sessionCSRFToken)
	if token == "" {
		token = randomToken()
		session.Values[sessionCSRFToken] = token
		app.saveSession(writer, request, session)
	}
	return token
}

// checkCSRF refuses a form that does not carry the session's token.
func (app *App) checkCSRF(writer http.ResponseWriter, request *http.Request) bool {
	expected := sessionString(app.session(request), sessionCSRFToken)
	given := request.PostFormValue("csrf_token")
	if expected == "" || subtle.ConstantTimeCompare([]byte(expected), []byte(given)) != 1 {
		app.showMessage(writer, http.StatusForbidden, "This form has expired", "Please go back, reload the page and try again.")
		return false
	}
	return true
}

// safeReturnPath accepts only a path on this site, so the login cannot be used to send people elsewhere.
func safeReturnPath(returnTo string) string {
	if !strings.HasPrefix(returnTo, "/") || strings.HasPrefix(returnTo, "//") || strings.HasPrefix(returnTo, "/\\") {
		return "/"
	}
	return returnTo
}

func (app *App) render(writer http.ResponseWriter, statusCode int, pageName string, data any) {
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	writer.Header().Set("Cache-Control", "no-store")
	writer.WriteHeader(statusCode)
	if err := app.pages[pageName].ExecuteTemplate(writer, "layout.html", data); err != nil {
		log.Printf("WARNING: rendering %s: %v", pageName, err)
	}
}

// MessagePage is a page with a heading, an explanation and a link home.
type MessagePage struct {
	Title   string
	Message string
}

func (app *App) showMessage(writer http.ResponseWriter, statusCode int, title, message string) {
	app.render(writer, statusCode, "message", MessagePage{Title: title, Message: message})
}

// handleLogin sends the person to the OAuth2 server.
func (app *App) handleLogin(writer http.ResponseWriter, request *http.Request) {
	session := app.session(request)
	state := randomToken()
	session.Values[sessionOAuthState] = state
	session.Values[sessionReturnTo] = safeReturnPath(request.URL.Query().Get("return_to"))
	app.saveSession(writer, request, session)
	http.Redirect(writer, request, app.oauthConfig.AuthCodeURL(state), http.StatusFound)
}

// handleCallback completes the login and finds out who the person is in OBP.
func (app *App) handleCallback(writer http.ResponseWriter, request *http.Request) {
	session := app.session(request)
	expectedState := sessionString(session, sessionOAuthState)
	delete(session.Values, sessionOAuthState)
	givenState := request.URL.Query().Get("state")
	if expectedState == "" || subtle.ConstantTimeCompare([]byte(expectedState), []byte(givenState)) != 1 {
		app.saveSession(writer, request, session)
		app.showMessage(writer, http.StatusBadRequest, "Login failed", "The login could not be checked. Please try again.")
		return
	}
	if errorCode := request.URL.Query().Get("error"); errorCode != "" {
		app.saveSession(writer, request, session)
		app.showMessage(writer, http.StatusBadRequest, "Login failed", "The login server said: "+errorCode)
		return
	}
	ctx, cancel := context.WithTimeout(request.Context(), 30*time.Second)
	defer cancel()
	token, err := app.oauthConfig.Exchange(ctx, request.URL.Query().Get("code"))
	if err != nil {
		log.Printf("WARNING: login: exchanging the code failed: %v", err)
		app.saveSession(writer, request, session)
		app.showMessage(writer, http.StatusBadGateway, "Login failed", "The login server did not accept the login. Please try again.")
		return
	}
	user, err := app.obpClient.getCurrentUser(ctx, token.AccessToken)
	if err != nil || user.UserID == "" {
		log.Printf("WARNING: login: reading the current user failed: %v", err)
		app.saveSession(writer, request, session)
		app.showMessage(writer, http.StatusBadGateway, "Login failed", "OBP did not accept the login. Please try again.")
		return
	}
	session.Values[sessionUserID] = user.UserID
	session.Values[sessionUsername] = user.Username
	session.Values[sessionEmail] = user.Email
	session.Values[sessionAccessToken] = token.AccessToken
	if !token.Expiry.IsZero() {
		session.Values[sessionTokenExpiry] = token.Expiry
	}
	returnTo := safeReturnPath(sessionString(session, sessionReturnTo))
	delete(session.Values, sessionReturnTo)
	app.saveSession(writer, request, session)
	log.Printf("INFO: login: user %s logged in", user.UserID)
	http.Redirect(writer, request, returnTo, http.StatusSeeOther)
}

func (app *App) handleLogout(writer http.ResponseWriter, request *http.Request) {
	if !app.checkCSRF(writer, request) {
		return
	}
	session := app.session(request)
	clearLogin(session)
	app.saveSession(writer, request, session)
	http.Redirect(writer, request, "/", http.StatusSeeOther)
}

// HomeSubscription is one of the person's subscriptions to a product billed by Stripe.
type HomeSubscription struct {
	SubscriptionID string
	ProductName    string
	BankID         string
	APIProductCode string
	ConsumerID     string
	Status         string
	StatusText     string
	Price          string
	CanPay         bool
}

// HomePage is the data of the home page.
type HomePage struct {
	LoggedIn       bool
	Username       string
	CSRFToken      string
	Subscriptions  []HomeSubscription
	HasCustomer    bool
	LoadingProblem string
}

func statusText(status string) string {
	switch status {
	case statusRequested:
		return "Waiting for payment"
	case statusActive:
		return "Active"
	case statusPastDue:
		return "Payment overdue"
	case statusSuspended:
		return "Suspended by the bank"
	case statusCancelled:
		return "Cancelled"
	}
	return status
}

// handleHome lists the person's subscriptions to products billed by Stripe.
func (app *App) handleHome(writer http.ResponseWriter, request *http.Request) {
	session := app.session(request)
	page := HomePage{CSRFToken: app.csrfToken(writer, request, session)}
	userID, accessToken := loggedInUser(session)
	if userID == "" {
		app.render(writer, http.StatusOK, "home", page)
		return
	}
	page.LoggedIn = true
	page.Username = sessionString(session, sessionUsername)
	ctx, cancel := context.WithTimeout(request.Context(), 30*time.Second)
	defer cancel()

	subscriptions, err := app.obpClient.listMySubscriptions(ctx, accessToken)
	if isOBPStatus(err, http.StatusUnauthorized) {
		app.loginAgain(writer, request)
		return
	}
	if err != nil {
		log.Printf("WARNING: home: listing the subscriptions of user %s: %v", userID, err)
		page.LoadingProblem = "Your subscriptions could not be loaded from OBP. Please try again in a moment."
	}
	for _, subscription := range subscriptions {
		entry := app.catalogue.cached(subscription.BankID, subscription.APIProductCode)
		if entry == nil || subscription.Status == statusCancelled {
			continue
		}
		page.Subscriptions = append(page.Subscriptions, HomeSubscription{
			SubscriptionID: subscription.APIProductSubscriptionID,
			ProductName:    stripeProductName(&entry.Product),
			BankID:         subscription.BankID,
			APIProductCode: subscription.APIProductCode,
			ConsumerID:     subscription.ConsumerID,
			Status:         subscription.Status,
			StatusText:     statusText(subscription.Status),
			Price:          entry.AmountText(),
			CanPay:         subscription.Status == statusRequested && entry.Problem == "",
		})
	}
	stripeCustomerID, err := app.obpClient.getUserNonPersonalAttribute(ctx, userID, userAttributeStripeCustomerID)
	if err != nil {
		log.Printf("WARNING: home: reading %s of user %s: %v", userAttributeStripeCustomerID, userID, err)
	}
	page.HasCustomer = stripeCustomerID != ""
	app.render(writer, http.StatusOK, "home", page)
}

// CheckoutPage asks the person to confirm before they go to Stripe.
type CheckoutPage struct {
	CSRFToken      string
	SubscriptionID string
	ProductName    string
	Description    string
	BankID         string
	ConsumerID     string
	Price          string
}

// checkoutSubject finds the subscription and product a checkout is for, and checks the person may pay
// for it. It writes the page itself and returns nil when they may not.
func (app *App) checkoutSubject(ctx context.Context, writer http.ResponseWriter, request *http.Request, accessToken, subscriptionID string) (*APIProductSubscription, *CatalogueEntry) {
	if subscriptionID == "" {
		app.showMessage(writer, http.StatusBadRequest, "Nothing to pay for", "Start from the subscription you want to pay for, in the Portal or on the home page.")
		return nil, nil
	}
	// The /my endpoint only finds subscriptions of Consumers the person owns.
	subscription, err := app.obpClient.getMySubscription(ctx, accessToken, subscriptionID)
	if isOBPStatus(err, http.StatusUnauthorized) {
		app.loginAgain(writer, request)
		return nil, nil
	}
	if isOBPStatus(err, http.StatusNotFound) {
		app.showMessage(writer, http.StatusNotFound, "Subscription not found", "This subscription does not exist, or it belongs to an application you do not own.")
		return nil, nil
	}
	if err != nil {
		log.Printf("WARNING: checkout: reading API Product Subscription %s: %v", subscriptionID, err)
		app.showMessage(writer, http.StatusBadGateway, "Something went wrong", "The subscription could not be loaded from OBP. Please try again in a moment.")
		return nil, nil
	}
	if subscription.Status != statusRequested {
		app.showMessage(writer, http.StatusConflict, "Nothing to pay", "This subscription is "+strings.ToLower(statusText(subscription.Status))+", so there is nothing to pay for here. Use the home page to manage billing.")
		return nil, nil
	}
	entry, err := app.catalogue.entry(ctx, subscription.BankID, subscription.APIProductCode)
	if err != nil {
		log.Printf("WARNING: checkout: reading API Product %s: %v", productKey(subscription.BankID, subscription.APIProductCode), err)
		app.showMessage(writer, http.StatusBadGateway, "Something went wrong", "The product could not be loaded from OBP. Please try again in a moment.")
		return nil, nil
	}
	if entry == nil {
		app.showMessage(writer, http.StatusConflict, "Not paid by card", "This product is not paid for by card. The bank will tell you how it is billed.")
		return nil, nil
	}
	if entry.Problem != "" {
		log.Printf("WARNING: checkout: API Product %s cannot be sold: %s", productKey(subscription.BankID, subscription.APIProductCode), entry.Problem)
		app.showMessage(writer, http.StatusServiceUnavailable, "Payment not available yet", "This product cannot be paid for yet, because its price is not set up. Please contact the bank.")
		return nil, nil
	}
	return subscription, entry
}

func (app *App) handleCheckoutPage(writer http.ResponseWriter, request *http.Request) {
	_, accessToken, loggedIn := app.requireLogin(writer, request)
	if !loggedIn {
		return
	}
	ctx, cancel := context.WithTimeout(request.Context(), 45*time.Second)
	defer cancel()
	subscription, entry := app.checkoutSubject(ctx, writer, request, accessToken, request.URL.Query().Get(metadataSubscriptionID))
	if subscription == nil {
		return
	}
	session := app.session(request)
	app.render(writer, http.StatusOK, "checkout", CheckoutPage{
		CSRFToken:      app.csrfToken(writer, request, session),
		SubscriptionID: subscription.APIProductSubscriptionID,
		ProductName:    stripeProductName(&entry.Product),
		Description:    entry.Product.Description,
		BankID:         subscription.BankID,
		ConsumerID:     subscription.ConsumerID,
		Price:          entry.AmountText(),
	})
}

// handleCheckout starts a Stripe Checkout for one API Product Subscription. Stripe sends the person
// back to /success or /canceled; the webhook makes the subscription active.
func (app *App) handleCheckout(writer http.ResponseWriter, request *http.Request) {
	userID, accessToken, loggedIn := app.requireLogin(writer, request)
	if !loggedIn || !app.checkCSRF(writer, request) {
		return
	}
	ctx, cancel := context.WithTimeout(request.Context(), 45*time.Second)
	defer cancel()
	subscription, entry := app.checkoutSubject(ctx, writer, request, accessToken, request.PostFormValue(metadataSubscriptionID))
	if subscription == nil {
		return
	}
	metadata := map[string]string{
		metadataSubscriptionID: subscription.APIProductSubscriptionID,
		metadataBankID:         subscription.BankID,
		metadataAPIProductCode: subscription.APIProductCode,
		metadataConsumerID:     subscription.ConsumerID,
		metadataUserID:         userID,
	}
	checkoutParams := &stripe.CheckoutSessionParams{
		Mode:              stripe.String(string(stripe.CheckoutSessionModeSubscription)),
		LineItems:         []*stripe.CheckoutSessionLineItemParams{{Price: stripe.String(entry.PriceID), Quantity: stripe.Int64(1)}},
		SuccessURL:        stripe.String(app.config.Domain + "/success?session_id={CHECKOUT_SESSION_ID}"),
		CancelURL:         stripe.String(app.config.Domain + "/canceled?" + metadataSubscriptionID + "=" + url.QueryEscape(subscription.APIProductSubscriptionID)),
		ClientReferenceID: stripe.String(subscription.APIProductSubscriptionID),
		SubscriptionData:  &stripe.CheckoutSessionSubscriptionDataParams{Metadata: metadata},
	}
	for metadataKey, metadataValue := range metadata {
		checkoutParams.AddMetadata(metadataKey, metadataValue)
	}
	stripeCustomerID, err := app.obpClient.getUserNonPersonalAttribute(ctx, userID, userAttributeStripeCustomerID)
	if err != nil {
		log.Printf("WARNING: checkout: reading %s of user %s: %v", userAttributeStripeCustomerID, userID, err)
	}
	if stripeCustomerID != "" {
		checkoutParams.Customer = stripe.String(stripeCustomerID)
	} else if email := sessionString(app.session(request), sessionEmail); email != "" {
		checkoutParams.CustomerEmail = stripe.String(email)
	}
	checkoutSession, err := checkoutsession.New(checkoutParams)
	if err != nil {
		log.Printf("WARNING: checkout: creating the Stripe Checkout Session for API Product Subscription %s: %v", subscription.APIProductSubscriptionID, err)
		app.showMessage(writer, http.StatusBadGateway, "Payment could not start", "Stripe did not start the payment. Please try again in a moment.")
		return
	}
	log.Printf("INFO: checkout: user %s is paying for API Product Subscription %s (Checkout Session %s)", userID, subscription.APIProductSubscriptionID, checkoutSession.ID)
	http.Redirect(writer, request, checkoutSession.URL, http.StatusSeeOther)
}

// handleSuccess thanks the person and applies the payment at once rather than waiting for the webhook,
// so the subscription is usually active by the time they look.
func (app *App) handleSuccess(writer http.ResponseWriter, request *http.Request) {
	userID, _, loggedIn := app.requireLogin(writer, request)
	if !loggedIn {
		return
	}
	ctx, cancel := context.WithTimeout(request.Context(), 30*time.Second)
	defer cancel()
	active := false
	sessionParams := &stripe.CheckoutSessionParams{}
	sessionParams.AddExpand("subscription")
	checkoutSession, err := checkoutsession.Get(request.URL.Query().Get("session_id"), sessionParams)
	if err == nil && checkoutSession.Metadata[metadataUserID] == userID && checkoutSession.Subscription != nil {
		if checkoutSession.Customer != nil {
			app.rememberStripeCustomer(ctx, userID, checkoutSession.Customer.ID)
		}
		if err := app.synchroniser.syncFromStripe(ctx, checkoutSession.Subscription); err != nil {
			log.Printf("WARNING: success: %v", err)
		}
		subscription, err := app.obpClient.getSubscription(ctx, checkoutSession.Metadata[metadataSubscriptionID])
		active = err == nil && subscription.Status == statusActive
	}
	app.render(writer, http.StatusOK, "success", struct{ Active bool }{active})
}

func (app *App) handleCanceled(writer http.ResponseWriter, request *http.Request) {
	app.render(writer, http.StatusOK, "canceled", struct{ SubscriptionID string }{request.URL.Query().Get(metadataSubscriptionID)})
}

// handleCustomerPortal opens Stripe's billing page, where the person changes their card, sees invoices
// and cancels.
func (app *App) handleCustomerPortal(writer http.ResponseWriter, request *http.Request) {
	userID, _, loggedIn := app.requireLogin(writer, request)
	if !loggedIn || !app.checkCSRF(writer, request) {
		return
	}
	ctx, cancel := context.WithTimeout(request.Context(), 30*time.Second)
	defer cancel()
	stripeCustomerID, err := app.obpClient.getUserNonPersonalAttribute(ctx, userID, userAttributeStripeCustomerID)
	if err != nil || stripeCustomerID == "" {
		if err != nil {
			log.Printf("WARNING: customer portal: reading %s of user %s: %v", userAttributeStripeCustomerID, userID, err)
		}
		app.showMessage(writer, http.StatusNotFound, "No billing yet", "There is no billing to manage until you have paid for a subscription.")
		return
	}
	portalSession, err := portalsession.New(&stripe.BillingPortalSessionParams{
		Customer:  stripe.String(stripeCustomerID),
		ReturnURL: stripe.String(app.config.Domain + "/"),
	})
	if err != nil {
		log.Printf("WARNING: customer portal: creating the Stripe billing portal session for user %s: %v", userID, err)
		app.showMessage(writer, http.StatusBadGateway, "Billing not available", "Stripe did not open the billing page. Please try again in a moment.")
		return
	}
	http.Redirect(writer, request, portalSession.URL, http.StatusSeeOther)
}
