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
	"os"
	"time"

	"github.com/joho/godotenv"
	"github.com/stripe/stripe-go/v73"
	portalsession "github.com/stripe/stripe-go/v73/billingportal/session"
	"github.com/stripe/stripe-go/v73/checkout/session"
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

// Set up map for storing OAuth States
type StateInfo struct {
	Timestamp time.Time
}

// This map will store the state values generated during /login
var stateMap = make(map[string]StateInfo)

func main() {
	if err := godotenv.Load(); err != nil {
		log.Fatalf("godotenv.Load: %v", err)
	}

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
	http.HandleFunc("/login", handleLogin)
	//http.HandleFunc("/oauth/callback", handleOauthCallback)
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

func handleLogin(w http.ResponseWriter, r *http.Request) {
	state, err := generateRandomState()
	if err != nil {
		http.Error(w, "Failed to generate state: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// Store state in backend
	stateMap[state] = StateInfo{Timestamp: time.Now()}

	//verifier := oauth2.GenerateVerifier()
	//login_challenge := oauth2.S256ChallengeOption(verifier)
	param := oauth2.SetAuthURLParam("token_endpoint_auth_method", "client_secret_post")

	url := oauthConfig.AuthCodeURL(state, oauth2.AccessTypeOffline, param)
	http.Redirect(w, r, url, http.StatusFound)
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

	// Obtain the access token
	token, err := oauthConfig.Exchange(context.Background(), code)
	if err != nil {
		http.Error(w, "Failed to exchange token: "+err.Error(), http.StatusInternalServerError)
		return
	}

	log.Println(token)

}

func handleCreateCheckoutSession(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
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

	s, err := session.New(params)
	if err != nil {
		writeJSON(w, nil, err)
		return
	}
	http.Redirect(w, r, s.URL, http.StatusSeeOther)
}

func handleCheckoutSession(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	sessionID := r.URL.Query().Get("sessionId")
	s, err := session.Get(sessionID, nil)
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
	s, err := session.Get(sessionID, nil)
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
			handleSubscriptionCreated(sub)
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

func handleSubscriptionCancelled() {
	// Email customer, remove customer from subscriptions database
}

func handleSubscriptionCreated(sub *stripe.Subscription) {
	// Email customer reciept, add customer to subscriptions database
	// Use the Stripe User on OBP-API to CreateNonPersonalUserAttribute for the user ID associated with
	/*
		Psuedocode:

		userID = user ID of OBP API consumer that is logged in via OAuth

		current_customerID = Stripe Customer ID that is associated with the current subscription

		SELECT userID FROM stripeapp_DB where customerID = current_customerID

		URL = {API_HOST}/obp/v5.1.0/users/{USER_ID}/non-personal/attributes

		post(URL, {"subscription": "pro1"})

	*/
	customer_ID := sub.Customer.ID
	log.Println(customer_ID)

}
