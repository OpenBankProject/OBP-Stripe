package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/ioutil"
	"log"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/gorilla/sessions"
	"github.com/joho/godotenv"
	"github.com/stripe/stripe-go/v73"
	portalsession "github.com/stripe/stripe-go/v73/billingportal/session"
	stripesession "github.com/stripe/stripe-go/v73/checkout/session"
	"github.com/stripe/stripe-go/v73/subscription"
	"github.com/stripe/stripe-go/v76/webhook"
	"golang.org/x/oauth2"
)

var (
	oauthConfig = &oauth2.Config{
		Endpoint: oauth2.Endpoint{
			AuthURL:  "https://test-oauth2.openbankproject.com/hydra-public/oauth2/auth",
			TokenURL: "https://test-oauth2.openbankproject.com/hydra-public/oauth2/token",
		},
		Scopes: []string{"ReadAccountsBasic", "ReadAccountsDetail"},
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

type OBPUserAttribute struct {
	UserAttributeID string    `json:"user_attribute_id"`
	Name            string    `json:"name"`
	Type            string    `json:"type"`
	Value           string    `json:"value"`
	InsertDate      time.Time `json:"insert_date"`
}

type OBPUserData struct {
	UserID         string             `json:"user_id"`
	Email          string             `json:"email"`
	ProviderID     string             `json:"provider_id"`
	Provider       string             `json:"provider"`
	Username       string             `json:"username"`
	UserAttributes []OBPUserAttribute `json:"user_attributes"`
}

func main() {

	//Load environment variable
	if err := godotenv.Load(); err != nil {
		log.Fatalf("godotenv.Load: %v", err)
	}

	// Create session cookie store
	key := []byte(os.Getenv("SESSION_SECRET"))
	store = sessions.NewCookieStore(key)

	stripe.Key = os.Getenv("STRIPE_SECRET_KEY")
	// For sample support and debugging, not required for production:
	stripe.SetAppInfo(&stripe.AppInfo{
		Name:    "stripe-samples/checkout-single-subscription",
		Version: "0.0.1",
		URL:     "https://github.com/stripe-samples/checkout-single-subscription",
	})

	// Set up Oauth Config from .env
	oauthConfig.ClientID = os.Getenv("OAUTH_CLIENT_ID")
	oauthConfig.ClientSecret = os.Getenv("OAUTH_CLIENT_SECRET")
	oauthConfig.RedirectURL = os.Getenv("DOMAIN") + "/callback"

	// Handlers for the different URLs
	http.Handle("/", http.FileServer(http.Dir(os.Getenv("STATIC_DIR"))))
	http.HandleFunc("/config", handleConfig)
	http.HandleFunc("/callback", handleOauthCallback)
	//http.HandleFunc("/login", handleOauthLogin)
	http.HandleFunc("/direct-login", handleDirectLogin)
	http.HandleFunc("/create-checkout-session", handleCreateCheckoutSession)
	http.HandleFunc("/checkout-session", handleCheckoutSession)
	http.HandleFunc("/customer-portal", handleCustomerPortal)
	http.HandleFunc("/webhook/subscriptions", handleSubscriptionsWebhook)
	addr := "0.0.0.0:4242"
	log.Printf("Listening on %s ...", addr)
	log.Fatal(http.ListenAndServe(addr, nil))
}

func handleConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, struct {
		PublishableKey string `json:"publishableKey"`
		BasicPrice     string `json:"basicPrice"`
		ProPrice       string `json:"proPrice"`
	}{
		PublishableKey: os.Getenv("STRIPE_PUBLISHABLE_KEY"),
		BasicPrice:     os.Getenv("BASIC_PRICE_ID"),
		ProPrice:       os.Getenv("PRO_PRICE_ID"),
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
	http.Redirect(w, r, url, http.StatusFound)
}

func handleDirectLogin(w http.ResponseWriter, r *http.Request) {
	// Retrieve Session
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

	// Get User ID of logged in user
	// Create HTTP request using GetCurrentUserID endpoint URL
	currentUserUrlString := os.Getenv("API_HOST") + "/obp/v5.1.0/users/current/user_id"
	request, err := http.NewRequest("GET", currentUserUrlString, nil)
	if err != nil {
		log.Println(err)
	}
	currentUserUrl, err := url.Parse(currentUserUrlString)
	if err != nil {
		panic(err)
	}
	request = request.WithContext(r.Context())
	request.URL = currentUserUrl

	// Set direct login token in the header
	request.Header = http.Header{
		"Content-Type": {"application/json"},
		"directlogin":  {fmt.Sprintf("token=%s", token)},
	}

	// Send the request
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		fmt.Printf("Error sending request to OBP: %s\n", err)
	}

	// Read the response
	responseBytes, err := io.ReadAll(response.Body)
	if err != nil {
		fmt.Printf("Error reading response body: %s", err)
	}

	// Unpack JSON response into golang
	var data map[string]interface{}
	json_err := json.Unmarshal(responseBytes, &data)
	if json_err != nil {
		fmt.Printf("Error unmarshalling JSON: %s", err)
	}

	currentUserID := data["user_id"].(string)

	session.Values["OBP_ID"] = currentUserID

	//log.Printf("session values at dl: %#v", session.Values)
	err = session.Save(r, w)
	if err != nil {
		log.Printf("Error saving session values: %s", err)
	}

	// Redirect Back to home page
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

func handleOauthCallback(w http.ResponseWriter, r *http.Request) {
	state := r.FormValue("state")
	if state == "" {
		http.Error(w, "Missing state parameter", http.StatusBadRequest)
		return
	}

	// Validate that the state matches the expected value
	stateInfo, exists := stateMap[state]
	if !exists || time.Since(stateInfo.Timestamp) > 5*time.Minute {
		http.Error(w, "Invalid state parameter", http.StatusBadRequest)
		return
	}

	// Clear the state
	delete(stateMap, state)

	code := r.FormValue("code")
	client_id := oauth2.SetAuthURLParam("client_id", os.Getenv("OAUTH_CLIENT_ID"))
	client_secret := oauth2.SetAuthURLParam("client_secret", os.Getenv("OAUTH_CLIENT_SECRET"))

	// Obtain the access token
	token, err := oauthConfig.Exchange(context.Background(), code, client_id, client_secret)
	if err != nil {
		http.Error(w, "Failed to exchange token: "+err.Error(), http.StatusInternalServerError)
		return
	}

	log.Println(token)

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

	//Retrieve OBP_ID, return error if not
	ID := session.Values["OBP_ID"]

	if ID == nil {
		log.Printf("Error retrieving OBP_USER_ID from session: %s", err)
		http.Error(w, "Checkout session failed.", http.StatusInternalServerError)
	}

	if r.Method != "POST" {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}

	// Create stripe checkout session
	r.ParseForm()
	priceId := r.PostFormValue("priceId")
	params := &stripe.CheckoutSessionParams{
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
	// Pass OBP USER ID to stripe checkout session
	params.AddMetadata("OBP_USER_ID", ID.(string))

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
	var checkedOutUser userInfo
	sessionID := r.URL.Query().Get("sessionId")
	s, err := stripesession.Get(sessionID, nil)
	checkedOutUser.stripeCustomerID = s.Customer.ID
	checkedOutUser.obpUserID = s.Metadata["OBP_USER_ID"]
	checkedOutUser.subscriptionID = s.Subscription.ID
	log.Printf("Checked out user data: %#v", checkedOutUser)

	// Log in directly to OBP with stripe admin credentials
	token, err := directLogin(os.Getenv("DIRECT_LOGIN_USERNAME"), os.Getenv("DIRECT_LOGIN_PASSWORD"), os.Getenv("DIRECT_LOGIN_CONSUMER_KEY"))
	if err != nil {
		log.Printf("Error getting stripe server to direct login to OBP API: %s", err)
		// If server cannot log in, we should store checkedOutUser details for later when it can
	}

	// Add stripe customer ID and subscription ID to OBP User
	endpointUrl := fmt.Sprintf("/obp/v5.1.0/users/%s/non-personal/attributes", checkedOutUser.obpUserID)
	jsonBody, err := json.Marshal(
		map[string]string{
			"name":               "stripe_customer_ID",
			"type":               "STRING",
			"stripe_customer_ID": checkedOutUser.stripeCustomerID,
		},
	)
	if err != nil {
		log.Printf("Error creating JSON for OBP request: %s", err)
	}

	fmt.Println(getOBPUserAttribute("some_attribute_that_doesnt_exist", checkedOutUser.obpUserID, token))

	// Assign new user attribute
	_, err = callOBP(endpointUrl, "POST", jsonBody, token)
	if err != nil {
		log.Printf("Error sending subscription details to OBP API: %s", err)
	}

	writeJSON(w, s, err)
}

func handleCustomerPortal(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	r.ParseForm()
	sessionID := r.PostFormValue("sessionId")[0:]

	// For demonstration purposes, we're using the Checkout session to retrieve the customer ID.
	// Typically this is stored alongside the authenticated user in your database.
	s, err := stripesession.Get(sessionID, nil)
	if err != nil {
		writeJSON(w, nil, err)
		return
	}

	// The URL to which the user is redirected when they are done managing
	// billing in the portal.
	returnURL := os.Getenv("DOMAIN")

	params := &stripe.BillingPortalSessionParams{
		Customer:  stripe.String(s.Customer.ID),
		ReturnURL: stripe.String(returnURL),
	}
	ps, _ := portalsession.New(params)

	http.Redirect(w, r, ps.URL, http.StatusSeeOther)
}

func handleSubscriptionsWebhook(w http.ResponseWriter, req *http.Request) {
	const MaxBodyBytes = int64(65536)
	bodyReader := http.MaxBytesReader(w, req.Body, MaxBodyBytes)
	payload, err := ioutil.ReadAll(bodyReader)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error reading request body: %v\n", err)
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}

	// Verify webhook signature
	endpointSecret := os.Getenv("STRIPE_WEBHOOK_SECRET")
	signatureHeader := req.Header.Get("Stripe-Signature")
	event, err := webhook.ConstructEvent(payload, signatureHeader, endpointSecret)
	if err != nil {
		fmt.Fprintf(os.Stderr, "⚠️  Webhook signature verification failed. %v\n", err)
		w.WriteHeader(http.StatusBadRequest) // Return a 400 error on a bad signature
		return
	}

	/*marshaled, err := json.MarshalIndent(event.Data.Object, "", "   ")
	if err != nil {
		log.Fatalf("marshaling error: %s", err)
	}
	fmt.Println(event.Type)
	fmt.Println(string(marshaled))*/

	// Listens for incoming webhook events, decide what to do based on the event type.
	switch event.Type {
	case "customer.created":

	case "customer.subscription.updated":
		var subscription stripe.Subscription
		err := json.Unmarshal(event.Data.Raw, &subscription)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error parsing webhook JSON: %v\n", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
	case "checkout.session.completed":
		subscription_id := event.Data.Object["subscription"].(string)

		params := &stripe.SubscriptionParams{}
		sub, err := subscription.Get(subscription_id, params)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error retrieving subscription: %v\n", err)
			return
		}

		if sub.Status == "active" {
			customer_ID := sub.Customer.ID
			log.Println(customer_ID)
			fmt.Println("Subscription Checkout Completed for customer, handle here...")
		}
	case "invoice.paid":
		// The invoice.paid event can be used in conjucntion with the subscription status being "active" to give access to our product
		// We therefore check if the customer has a subscription and if it is currently active
		subscription_id := event.Data.Object["subscription"].(string)

		params := &stripe.SubscriptionParams{}
		sub, err := subscription.Get(subscription_id, params)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error retrieving subscription: %v\n", err)
			return
		}

		if sub.Status == "active" {
			fmt.Println("Subscription Completed for customer, handle here...")
		}
	}

}

