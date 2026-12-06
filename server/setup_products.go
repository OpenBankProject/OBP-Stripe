package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Step 4 of /setup, for a logged-in administrator: bill an existing API Product with Stripe, or create a demo product.
// These calls use the administrator's own login, so OBP checks their Roles. OBP-Stripe's Consumer gets no extra Scopes for them.

// The demo product's API Collection and the one endpoint in it. The endpoint needs a bank Role, so you can see OBP-API add that Scope to a Consumer when its subscription becomes active, and remove it when it is cancelled.
// OBP-API only accepts operation ids from its newest version's resource docs (v7.0.0) in an API Collection, so the id names v7.0.0, although OBP-Stripe itself calls older versions.
const (
	demoCollectionName  = "stripe-demo"
	demoOperationID     = "OBPv7.0.0-getCustomersAtOneBank"
	demoProductCode     = "stripe-demo"
	demoProductName     = "Stripe demo"
	demoProductAmount   = "10.00"
	demoProductCurrency = "EUR"
)

// Session keys for the message shown on /setup after a form.
const (
	sessionSetupNotice  = "setup_notice"
	sessionSetupProblem = "setup_problem"
)

var (
	productCodePattern  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,50}$`)
	currencyCodePattern = regexp.MustCompile(`^[A-Z]{3}$`)
)

// SetupBank is a bank in the demo product form.
type SetupBank struct {
	BankID   string
	FullName string
}

// SetupCandidate is an API Product not yet billed by Stripe.
type SetupCandidate struct {
	BankID         string
	APIProductCode string
	Key            string
	Name           string
	Price          string
	// HasPrice is false when the product has no monthly price above zero, so Stripe could not bill it.
	HasPrice bool
}

// SetupAdmin is the part of /setup only a logged-in person sees.
type SetupAdmin struct {
	Username         string
	CSRFToken        string
	Banks            []SetupBank
	Candidates       []SetupCandidate
	LoadingProblem   string
	DemoCode         string
	DemoName         string
	DemoAmount       string
	DemoCurrency     string
	DemoOperationID  string
	DemoCollection   string
	DemoProductTaken bool

	// Roles are the Roles the forms need, with where the person holds or has requested each.
	Roles        []SetupRole
	RolesProblem string
	// EntitlementRequestsURL is the API Manager's page where an administrator approves requests, or empty when the API Manager's URL is not known.
	EntitlementRequestsURL string
}

// loadSetupAdmin reads the banks and the API Products the person can see, with their login.
func (app *App) loadSetupAdmin(ctx context.Context, accessToken string) SetupAdmin {
	admin := SetupAdmin{
		DemoCode: demoProductCode, DemoName: demoProductName, DemoAmount: demoProductAmount, DemoCurrency: demoProductCurrency,
		DemoOperationID: demoOperationID, DemoCollection: demoCollectionName,
	}
	banks, err := app.obpClient.listBanks(ctx, accessToken)
	if err != nil {
		admin.LoadingProblem = "Reading the banks failed: " + err.Error()
	}
	for _, bank := range banks {
		admin.Banks = append(admin.Banks, SetupBank{BankID: bank.ID, FullName: bank.FullName})
	}
	sort.Slice(admin.Banks, func(left, right int) bool { return admin.Banks[left].BankID < admin.Banks[right].BankID })

	products, err := app.obpClient.listAPIProductsAsUser(ctx, accessToken)
	if err != nil {
		admin.LoadingProblem = strings.TrimSpace(admin.LoadingProblem + " Reading the API Products failed: " + err.Error())
	}
	for _, product := range products {
		if product.APIProductCode == demoProductCode {
			admin.DemoProductTaken = true
		}
		// Products already billed by Stripe are listed above, in the table from the last check.
		if app.catalogue.cached(product.BankID, product.APIProductCode) != nil {
			continue
		}
		amount, _ := strconv.ParseFloat(strings.TrimSpace(product.MonthlySubscriptionAmount), 64)
		candidate := SetupCandidate{
			BankID: product.BankID, APIProductCode: product.APIProductCode,
			Key: productKey(product.BankID, product.APIProductCode), Name: product.Name,
			HasPrice: amount > 0 && product.MonthlySubscriptionCurrency != "",
		}
		if candidate.HasPrice {
			candidate.Price = strings.TrimSpace(product.MonthlySubscriptionAmount) + " " + product.MonthlySubscriptionCurrency + " a month"
		}
		admin.Candidates = append(admin.Candidates, candidate)
	}
	sort.Slice(admin.Candidates, func(left, right int) bool { return admin.Candidates[left].Key < admin.Candidates[right].Key })

	roles, err := app.loadSetupRoles(ctx, accessToken)
	if err != nil {
		admin.RolesProblem = err.Error()
	}
	admin.Roles = roles
	return admin
}

// handleSetupBillProduct gives an existing API Product the attribute BILLING_SYSTEM=stripe, with the person's login.
func (app *App) handleSetupBillProduct(writer http.ResponseWriter, request *http.Request) {
	_, accessToken, ok := app.requireLogin(writer, request)
	if !ok || !app.checkCSRF(writer, request) {
		return
	}
	bankID := strings.TrimSpace(request.PostFormValue("bank_id"))
	apiProductCode := strings.TrimSpace(request.PostFormValue("api_product_code"))
	ctx, cancel := context.WithTimeout(request.Context(), 60*time.Second)
	defer cancel()
	if err := app.obpClient.setBillingSystemStripe(ctx, accessToken, bankID, apiProductCode); err != nil {
		app.finishSetupForm(writer, request, "", fmt.Sprintf("Billing %s with Stripe failed: %v", productKey(bankID, apiProductCode), err), err)
		return
	}
	log.Printf("INFO: setup: %s is now billed by Stripe", productKey(bankID, apiProductCode))
	app.checkSetup(ctx)
	app.finishSetupForm(writer, request, fmt.Sprintf("%s is now billed by Stripe. If step 3 lists new Scopes for bank %s, grant them.", productKey(bankID, apiProductCode), bankID), "", nil)
}

// handleSetupDemoProduct creates the demo API Collection and an API Product billed by Stripe, with the person's login.
func (app *App) handleSetupDemoProduct(writer http.ResponseWriter, request *http.Request) {
	_, accessToken, ok := app.requireLogin(writer, request)
	if !ok || !app.checkCSRF(writer, request) {
		return
	}
	bankID := strings.TrimSpace(request.PostFormValue("bank_id"))
	apiProductCode := strings.TrimSpace(request.PostFormValue("api_product_code"))
	productName := strings.TrimSpace(request.PostFormValue("name"))
	amountText := strings.TrimSpace(request.PostFormValue("amount"))
	currency := strings.ToUpper(strings.TrimSpace(request.PostFormValue("currency")))
	amount, amountErr := strconv.ParseFloat(amountText, 64)
	switch {
	case bankID == "":
		app.finishSetupForm(writer, request, "", "Choose a bank for the demo product.", nil)
		return
	case !productCodePattern.MatchString(apiProductCode):
		app.finishSetupForm(writer, request, "", "The product code may only have letters, digits, dots, dashes and underscores, up to 50.", nil)
		return
	case productName == "":
		app.finishSetupForm(writer, request, "", "Give the demo product a name.", nil)
		return
	case amountErr != nil || amount <= 0:
		app.finishSetupForm(writer, request, "", "The monthly price must be a number above zero, for example 10.00.", nil)
		return
	case !currencyCodePattern.MatchString(currency):
		app.finishSetupForm(writer, request, "", "The currency must be a three-letter code, for example EUR.", nil)
		return
	}

	ctx, cancel := context.WithTimeout(request.Context(), 60*time.Second)
	defer cancel()
	collectionID, err := app.obpClient.ensureDemoCollection(ctx, accessToken)
	if err != nil {
		app.finishSetupForm(writer, request, "", "Making the API Collection "+demoCollectionName+" failed: "+err.Error(), err)
		return
	}
	product := map[string]any{
		"parent_api_product_code":       "",
		"name":                          productName,
		"category":                      "demo",
		"more_info_url":                 "",
		"terms_and_conditions_url":      "",
		"description":                   "A demo product, billed by Stripe through OBP-Stripe.",
		"collection_id":                 collectionID,
		"monthly_subscription_currency": currency,
		"monthly_subscription_amount":   strconv.FormatFloat(amount, 'f', 2, 64),
		"per_second_call_limit":         10,
		"per_minute_call_limit":         100,
		"per_hour_call_limit":           1000,
		"per_day_call_limit":            10000,
		"per_week_call_limit":           50000,
		"per_month_call_limit":          200000,
		"tags":                          []string{"demo"},
	}
	if err := app.obpClient.createAPIProduct(ctx, accessToken, bankID, apiProductCode, product); err != nil {
		app.finishSetupForm(writer, request, "", fmt.Sprintf("Creating the API Product %s failed: %v", productKey(bankID, apiProductCode), err), err)
		return
	}
	// The product is new, so it has no BILLING_SYSTEM yet: add the attribute without reading the product first.
	if err := app.obpClient.createBillingSystemStripe(ctx, accessToken, bankID, apiProductCode); err != nil {
		app.finishSetupForm(writer, request, "", fmt.Sprintf("The API Product %s was created, but giving it BILLING_SYSTEM=stripe failed: %v", productKey(bankID, apiProductCode), err), err)
		return
	}
	log.Printf("INFO: setup: created the demo product %s", productKey(bankID, apiProductCode))
	app.checkSetup(ctx)
	app.finishSetupForm(writer, request, fmt.Sprintf("Created %s, billed by Stripe at %s %s a month. Now grant the new Scopes for bank %s in step 3.", productKey(bankID, apiProductCode), strconv.FormatFloat(amount, 'f', 2, 64), currency, bankID), "", nil)
}

// finishSetupForm keeps the message for /setup and goes back there. When OBP no longer accepts the person's token, it asks them to log in again instead.
func (app *App) finishSetupForm(writer http.ResponseWriter, request *http.Request, notice, problem string, err error) {
	if err != nil && isOBPStatus(err, http.StatusUnauthorized) {
		app.loginAgain(writer, request)
		return
	}
	if problem != "" {
		problem += missingRoleHint(err)
	}
	session := app.session(request)
	session.Values[sessionSetupNotice] = notice
	session.Values[sessionSetupProblem] = problem
	app.saveSession(writer, request, session)
	http.Redirect(writer, request, "/setup", http.StatusSeeOther)
}

// takeSetupMessage returns the message a form left for /setup, and forgets it.
func (app *App) takeSetupMessage(writer http.ResponseWriter, request *http.Request) (string, string) {
	session := app.session(request)
	notice := sessionString(session, sessionSetupNotice)
	problem := sessionString(session, sessionSetupProblem)
	if notice == "" && problem == "" {
		return "", ""
	}
	delete(session.Values, sessionSetupNotice)
	delete(session.Values, sessionSetupProblem)
	app.saveSession(writer, request, session)
	return notice, problem
}

// OBPBank is a bank from GET /banks.
type OBPBank struct {
	ID       string `json:"id"`
	FullName string `json:"full_name"`
}

func (client *OBPClient) listBanks(ctx context.Context, userToken string) ([]OBPBank, error) {
	var response struct {
		Banks []OBPBank `json:"banks"`
	}
	err := client.asUser(ctx, userToken, http.MethodGet, obpV510+"/banks", nil, &response)
	return response.Banks, err
}

// listAPIProductsAsUser lists the API Products the person can see.
func (client *OBPClient) listAPIProductsAsUser(ctx context.Context, userToken string) ([]APIProduct, error) {
	var response struct {
		APIProducts []APIProduct `json:"api_products"`
	}
	err := client.asUser(ctx, userToken, http.MethodGet, obpV600+"/api-products", nil, &response)
	return response.APIProducts, err
}

func (client *OBPClient) createAPIProduct(ctx context.Context, userToken, bankID, apiProductCode string, product map[string]any) error {
	return client.asUser(ctx, userToken, http.MethodPost,
		obpV600+"/banks/"+pathEscape(bankID)+"/api-products/"+pathEscape(apiProductCode), product, nil)
}

// setBillingSystemStripe sets the product's BILLING_SYSTEM attribute to stripe: it updates the attribute if the product has one, and creates it if not.
func (client *OBPClient) setBillingSystemStripe(ctx context.Context, userToken, bankID, apiProductCode string) error {
	productPath := obpV600 + "/banks/" + pathEscape(bankID) + "/api-products/" + pathEscape(apiProductCode)
	var product APIProduct
	if err := client.asUser(ctx, userToken, http.MethodGet, productPath, nil, &product); err != nil {
		return err
	}
	for _, existing := range product.Attributes {
		if strings.EqualFold(existing.Name, "BILLING_SYSTEM") && existing.APIProductAttributeID != "" {
			return client.asUser(ctx, userToken, http.MethodPut, productPath+"/attributes/"+pathEscape(existing.APIProductAttributeID), billingSystemStripe, nil)
		}
	}
	return client.asUser(ctx, userToken, http.MethodPost, productPath+"/attribute", billingSystemStripe, nil)
}

// billingSystemStripe is the attribute that makes a product billed by Stripe.
var billingSystemStripe = map[string]any{"name": "BILLING_SYSTEM", "type": "STRING", "value": "stripe", "is_active": true}

// createBillingSystemStripe adds BILLING_SYSTEM=stripe to a product that has no BILLING_SYSTEM attribute, such as one just created.
func (client *OBPClient) createBillingSystemStripe(ctx context.Context, userToken, bankID, apiProductCode string) error {
	return client.asUser(ctx, userToken, http.MethodPost,
		obpV600+"/banks/"+pathEscape(bankID)+"/api-products/"+pathEscape(apiProductCode)+"/attribute", billingSystemStripe, nil)
}

// ensureDemoCollection returns the id of the person's demo API Collection, creating it and adding its endpoint if needed.
func (client *OBPClient) ensureDemoCollection(ctx context.Context, userToken string) (string, error) {
	var collection struct {
		APICollectionID string `json:"api_collection_id"`
	}
	err := client.asUser(ctx, userToken, http.MethodGet, obpV510+"/my/api-collections/name/"+pathEscape(demoCollectionName), nil, &collection)
	if err != nil {
		if isOBPStatus(err, http.StatusUnauthorized) {
			return "", err
		}
		createBody := map[string]any{"api_collection_name": demoCollectionName, "is_sharable": true, "description": "The endpoints of OBP-Stripe's demo product."}
		if err := client.asUser(ctx, userToken, http.MethodPost, obpV510+"/my/api-collections", createBody, &collection); err != nil {
			return "", err
		}
	}
	endpointPath := obpV510 + "/my/api-collections/" + pathEscape(demoCollectionName) + "/api-collection-endpoints"
	if err := client.asUser(ctx, userToken, http.MethodGet, endpointPath+"/"+pathEscape(demoOperationID), nil, nil); err != nil {
		if isOBPStatus(err, http.StatusUnauthorized) {
			return "", err
		}
		if err := client.asUser(ctx, userToken, http.MethodPost, endpointPath, map[string]string{"operation_id": demoOperationID}, nil); err != nil {
			return "", err
		}
	}
	return collection.APICollectionID, nil
}
