package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/ioutil"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gorilla/sessions"
	"github.com/joho/godotenv"
	"github.com/stripe/stripe-go/v76"
	portalsession "github.com/stripe/stripe-go/v76/billingportal/session"
	stripesession "github.com/stripe/stripe-go/v76/checkout/session"
	"github.com/stripe/stripe-go/v76/customer"
	"github.com/stripe/stripe-go/v76/price"
	"github.com/stripe/stripe-go/v76/subscription"
	"github.com/stripe/stripe-go/v76/webhook"
	"golang.org/x/oauth2"
	//obp "github.com/tawoe/obp-go-sdk"
)

var (
	// Initiate Oauth Configuration, auth and token URLS are overwritten by values in .env
	oauthConfig = &oauth2.Config{
		Endpoint: oauth2.Endpoint{
			AuthURL:  "https://test-oauth2.openbankproject.com/hydra-public/oauth2/auth",
			TokenURL: "https://test-oauth2.openbankproject.com/hydra-public/oauth2/token",
		},
		Scopes: []string{"openid", "ReadAccountsBasic", "ReadAccountsDetail"},
	}
)

var (
	// key must be 16, 24 or 32 bytes long (AES-128, AES-192 or AES-256)
	store *sessions.CookieStore
)

// Set up map for storing OAuth States
type StateInfo struct {
	Timestamp time.Time
}

// This map will store the state values generated during /login
var stateMap = make(map[string]StateInfo)

// Initialise variable to hold the servers OBP direct login token
var serverDirectLoginToken string

//TODO: there are loads of user attribute structs here, can we make them all into one or does that break the code?

type OBPUserData struct {
	UserID         string                        `json:"user_id"`
	Email          string                        `json:"email"`
	ProviderID     string                        `json:"provider_id"`
	Provider       string                        `json:"provider"`
	Username       string                        `json:"username"`
	UserAttributes []OBPNonPersonalUserAttribute `json:"user_attributes"`
}

type Entitlement struct {
	EntitlementID string `json:"entitlement_id"`
	RoleName      string `json:"role_name"`
	BankID        string `json:"bank_id"`
	UserID        string `json:"user_id"`
}

type HomePageInfo struct {
	Authenticated         bool
	IsSubscribed          bool
	OBPUserName           string
	SubscriptionPlan      string
	SubscriptionCancelled bool
	BillingDate           string
	StripeCustomerID      string
	SubscriptionAttribute string
	Entitlements          []Entitlement
}

type OBPNonPersonalUserAttribute struct {
	// ID assigned by OBP after attribute is set on a user
	UserAttributeID string `json:"user_attribute_id"`
	// Name must be in all caps and with underscores i.e. STRIPE_CUSTOMER_ID
	Name string `json:"name"`
	// Type must be in all caps and be one of "STRING", "INTEGER", "DOUBLE" or DATE_WITH_DAY"
	Type string `json:"type"`
	// Value is the value of the attribute, will be converted according to the Type
	Value string `json:"value"`
	// Defines whether the attribute can be changed by the user, for Non Personal attributes this is false
	IsPersonal bool `json:"is_personal"`
	// Date and time when the attribute was created
	InsertDate time.Time `json:"insert_date"`
}

func main() {

	//Load environment variable
	if err := godotenv.Load(); err != nil {
		log.Fatalf("godotenv.Load: %v", err)
	}

	var err error
	// Obtain direct login token for Server to communicate with OBP
	serverDirectLoginToken, err = directLogin(os.Getenv("DIRECT_LOGIN_USERNAME"), os.Getenv("DIRECT_LOGIN_PASSWORD"), os.Getenv("DIRECT_LOGIN_CONSUMER_KEY"))
	if err != nil {
		log.Panicf("Could not obtain a server-side Direct Login Token: %s", err)
	}
	log.Printf("In main function: %s", serverDirectLoginToken)

	// Validate that the obpstripe user has the required entitlements
	validateOBPStripeUserEntitlements(serverDirectLoginToken)

	// Create session cookie store
	key := []byte(os.Getenv("SESSION_SECRET"))
	store = sessions.NewCookieStore(key)

	// set the webhook signing secret key
	stripe.Key = os.Getenv("STRIPE_SECRET_KEY")

	// Set up Oauth Config from .env
	oauthConfig.ClientID = os.Getenv("OAUTH_CLIENT_ID")
	oauthConfig.ClientSecret = os.Getenv("OAUTH_CLIENT_SECRET")
	oauthConfig.RedirectURL = os.Getenv("DOMAIN") + "/callback"
	oauthConfig.Endpoint.AuthURL = os.Getenv("OAUTH_AUTH_URL")
	oauthConfig.Endpoint.TokenURL = os.Getenv("OAUTH_TOKEN_URL")

	// Handle Serving static files
	http.Handle("/static/", http.StripPrefix("/static/", http.FileServer(http.Dir(os.Getenv("STATIC_DIR")))))

	// Handlers for the different URLs
	http.HandleFunc("/", handleHomePage)
	http.HandleFunc("/config", handleConfig)
	http.HandleFunc("/callback", handleOauthCallback)
	http.HandleFunc("/login", handleOauthLogin)
	http.HandleFunc("/logout", handleLogout)
	http.HandleFunc("/direct-login", handleDirectLogin)
	http.HandleFunc("/create-checkout-session", handleCreateCheckoutSession)
	http.HandleFunc("/checkout-session", handleCheckoutSession)
	http.HandleFunc("/customer-portal", handleCustomerPortal)
	http.HandleFunc("/webhook/subscriptions", handleSubscriptionsWebhook)
	http.HandleFunc("/status", handleStatus)
	http.HandleFunc("/status.json", handleStatus)
	addr := "0.0.0.0:4242"
	log.Printf("Listening on %s ...", addr)
	log.Fatal(http.ListenAndServe(addr, nil))
}