type errResp struct {
	Error struct {
		Message string `json:"message"`
	} `json:"error"`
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

func callOBP(endpoint string, method string, body []byte, token string) (data map[string]interface{}, err error) {
	if token == "" {
		err = fmt.Errorf("Error in call to OBP, Auth token empty!")
	}
	endpointString := os.Getenv("API_HOST") + endpoint

	request, err := http.NewRequest(method, endpointString, nil)
	if err != nil {
		log.Printf("Error creating HTTP request to OBP: %s", err)
		return nil, err
	}

	endpointUrl, err := url.Parse(endpointString)
	if err != nil {
		log.Printf("Error parsing given URL (%s). Returned Error: %s", endpointString, err)
		return nil, err
	}

	request.URL = endpointUrl

	// Set direct login token in the header
	request.Header = http.Header{
		"Content-Type": {"application/json"},
		"directlogin":  {fmt.Sprintf("token=%s", token)},
	}

	// Send the request
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		log.Printf("Error sending request to OBP: %s\n", err)
		return nil, err
	}

	// Read the response
	responseBody, err := io.ReadAll(response.Body)
	if err != nil {
		log.Printf("Error reading response body: %s", err)
		return nil, err
	}

	// Unpack JSON response into golang
	json_err := json.Unmarshal(responseBody, &data)
	if json_err != nil {
		return nil, err
	}

	return data, nil
}

func getOBPUserAttribute(attributeName string, userID string, auth_token string) (attributeValue string, err error) {
	if auth_token == "" {
		err = fmt.Errorf("Auth token empty!")
		return "", err
	}

	getAttributeURL := os.Getenv("API_HOST") + fmt.Sprintf("/obp/v5.1.0/users/%s/attributes", userID)
	request, err := http.NewRequest("GET", getAttributeURL, nil)
	if err != nil {
		err = fmt.Errorf("Error creating HTTP request to OBP: %s", err)
		return "", err
	}

	// Set direct login token in the header
	request.Header = http.Header{
		"Content-Type": {"application/json"},
		"directlogin":  {fmt.Sprintf("token=%s", auth_token)},
	}

	// Send the request
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		log.Printf("Error sending request to OBP: %s\n", err)
		return "", err
	}

	// Read the response
	responseBody, err := io.ReadAll(response.Body)
	if err != nil {
		log.Printf("Error reading response body: %s", err)
		return "", err
	}

	var userData OBPUserData
	// Unpack JSON response into golang
	json_err := json.Unmarshal(responseBody, &userData)
	if json_err != nil {
		return "", err
	}
	if err != nil {
		log.Printf("Error getting user attributes: %s", err)
	}

	var attributeFound bool
	attributes := userData.UserAttributes
	for _, attribute := range attributes {
		if attribute.Name == attributeName {
			attributeFound = true
			return attribute.Value, nil
		}
	}

	if !attributeFound {
		err = fmt.Errorf("Attribute not found! Either not set or check spelling of attribute name.")
	}

	return "", err
}