func handleHomePage(w http.ResponseWriter, r *http.Request) {
	// Create a new session
	session, err := store.Get(r, "SESSION")
	session.Options = &sessions.Options{
		MaxAge:   3600,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteNoneMode,
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// Data to construct hoe page template
	var data HomePageInfo

	// Get data from the session to create the template, these are set during log in
	if session.Values["authenticated"] != nil {
		data.Authenticated = session.Values["authenticated"].(bool)

		// Retrieve OBP_USER_ID and username from session
		OBP_USER_ID := session.Values["OBP_USER_ID"].(string)
		OBP_USERNAME := ""
		if session.Values["OBP_USERNAME"] != nil {
			OBP_USERNAME = session.Values["OBP_USERNAME"].(string)
		}

		/* DEBUG

		err = DeleteNonPersonalUserAttributeByName("SUBSCRIPTION", session.Values["OBP_USER_ID"].(string), serverDirectLoginToken)
		if err != nil {
			log.Printf("error deleting customer subscription: %s", err)
		}
		err = DeleteNonPersonalUserAttributeByName("STRIPE_SUBSCRIPTION_ID", session.Values["OBP_USER_ID"].(string), serverDirectLoginToken)
		if err != nil {
			log.Printf("error deleting customer subscription: %s", err)
		}

		*/

		// Get STRIPE_CUSTOMER_ID attribute for display panel
		stripeCustomerID, err := getOBPUserAttribute("STRIPE_CUSTOMER_ID", OBP_USER_ID, serverDirectLoginToken)
		if err != nil {
			log.Printf("INFO: Home page - User %s (%s) does not have STRIPE_CUSTOMER_ID attribute (new user or not subscribed yet)",
				OBP_USER_ID, OBP_USERNAME)
		}
		if stripeCustomerID == "" {
			data.StripeCustomerID = "None"
		} else {
			data.StripeCustomerID = stripeCustomerID
		}

		// Get user entitlements for display panel
		entitlementsResponse := struct {
			List []Entitlement `json:"list"`
		}{}
		resp, err := callOBP(fmt.Sprintf("/obp/v5.1.0/users/%s/entitlements", OBP_USER_ID), "GET", nil, serverDirectLoginToken, true)
		if err != nil {
			log.Printf("error getting entitlements for home page: %s", err)
		} else {
			err = json.Unmarshal(resp, &entitlementsResponse)
			if err != nil {
				log.Printf("error unmarshalling entitlements for home page: %s", err)
			} else {
				data.Entitlements = entitlementsResponse.List
			}
		}

		// Check if user has an active subscription, set template data accordingly
		subscriptionAttribute, err := getOBPUserAttribute("SUBSCRIPTION", OBP_USER_ID, serverDirectLoginToken)
		if err != nil {
			log.Printf("INFO: Home page - User %s (%s) does not have SUBSCRIPTION attribute (not subscribed yet)",
				OBP_USER_ID, OBP_USERNAME)
		}

		// Set subscription attribute for display panel
		if subscriptionAttribute == "" {
			data.SubscriptionAttribute = "None"
		} else {
			data.SubscriptionAttribute = subscriptionAttribute
		}

		// If value of subscription attribute is not empty, display link to stripe customer portal
		if subscriptionAttribute != "" {
			data.IsSubscribed = true
			data.SubscriptionPlan = subscriptionAttribute
			// Check if subscription will be cancelled at the billing period (i.e. the user has cancelled their subscription)

			stripe_subscription_ID, err := getOBPUserAttribute("STRIPE_SUBSCRIPTION_ID", OBP_USER_ID, serverDirectLoginToken)
			if stripe_subscription_ID != "" && err == nil {
				params := &stripe.SubscriptionParams{}
				stripeSubscription, err := subscription.Get(stripe_subscription_ID, params)
				if err != nil {
					log.Printf("error getting customer from stripe for home page: %s", err)
				}
				if stripeSubscription.CancelAtPeriodEnd {
					data.SubscriptionCancelled = true
					billingPeriodUTC := time.Unix(stripeSubscription.CurrentPeriodEnd, 0)
					year, month, day := billingPeriodUTC.Date()
					ordinalIndicator := getOrdinalIndicator(day)
					data.BillingDate = fmt.Sprintf("%d%s %s %d", day, ordinalIndicator, month.String(), year)
				}
			}
		} else {
			data.IsSubscribed = false
		}
		data.OBPUserName = session.Values["OBP_USERNAME"].(string)
	}

	// Render the template
	tmpl, err := template.ParseFiles(os.Getenv("TEMPLATE_DIR") + "/home.html")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// Render the template
	err = tmpl.Execute(w, data)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
}

func handleLoginPage(w http.ResponseWriter, r *http.Request) {
	// Handles the display of the direct login page, only required until we get Oauth working
	// Find the template
	tmpl, err := template.ParseFiles(os.Getenv("TEMPLATE_DIR") + "/login.html")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// Render the template
	err = tmpl.Execute(w, nil)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
}

func handleConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}

	// Fetch price details from Stripe
	basicPriceID := os.Getenv("BASIC_PRICE_ID")
	studentPriceID := os.Getenv("STUDENT_PRICE_ID")
	proPriceID := os.Getenv("PRO_PRICE_ID")

	// Helper function to get price amount and currency from Stripe
	getPriceInfo := func(priceID string) (amount int64, currency string, err error) {
		if priceID == "" {
			return 0, "usd", nil
		}
		p, err := price.Get(priceID, nil)
		if err != nil {
			log.Printf("Error fetching price %s: %v", priceID, err)
			return 0, "usd", err
		}
		return p.UnitAmount, string(p.Currency), nil
	}

	basicAmount, basicCurrency, _ := getPriceInfo(basicPriceID)
	studentAmount, studentCurrency, _ := getPriceInfo(studentPriceID)
	proAmount, proCurrency, _ := getPriceInfo(proPriceID)

	writeJSON(w, struct {
		PublishableKey  string `json:"publishableKey"`
		BasicPrice      string `json:"basicPrice"`
		BasicAmount     int64  `json:"basicAmount"`
		BasicCurrency   string `json:"basicCurrency"`
		StudentPrice    string `json:"studentPrice"`
		StudentAmount   int64  `json:"studentAmount"`
		StudentCurrency string `json:"studentCurrency"`
		ProPrice        string `json:"proPrice"`
		ProAmount       int64  `json:"proAmount"`
		ProCurrency     string `json:"proCurrency"`
	}{
		PublishableKey:  os.Getenv("STRIPE_PUBLISHABLE_KEY"),
		BasicPrice:      basicPriceID,
		BasicAmount:     basicAmount,
		BasicCurrency:   basicCurrency,
		StudentPrice:    studentPriceID,
		StudentAmount:   studentAmount,
		StudentCurrency: studentCurrency,
		ProPrice:        proPriceID,
		ProAmount:       proAmount,
		ProCurrency:     proCurrency,
	}, nil)
}

/*
The following code handles Oauth for OBP API. API_HOST needs to be set in the .env file in the /server directory.
*/
func generateRandomState() (string, error) {
	// Generates a random state for Oauth, this is needed to prevent CSRF
	bytes := make([]byte, 32)
	_, err := rand.Read(bytes)
	if err != nil {
		return "", err
	}
	return base64.URLEncoding.EncodeToString(bytes), nil
}

func handleOauthLogin(w http.ResponseWriter, r *http.Request) {
	/*
		Handle what happens when the "login" button is pressed
		Generate random state as a CSRF protection, store that state for later
		Redirect to authorization server
	*/
	state, err := generateRandomState()
	if err != nil {
		http.Error(w, "Failed to generate state: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// Store state in backend
	stateMap[state] = StateInfo{Timestamp: time.Now()}

	//verifier := oauth2.GenerateVerifier()
	//login_challenge := oauth2.S256ChallengeOption(verifier)

	url := oauthConfig.AuthCodeURL(state, oauth2.AccessTypeOffline)
	// Set the authentication method to 'private_key_jwt'

	http.Redirect(w, r, url, http.StatusFound)
}

func handleOauthCallback(w http.ResponseWriter, r *http.Request) {
	/*
		Handle what happens after authorization on the oauth2 server
		Check that returned state is same as the original state to prevent CSRF, then clear it
		Obtain the auth code from the url parameters
		Exchange the auth code for the access token
	*/
	// Start a new session
	session, err := store.Get(r, "SESSION")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// Validate that the state matches the expected value
	state := r.FormValue("state")
	if state == "" {
		http.Error(w, "Missing state parameter", http.StatusBadRequest)
		return
	}
	stateInfo, exists := stateMap[state]
	if !exists || time.Since(stateInfo.Timestamp) > 5*time.Minute {
		http.Error(w, "Invalid state parameter", http.StatusBadRequest)
		return
	}

	// Clear the state
	defer delete(stateMap, state)

	// Get the auth code from the url parameters
	code := r.FormValue("code")

	// Exchange the auth code for the access token
	token, err := oauthConfig.Exchange(context.Background(), code)
	if err != nil {
		http.Error(w, "Failed to exchange token: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// Obtain OBP USER from OAuth2 provider
	oauthUserJSON, err := callOBP("/obp/v5.0.0/users/current", "GET", nil, token.Extra("id_token").(string), false)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		log.Println(err)
	}
	var currentUserData OBPUserData
	err = json.Unmarshal(oauthUserJSON, &currentUserData)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// Use username to get OBP User ID from OBP provider
	log.Printf("INFO: OAuth callback - User logged in: UserID=%s, Username=%s, Email=%s",
		currentUserData.UserID, currentUserData.Username, currentUserData.Email)

	session.Values["OBP_USER_ID"] = currentUserData.UserID

	// Once the OBP user ID is successfully obtained, set authenticated status in the session, store the access token
	if token.AccessToken != "" && currentUserData.UserID != "" {
		session.Values["authenticated"] = true
		session.Values["Oauth2-AccessToken"] = token.Extra("id_token")
	}

	// Obtain other info on User from OBP using direct login and OBP-Stripe-user
	//TODO: for whatever reason, we are not getting the user email from OBP, we should use this email to autofill the stripe billing page
	userEndpointUrl := fmt.Sprintf("/obp/v5.0.0/users/user_id/%s", currentUserData.UserID)
	userJSON, err := callOBP(userEndpointUrl, "GET", nil, serverDirectLoginToken, true)
	if err != nil {
		//TODO: this currently shows an error page to the end user, but the user should not be able to see the OBP error message
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	err = json.Unmarshal(userJSON, &currentUserData)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	session.Values["OBP_USERNAME"] = currentUserData.Username

	err = session.Save(r, w)
	if err != nil {
		log.Printf("Error saving session values: %s", err)
	}

	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func handleDirectLogin(w http.ResponseWriter, r *http.Request) {
	// Retrieve Session
	session, err := store.Get(r, "SESSION")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if r.Method != "POST" {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}

	// Retrieve Direct Login Credentials From Form
	r.ParseForm()
	username := r.PostFormValue("username")
	password := r.PostFormValue("password")
	consumerID := r.PostFormValue("consumerID")

	// Get Direct Login Token
	// TODO: Return error on page if direct login credentials are incorrect
	token, err := directLogin(username, password, consumerID)
	if err != nil {
		log.Printf("Error obtaining direct login token: %s", err)
	}

	if token != "" {
		session.Values["authenticated"] = true
	}

	// Get information on OBP User like ID, Username, Email etc.
	userJSON, err := callOBP("/obp/v5.0.0/users/current", "GET", nil, token, true)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	var currentUserData OBPUserData
	err = json.Unmarshal(userJSON, &currentUserData)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	session.Values["OBP_USER_ID"] = currentUserData.UserID
	session.Values["OBP_USERNAME"] = currentUserData.Username
	session.Values["email"] = currentUserData.Email

	//log.Printf("session values at dl: %#v", session.Values)
	err = session.Save(r, w)
	if err != nil {
		log.Printf("Error saving session values: %s", err)
	}

	// Redirect Back to home page
	http.Redirect(w, r, "/", http.StatusSeeOther)

}

func handleLogout(w http.ResponseWriter, r *http.Request) {
	// Get the session
	session, err := store.Get(r, "SESSION")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// Revoke user authentication
	session.Values["authenticated"] = false

	// Destroy the session
	session.Options.MaxAge = -1

	// Save the session to persist the changes and destroy it
	err = session.Save(r, w)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	//TODO: end session on oauth2 endpoint and logout (revoke access?) See config below:
	/*
		"revocation_endpoint":"https://apisandbox-oauth2.openbankproject.com/hydra-public/oauth2/revoke","backchannel_logout_supported":true,"backchannel_logout_session_supported":true,"frontchannel_logout_supported":true,"frontchannel_logout_session_supported":true,"end_session_endpoint":"https://apisandbox-oauth2.openbankproject.com/hydra-public/oauth2/sessions/logout"
	*/

	// Redirect the user to the home page
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func directLogin(username string, password string, consumerKey string) (token string, err error) {
	// Handles Direct Login
	// This is terrible security and needs to be changed to OAuth2 ASAP
	// Using now because OAuth2 is broken
	directLoginUrl := os.Getenv("API_HOST") + "/my/logins/direct"

	request, err := http.NewRequest("POST", directLoginUrl, nil)

	if err != nil {
		log.Printf("Error creating request: %s", err)
	}

	// Create the required headers
	directLoginHeader := fmt.Sprintf("username=%s, password=%s, consumer_key=%s", username, password, consumerKey)
	request.Header = http.Header{
		"content-type": {"application/json"},
		"directlogin":  {directLoginHeader},
	}

	// send the request
	client := &http.Client{}
	response, err := client.Do(request)
	if err != nil {
		fmt.Println(err)
	}
	responseBody, err := io.ReadAll(response.Body)
	if err != nil {
		fmt.Println(err)
	} else if response.StatusCode < 200 || response.StatusCode >= 300 {
		err = fmt.Errorf("Error in direct login: %s", responseBody)
		return
	}

	type tokenResponse struct {
		Token string
	}
	// Unpack JSON response into golang
	var directLoginResponse tokenResponse
	json.Unmarshal(responseBody, &directLoginResponse)

	return directLoginResponse.Token, nil
}

func handleCreateCheckoutSession(w http.ResponseWriter, r *http.Request) {
	session, err := store.Get(r, "SESSION")
	if err != nil {
		log.Printf("Error retrieving session in checkout handler")
	}
	// Check if user is authenticated
	if auth, ok := session.Values["authenticated"].(bool); !ok || !auth {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	//Retrieve OBP_USER_ID, TODO: return error if not
	obp_user_ID := session.Values["OBP_USER_ID"]

	if obp_user_ID == nil {
		log.Printf("Error retrieving OBP_USER_ID from session: %s", err)
		http.Error(w, "Checkout session failed.", http.StatusInternalServerError)
	}

	if r.Method != "POST" {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}

	// Check if user is already a stripe customer for the checkout session params
	stripe_customer_ID, err := getOBPUserAttribute("STRIPE_CUSTOMER_ID", obp_user_ID.(string), serverDirectLoginToken)
	if err != nil {
		log.Printf("INFO: Create checkout - User %s does not have STRIPE_CUSTOMER_ID (new customer), will create during checkout",
			obp_user_ID.(string))
	} else if stripe_customer_ID != "" {
		log.Printf("INFO: Create checkout - User %s already has Stripe Customer ID: %s",
			obp_user_ID.(string), stripe_customer_ID)
	}

	// Create stripe checkout session
	r.ParseForm()
	priceId := r.PostFormValue("priceId")

	params := &stripe.CheckoutSessionParams{}
	if stripe_customer_ID != "" {
		params = &stripe.CheckoutSessionParams{
			SuccessURL: stripe.String(os.Getenv("DOMAIN") + "/success.html?session_id={CHECKOUT_SESSION_ID}"),
			CancelURL:  stripe.String(os.Getenv("DOMAIN") + "/canceled.html"),
			Mode:       stripe.String(string(stripe.CheckoutSessionModeSubscription)),
			Customer:   &stripe_customer_ID,
			LineItems: []*stripe.CheckoutSessionLineItemParams{
				{
					Price:    stripe.String(priceId),
					Quantity: stripe.Int64(1),
				},
			},
			// AutomaticTax: &stripe.CheckoutSessionAutomaticTaxParams{Enabled: stripe.Bool(true)},
		}
	} else {
		params = &stripe.CheckoutSessionParams{
			SuccessURL: stripe.String(os.Getenv("DOMAIN") + "/success.html?session_id={CHECKOUT_SESSION_ID}"),
			CancelURL:  stripe.String(os.Getenv("DOMAIN") + "/canceled.html"),
			Mode:       stripe.String(string(stripe.CheckoutSessionModeSubscription)),
			LineItems: []*stripe.CheckoutSessionLineItemParams{
				{
					Price:    stripe.String(priceId),
					Quantity: stripe.Int64(1),
				},
			},
			// AutomaticTax: &stripe.CheckoutSessionAutomaticTaxParams{Enabled: stripe.Bool(true)},
		}
	}

	// Pass OBP USER ID to stripe checkout session
	params.AddMetadata("OBP_USER_ID", obp_user_ID.(string))

	s, err := stripesession.New(params)
	if err != nil {
		writeJSON(w, nil, err)
		return
	}
	http.Redirect(w, r, s.URL, http.StatusSeeOther)
}

func handleCheckoutSession(w http.ResponseWriter, r *http.Request) {
	//session, err := store.Get(r, "SESSION")
	//if err != nil {
	//log.Printf("Error retrieving session in checkout handler")
	//}
	if r.Method != "GET" {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}

	type userInfo struct {
		obpUserID        string
		stripeCustomerID string
		subscriptionID   string
	}

	sessionID := r.URL.Query().Get("sessionId")
	s, err := stripesession.Get(sessionID, nil)

	checkedOutUser := userInfo{
		obpUserID:        s.Metadata["OBP_USER_ID"],
		stripeCustomerID: s.Customer.ID,
		subscriptionID:   s.Subscription.ID,
	}

	log.Printf("Checked out user data: %#v", checkedOutUser)

	// Log in directly to OBP with stripe admin credentials
	token, err := directLogin(os.Getenv("DIRECT_LOGIN_USERNAME"), os.Getenv("DIRECT_LOGIN_PASSWORD"), os.Getenv("DIRECT_LOGIN_CONSUMER_KEY"))
	if err != nil {
		log.Printf("Error getting stripe server to direct login to OBP API: %s", err)
		// If server cannot log in, we should store checkedOutUser details for later when it can
	}

	// Add stripe customer ID and subscription ID to OBP User
	endpointUrl := fmt.Sprintf("/obp/v5.1.0/users/%s/non-personal/attributes", checkedOutUser.obpUserID)
	customerIdJson, err := json.Marshal(
		map[string]string{
			"name":  "stripe_customer_ID",
			"type":  "STRING",
			"value": checkedOutUser.stripeCustomerID,
		},
	)
	if err != nil {
		log.Printf("Error creating JSON for OBP request: %s", err)
	}
	_, err = callOBP(endpointUrl, "POST", customerIdJson, token, true)
	if err != nil {
		log.Printf("Error sending subscription details to OBP API: %s", err)
	}

	id, err := getOBPUserAttribute("stripe_customer_ID", checkedOutUser.obpUserID, token)
	if err != nil {
		log.Printf("Error getting stripe customerID from OBP: %s", err)
	}
	fmt.Println(id)

	writeJSON(w, s, err)
}

func handleCustomerPortal(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}

	// Get session
	session, err := store.Get(r, "SESSION")
	if err != nil {
		log.Printf("Error retrieving session in checkout handler")
	}
	// Check if user is authenticated
	if auth, ok := session.Values["authenticated"].(bool); !ok || !auth {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	// Retrieve stripe customer ID from OBP
	stripe_customer_ID, err := getOBPUserAttribute("STRIPE_CUSTOMER_ID", session.Values["OBP_USER_ID"].(string), serverDirectLoginToken)
	if err != nil {
		log.Printf("Error getting stripe customer ID from OBP: %s", err)
	}

	// The URL to which the user is redirected when they are done managing
	// billing in the portal.
	returnURL := os.Getenv("DOMAIN")

	// Create a new customer portal session
	params := &stripe.BillingPortalSessionParams{
		Customer:  stripe.String(stripe_customer_ID),
		ReturnURL: stripe.String(returnURL),
	}
	ps, _ := portalsession.New(params)

	http.Redirect(w, r, ps.URL, http.StatusSeeOther)
}

func handleSubscriptionsWebhook(w http.ResponseWriter, r *http.Request) {
	log.Printf("INFO: Webhook endpoint called - Method: %s, RemoteAddr: %s", r.Method, r.RemoteAddr)

	// Reject non-POST requests
	if r.Method != "POST" {
		log.Printf("WARNING: Webhook - Invalid method %s from %s, only POST is allowed", r.Method, r.RemoteAddr)
		http.Error(w, "Webhook endpoint only accepts POST requests", http.StatusMethodNotAllowed)
		return
	}

	const MaxBodyBytes = int64(65536)
	bodyReader := http.MaxBytesReader(w, r.Body, MaxBodyBytes)
	payload, err := ioutil.ReadAll(bodyReader)
	if err != nil {
		log.Printf("ERROR: Webhook - Error reading request body: %v", err)
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}

	// Verify webhook signature
	endpointSecret := os.Getenv("STRIPE_WEBHOOK_SECRET")
	signatureHeader := r.Header.Get("Stripe-Signature")
	event, err := webhook.ConstructEvent(payload, signatureHeader, endpointSecret)
	if err != nil {
		log.Printf("ERROR: Webhook - Signature verification failed: %v", err)
		w.WriteHeader(http.StatusBadRequest) // Return a 400 error on a bad signature
		return
	}

	log.Printf("INFO: Webhook received - Event Type: %s, Event ID: %s", event.Type, event.ID)

	// Listens for incoming webhook events, decide what to do based on the event type.
	switch event.Type {
	case "customer.created":
		var cust stripe.Customer
		err := json.Unmarshal(event.Data.Raw, &cust)
		if err != nil {
			log.Printf("ERROR: Webhook - customer.created - Error parsing JSON: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		log.Printf("INFO: Webhook - customer.created - Stripe Customer created: %s", cust.ID)

	case "customer.subscription.updated":
		var stripeSubscription stripe.Subscription
		err := json.Unmarshal(event.Data.Raw, &stripeSubscription)
		if err != nil {
			log.Printf("ERROR: Webhook - customer.subscription.updated - Error parsing JSON: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		log.Printf("INFO: Webhook - customer.subscription.updated - Subscription: %s, Customer: %s, Status: %s, CancelAtPeriodEnd: %v",
			stripeSubscription.ID, stripeSubscription.Customer.ID, stripeSubscription.Status, stripeSubscription.CancelAtPeriodEnd)

		params := &stripe.CustomerParams{}
		cust, err := customer.Get(stripeSubscription.Customer.ID, params)
		if err != nil {
			log.Printf("ERROR: Webhook - customer.subscription.updated - Error getting customer %s: %v", stripeSubscription.Customer.ID, err)
		} else if cust.Metadata["OBP_USER_ID"] != "" {
			log.Printf("INFO: Webhook - customer.subscription.updated - OBP User: %s", cust.Metadata["OBP_USER_ID"])
		}

		if stripeSubscription.CancelAtPeriodEnd {
			log.Printf("INFO: Webhook - customer.subscription.updated - Subscription %s will be cancelled at period end", stripeSubscription.ID)
		}
	case "customer.subscription.deleted":
		var stripeSubscription stripe.Subscription
		err := stripeSubscription.UnmarshalJSON(event.Data.Raw)
		if err != nil {
			log.Printf("ERROR: Webhook - customer.subscription.deleted - Error parsing JSON: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		log.Printf("INFO: Webhook - customer.subscription.deleted - Processing deletion for Subscription: %s, Customer: %s",
			stripeSubscription.ID, stripeSubscription.Customer.ID)

		params := &stripe.CustomerParams{}
		cust, err := customer.Get(stripeSubscription.Customer.ID, params)
		if err != nil {
			log.Printf("ERROR: Webhook - customer.subscription.deleted - Error getting customer %s: %v", stripeSubscription.Customer.ID, err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		obpUserID := cust.Metadata["OBP_USER_ID"]
		log.Printf("INFO: Webhook - customer.subscription.deleted - OBP User: %s", obpUserID)

		err = DeleteNonPersonalUserAttributeByName("SUBSCRIPTION", obpUserID, serverDirectLoginToken)
		if err != nil {
			log.Printf("ERROR: Webhook - customer.subscription.deleted - Error deleting SUBSCRIPTION attribute for user %s: %v", obpUserID, err)
		} else {
			log.Printf("INFO: Webhook - customer.subscription.deleted - Successfully deleted SUBSCRIPTION attribute for user %s", obpUserID)
		}

		err = DeleteNonPersonalUserAttributeByName("STRIPE_SUBSCRIPTION_ID", obpUserID, serverDirectLoginToken)
		if err != nil {
			log.Printf("ERROR: Webhook - customer.subscription.deleted - Error deleting STRIPE_SUBSCRIPTION_ID attribute for user %s: %v", obpUserID, err)
		} else {
			log.Printf("INFO: Webhook - customer.subscription.deleted - Successfully deleted STRIPE_SUBSCRIPTION_ID attribute for user %s", obpUserID)
		}

		// Remove CanCreateBank entitlement
		log.Printf("INFO: Webhook - customer.subscription.deleted - Removing CanCreateBank entitlement for user %s", obpUserID)

		entitlementsResponse := struct {
			List []Entitlement `json:"list"`
		}{}

		resp, err := callOBP(fmt.Sprintf("/obp/v5.1.0/users/%s/entitlements", obpUserID), "GET", nil, serverDirectLoginToken, true)
		if err != nil {
			log.Printf("ERROR: Webhook - customer.subscription.deleted - Error getting entitlements for user %s: %v", obpUserID, err)
		}
		err = json.Unmarshal(resp, &entitlementsResponse)
		if err != nil {
			log.Printf("ERROR: Webhook - customer.subscription.deleted - Error unmarshalling entitlements response for user %s: %v", obpUserID, err)
		}

		var deleteID string
		for _, entitlement := range entitlementsResponse.List {
			if entitlement.RoleName == "CanCreateBank" {
				deleteID = entitlement.EntitlementID
				break
			}
		}

		if deleteID == "" {
			log.Printf("WARNING: Webhook - customer.subscription.deleted - CanCreateBank entitlement not found for user %s", obpUserID)
		} else {
			entitlementEndpointURL := fmt.Sprintf("/obp/v5.1.0/users/%s/entitlement/%s", obpUserID, deleteID)

			_, err = callOBP(entitlementEndpointURL, "DELETE", nil, serverDirectLoginToken, true)
			if err != nil {
				log.Printf("ERROR: Webhook - customer.subscription.deleted - Error deleting CanCreateBank entitlement %s for user %s: %v", deleteID, obpUserID, err)
			} else {
				log.Printf("INFO: Webhook - customer.subscription.deleted - Successfully deleted CanCreateBank entitlement for user %s", obpUserID)
			}
		}

		log.Printf("INFO: Webhook - customer.subscription.deleted - Completed processing for user %s", obpUserID)

	case "checkout.session.completed":
		// Unmarshal the stripe checkout session into go struct
		var sessionData stripe.CheckoutSession
		err = json.Unmarshal(event.Data.Raw, &sessionData)
		if err != nil {
			log.Printf("ERROR: Webhook - checkout.session.completed - Error parsing JSON: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		// Get everything we need from stripe to store in OBP
		stripe_customer_ID := sessionData.Customer.ID
		obp_user_ID := sessionData.Metadata["OBP_USER_ID"]
		stripe_subscription_ID := sessionData.Subscription.ID

		log.Printf("INFO: Webhook - checkout.session.completed - Processing checkout for OBP User: %s, Stripe Customer: %s, Subscription: %s",
			obp_user_ID, stripe_customer_ID, stripe_subscription_ID)

		// Check if user already has a stripe customer ID, if not Associate stripe customer ID with OBP
		resp, err := getOBPUserAttribute("STRIPE_CUSTOMER_ID", obp_user_ID, serverDirectLoginToken)
		if err != nil {
			log.Printf("WARNING: Webhook - checkout.session.completed - Error checking existing STRIPE_CUSTOMER_ID for user %s: %v", obp_user_ID, err)
		}

		if resp == "" {
			log.Printf("INFO: Webhook - checkout.session.completed - Creating STRIPE_CUSTOMER_ID attribute for user %s", obp_user_ID)
			_, err = CreateNonPersonalUserAttribute(
				OBPNonPersonalUserAttribute{
					Name:  "STRIPE_CUSTOMER_ID",
					Type:  "STRING",
					Value: stripe_customer_ID,
				},
				obp_user_ID,
				serverDirectLoginToken,
			)
			if err != nil {
				log.Printf("ERROR: Webhook - checkout.session.completed - Error creating STRIPE_CUSTOMER_ID attribute for user %s: %v", obp_user_ID, err)
			} else {
				log.Printf("INFO: Webhook - checkout.session.completed - Successfully created STRIPE_CUSTOMER_ID attribute for user %s with value %s", obp_user_ID, stripe_customer_ID)
			}
		} else {
			log.Printf("INFO: Webhook - checkout.session.completed - User %s already has STRIPE_CUSTOMER_ID: %s", obp_user_ID, resp)
		}

		// Associate OBP User ID with stripe customer (so we can use it in subsequent webhook events)
		log.Printf("INFO: Webhook - checkout.session.completed - Linking OBP User %s to Stripe Customer %s", obp_user_ID, stripe_customer_ID)
		customerParams := &stripe.CustomerParams{}
		customerParams.AddMetadata("OBP_USER_ID", obp_user_ID)
		_, err = customer.Update(stripe_customer_ID, customerParams)
		if err != nil {
			log.Printf("ERROR: Webhook - checkout.session.completed - Error linking OBP User %s to Stripe Customer %s: %v", obp_user_ID, stripe_customer_ID, err)
		} else {
			log.Printf("INFO: Webhook - checkout.session.completed - Successfully linked OBP User %s to Stripe Customer %s", obp_user_ID, stripe_customer_ID)
		}

		// Associate stripe subscription ID with OBP
		log.Printf("INFO: Webhook - checkout.session.completed - Creating STRIPE_SUBSCRIPTION_ID attribute for user %s", obp_user_ID)
		_, err = CreateNonPersonalUserAttribute(
			OBPNonPersonalUserAttribute{
				Name:  "STRIPE_SUBSCRIPTION_ID",
				Type:  "STRING",
				Value: stripe_subscription_ID,
			},
			obp_user_ID,
			serverDirectLoginToken,
		)
		if err != nil {
			log.Printf("ERROR: Webhook - checkout.session.completed - Error creating STRIPE_SUBSCRIPTION_ID attribute for user %s: %v", obp_user_ID, err)
		} else {
			log.Printf("INFO: Webhook - checkout.session.completed - Successfully created STRIPE_SUBSCRIPTION_ID attribute for user %s with value %s", obp_user_ID, stripe_subscription_ID)
		}

		// Retrieve subscription from stripe, to check if it is active
		params := &stripe.SubscriptionParams{}
		stripeSubscription, err := subscription.Get(stripe_subscription_ID, params)
		if err != nil {
			log.Printf("ERROR: Webhook - checkout.session.completed - Error retrieving subscription %s for user %s: %v", stripe_subscription_ID, obp_user_ID, err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		log.Printf("INFO: Webhook - checkout.session.completed - Subscription %s status: %s", stripe_subscription_ID, stripeSubscription.Status)

		if stripeSubscription.Status == "active" {
			// We can now provision the user with the CanCreateBank Role
			log.Printf("INFO: Webhook - checkout.session.completed - Granting CanCreateBank entitlement to user %s", obp_user_ID)
			endpointUrl := fmt.Sprintf("/obp/v5.1.0/users/%s/entitlements", obp_user_ID)
			entitlementJSON, err := json.Marshal(
				map[string]string{
					"bank_id":   "",
					"role_name": "CanCreateBank",
				},
			)
			if err != nil {
				log.Printf("ERROR: Webhook - checkout.session.completed - Error creating entitlement JSON for user %s: %v", obp_user_ID, err)
			}
			_, err = callOBP(endpointUrl, "POST", entitlementJSON, serverDirectLoginToken, true)
			if err != nil {
				log.Printf("ERROR: Webhook - checkout.session.completed - Error granting CanCreateBank entitlement to user %s: %v", obp_user_ID, err)
			} else {
				log.Printf("INFO: Webhook - checkout.session.completed - Successfully granted CanCreateBank entitlement to user %s", obp_user_ID)
			}

			// Add a NonPersonalUserAttribute of "SUBSCRIPTION"
			// For now we can call this "plan1", in future maybe different subscription plans will be added
			log.Printf("INFO: Webhook - checkout.session.completed - Creating SUBSCRIPTION attribute for user %s", obp_user_ID)
			_, err = CreateNonPersonalUserAttribute(
				OBPNonPersonalUserAttribute{
					Name:  "SUBSCRIPTION",
					Type:  "STRING",
					Value: "plan1",
				},
				obp_user_ID,
				serverDirectLoginToken,
			)
			if err != nil {
				log.Printf("ERROR: Webhook - checkout.session.completed - Error creating SUBSCRIPTION attribute for user %s: %v", obp_user_ID, err)
			} else {
				log.Printf("INFO: Webhook - checkout.session.completed - Successfully created SUBSCRIPTION attribute for user %s with value: plan1", obp_user_ID)
			}

			log.Printf("INFO: Webhook - checkout.session.completed - Successfully completed processing for user %s", obp_user_ID)
		} else {
			log.Printf("WARNING: Webhook - checkout.session.completed - Subscription %s is not active (status: %s), skipping entitlement grant for user %s", stripe_subscription_ID, stripeSubscription.Status, obp_user_ID)
		}

	case "invoice.paid":
		// The invoice.paid event can be used in conjucntion with the subscription status being "active" to give access to our product
		// We therefore check if the customer has a subscription and if it is currently active
		subscription_id := event.Data.Object["subscription"].(string)
		customer_id := event.Data.Object["customer"].(string)

		log.Printf("INFO: Webhook - invoice.paid - Processing invoice for Customer: %s, Subscription: %s", customer_id, subscription_id)

		params := &stripe.SubscriptionParams{}
		stripeSubscription, err := subscription.Get(subscription_id, params)
		if err != nil {
			log.Printf("ERROR: Webhook - invoice.paid - Error retrieving subscription %s: %v", subscription_id, err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		log.Printf("INFO: Webhook - invoice.paid - Subscription %s status: %s", subscription_id, stripeSubscription.Status)

		if stripeSubscription.Status == "active" {
			log.Printf("INFO: Webhook - invoice.paid - Subscription %s is active for customer %s", subscription_id, customer_id)
		}

	default:
		log.Printf("WARNING: Webhook - Unhandled event type: %s", event.Type)
	}

	log.Printf("INFO: Webhook - Successfully processed event %s (type: %s)", event.ID, event.Type)
}

type errResp struct {
	Error struct {
		Message string `json:"message"`
	} `json:"error"`
}

func prettyStringJSON(data interface{}) string {
	//Prints json in a nice format
	marshaled, err := json.MarshalIndent(data, "", "   ")
	if err != nil {
		log.Fatalf("marshaling error: %s", err)
	}
	return string(marshaled)
}

func writeJSON(w http.ResponseWriter, v interface{}, err error) {
	var respVal interface{}
	if err != nil {
		msg := err.Error()
		var serr *stripe.Error
		if errors.As(err, &serr) {
			msg = serr.Msg
		}
		w.WriteHeader(http.StatusBadRequest)
		var e errResp
		e.Error.Message = msg
		respVal = e
	} else {
		respVal = v
	}

	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(respVal); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		log.Printf("json.NewEncoder.Encode: %v", err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if _, err := io.Copy(w, &buf); err != nil {
		log.Printf("io.Copy: %v", err)
		return
	}
}

func getOrdinalIndicator(day int) string {
	switch day % 10 {
	case 1:
		if day%100 != 11 {
			return "st"
		}
	case 2:
		if day%100 != 12 {
			return "nd"
		}
	case 3:
		if day%100 != 13 {
			return "rd"
		}
	}
	return "th"
}

func callOBP(endpoint string, method string, body []byte, token string, directlogin bool) (responseBody []byte, err error) {
	/*
		Makes a call to OBP API given an endpoint, method, body, and authentication token
		Returns json responseBody to unmarshal as needed or an error
	*/

	if token == "" {
		return nil, fmt.Errorf("error in call to OBP, Auth token empty")
	}
	endpointString := os.Getenv("API_HOST") + endpoint

	request, err := http.NewRequest(method, endpointString, bytes.NewBuffer(body))
	if err != nil {
		log.Printf("Error creating HTTP request to OBP: %s", err)
		return nil, err
	}

	// Set direct login token in the header if it is set to true, if not default to Oauth
	if directlogin {
		request.Header = http.Header{
			"Content-Type": {"application/json"},
			"directlogin":  {fmt.Sprintf("token=%s", token)},
		}
	} else {
		request.Header = http.Header{
			"Content-Type":  {"application/json"},
			"Authorization": {fmt.Sprintf("Bearer %s", token)},
		}
	}

	// Send the request
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		log.Printf("Error sending request to OBP: %s\n", err)
		return nil, err
	}

	// Read the response
	responseBody, err = io.ReadAll(response.Body)
	if err != nil {
		log.Printf("Error reading response body: %s", err)
		return nil, err
	}

	if response.StatusCode > 300 {
		err := fmt.Errorf("OBP Returned an error: %s", string(responseBody))
		return nil, err
	}

	return responseBody, nil
}

func getOBPUserAttribute(attributeName string, userID string, auth_token string) (attribute string, err error) {
	/*
		Gets the value of a named user attribute for the user with userID.
		If no value is passed to attributeName, return a list of user attributes for the user.
	*/
	//Check if auth token has been passed
	if auth_token == "" {
		err = fmt.Errorf("auth token empty")
		return "", err
	}

	//Call obp endpoint
	endpoint := fmt.Sprintf("/obp/v5.1.0/users/%s/non-personal/attributes", userID)
	jsonResponse, err := callOBP(endpoint, "GET", nil, auth_token, true)

	var userData OBPUserData
	// Unpack JSON response into golang
	json_err := json.Unmarshal(jsonResponse, &userData)
	if json_err != nil {
		return "", err
	}
	if err != nil {
		log.Printf("Error getting user attributes: %s", err)
	}

	// Iterate over user attributes to find the one with the given attributeName, assign its value to attributeValue
	var attributeFound bool
	attributes := userData.UserAttributes
	for _, attribute := range attributes {
		if attribute.Name == attributeName {
			attributeFound = true
			return attribute.Value, nil
		}
	}

	if attributeName == "" || !attributeFound {
		// Return formatted string of attributes
		var formattedAttributes string
		for _, attribute := range userData.UserAttributes {
			formattedAttributes += fmt.Sprintf("[UserAttributeID: %s,\n Name: %s,\n Type: %s,\n Value: %s,\n Date: %s]\n",
				attribute.UserAttributeID, attribute.Name, attribute.Type, attribute.Value, attribute.InsertDate)
		}
		if !attributeFound {
			err = fmt.Errorf("error: attribute \"%s\" not found! Attributes currently set on this user: \n%s", attributeName, formattedAttributes)
			return "", err
		} else {
			return formattedAttributes, nil
		}
	}

	return "", nil
}

func CreateNonPersonalUserAttribute(attribute OBPNonPersonalUserAttribute, obp_user_ID string, auth_token string) (response []byte, err error) {
	/*
		Associates a non personal user attribute to an OBP user.
		Checks first to see if an attribute hasn't already been set.
	*/
	endpoint := fmt.Sprintf("/obp/v5.1.0/users/%s/non-personal/attributes", obp_user_ID)

	// Check if attribute does not already exist, return error if it does
	response, err = callOBP(endpoint, "GET", nil, auth_token, true)
	if err != nil {
		return nil, err
	}
	var userData OBPUserData
	json_err := json.Unmarshal(response, &userData)
	if json_err != nil {
		return nil, err
	}
	existingAttributes := userData.UserAttributes
	for _, existingAttribute := range existingAttributes {
		if attribute.Name == existingAttribute.Name {
			return nil, fmt.Errorf("attribute \"%s\" already exists on this user: %s", attribute.Name, prettyStringJSON(existingAttribute))
		}
	}

	attributeJSON, err := json.Marshal(attribute)

	if err != nil {
		return nil, fmt.Errorf("error creating JSON for OBP request: %s", err)
	}
	response, err = callOBP(endpoint, "POST", attributeJSON, auth_token, true)
	if err != nil {
		return nil, fmt.Errorf("error creating NonPersonalUserAttribute on OBP: %s", err)
	}

	return response, nil
}

func DeleteNonPersonalUserAttributeByName(attribute_name string, obp_user_ID string, auth_token string) error {

	endpoint := fmt.Sprintf("/obp/v5.1.0/users/%s/non-personal/attributes", obp_user_ID)
	resp, err := callOBP(endpoint, "GET", nil, auth_token, true)
	if err != nil {
		return err
	}

	var attributeResponse struct {
		UserAttributes []OBPNonPersonalUserAttribute `json:"user_attributes"`
	}

	json_err := json.Unmarshal(resp, &attributeResponse)
	if err != nil {
		return json_err
	}

	var delete_attr_ID string
	for i, attr := range attributeResponse.UserAttributes {
		if attr.Name == attribute_name {
			delete_attr_ID = attr.UserAttributeID
		} else if i == len(attributeResponse.UserAttributes)-1 && delete_attr_ID == "" {
			// If we loop through all the attributes and cannot find one with attribute_name
			return fmt.Errorf("could not find attribute with name %s", attribute_name)
		}
	}

	endpoint = fmt.Sprintf("/obp/v5.1.0/users/%s/non-personal/attributes/%s", obp_user_ID, delete_attr_ID)
	_, err = callOBP(endpoint, "DELETE", nil, auth_token, true)
	if err != nil {
		return fmt.Errorf("error attribute %s with attribute ID %s", attribute_name, delete_attr_ID)
	}

	return nil

}

func validateOBPStripeUserEntitlements(auth_token string) {
	/*
		Validates that the obpstripe user has all the required entitlements to function properly.
		Logs INFO for success and WARNING for missing entitlements.
	*/

	// Required roles for the obpstripe service account
	requiredRoles := []string{
		"CanCreateNonPersonalUserAttribute",
		"CanDeleteNonPersonalUserAttribute",
		"CanGetNonPersonalUserAttributes",
		"CanCreateEntitlementAtAnyBank",
		"CanDeleteEntitlementAtAnyBank",
		"CanGetEntitlementsForAnyUserAtAnyBank",
	}

	// Get current user information to get user ID
	currentUserJSON, err := callOBP("/obp/v5.0.0/users/current", "GET", nil, auth_token, true)
	if err != nil {
		log.Printf("WARNING: Could not validate obpstripe user entitlements - failed to get current user: %s", err)
		return
	}

	var currentUser OBPUserData
	err = json.Unmarshal(currentUserJSON, &currentUser)
	if err != nil {
		log.Printf("WARNING: Could not validate obpstripe user entitlements - failed to unmarshal user data: %s", err)
		return
	}

	// Get entitlements for the current user (obpstripe)
	entitlementsResponse := struct {
		List []Entitlement `json:"list"`
	}{}

	resp, err := callOBP(fmt.Sprintf("/obp/v5.1.0/users/%s/entitlements", currentUser.UserID), "GET", nil, auth_token, true)
	if err != nil {
		log.Printf("WARNING: Could not validate obpstripe user entitlements - failed to get entitlements: %s", err)
		return
	}

	err = json.Unmarshal(resp, &entitlementsResponse)
	if err != nil {
		log.Printf("WARNING: Could not validate obpstripe user entitlements - failed to unmarshal entitlements: %s", err)
		return
	}

	// Create a map of existing roles for quick lookup
	existingRoles := make(map[string]bool)
	for _, entitlement := range entitlementsResponse.List {
		existingRoles[entitlement.RoleName] = true
	}

	// Check each required role
	var missingRoles []string
	for _, requiredRole := range requiredRoles {
		if existingRoles[requiredRole] {
			log.Printf("INFO: obpstripe user has required entitlement: %s", requiredRole)
		} else {
			log.Printf("WARNING: obpstripe user is missing required entitlement: %s", requiredRole)
			missingRoles = append(missingRoles, requiredRole)
		}
	}

	// Summary log
	if len(missingRoles) == 0 {
		log.Printf("INFO: obpstripe user validation successful - all required entitlements present")
	} else {
		log.Printf("WARNING: obpstripe user is missing %d required entitlement(s). The application may not function correctly.", len(missingRoles))
	}
}

// requiredEnvVars is the list of env vars that handleStatus checks.
// Order matters — it controls the order shown in the JSON/HTML output.
var requiredEnvVars = []string{
	"STRIPE_PUBLISHABLE_KEY",
	"STRIPE_SECRET_KEY",
	"BASIC_PRICE_ID",
	"STUDENT_PRICE_ID",
	"PRO_PRICE_ID",
	"DIRECT_LOGIN_USERNAME",
	"DIRECT_LOGIN_PASSWORD",
	"DIRECT_LOGIN_CONSUMER_KEY",
	"API_HOST",
	"DOMAIN",
	"TEMPLATE_DIR",
	"STATIC_DIR",
	"SESSION_SECRET",
	"OAUTH_CLIENT_ID",
	"OAUTH_CLIENT_SECRET",
	"OAUTH_AUTH_URL",
	"OAUTH_TOKEN_URL",
}

type envVarStatus struct {
	Name  string `json:"name"`
	OK    bool   `json:"ok"`
	Set   bool   `json:"set"`
	Valid bool   `json:"valid"`
}

type statusResponse struct {
	OK   bool           `json:"ok"`
	Vars []envVarStatus `json:"vars"`
}

// checkEnvVars inspects each required env var. A var is considered valid
// only if it is set AND contains no whitespace and no '#' — those are
// the symptoms of an inline-comment in a .env file (which dotenv loaders
// treat as part of the value), the bug that motivated this endpoint.
func checkEnvVars() statusResponse {
	resp := statusResponse{OK: true, Vars: make([]envVarStatus, 0, len(requiredEnvVars))}
	for _, name := range requiredEnvVars {
		v := os.Getenv(name)
		set := v != ""
		valid := set && !strings.ContainsAny(v, " \t#")
		if !valid {
			resp.OK = false
		}
		resp.Vars = append(resp.Vars, envVarStatus{Name: name, OK: valid, Set: set, Valid: valid})
	}
	return resp
}

func handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}

	resp := checkEnvVars()

	wantsJSON := strings.HasSuffix(r.URL.Path, ".json") ||
		strings.Contains(r.Header.Get("Accept"), "application/json")
	if wantsJSON {
		writeJSON(w, resp, nil)
		return
	}

	tmpl, err := template.ParseFiles(os.Getenv("TEMPLATE_DIR") + "/status.html")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := tmpl.Execute(w, resp); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}
