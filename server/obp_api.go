package main

import (
	"context"
	"net/http"
	"strings"
)

// The OBP-API calls OBP-Stripe makes, one function per endpoint.

// OBPUser is the logged-in person, from GET /users/current.
type OBPUser struct {
	UserID   string `json:"user_id"`
	Username string `json:"username"`
	Email    string `json:"email"`
}

func (client *OBPClient) getCurrentUser(ctx context.Context, userToken string) (*OBPUser, error) {
	var user OBPUser
	err := client.asUser(ctx, userToken, http.MethodGet, obpV510+"/users/current", nil, &user)
	return &user, err
}

// APIProduct is an API Product (v6.0.0). The product is the plan: its price, limits and endpoints.
type APIProduct struct {
	BankID                      string                `json:"bank_id"`
	APIProductCode              string                `json:"api_product_code"`
	Name                        string                `json:"name"`
	Description                 string                `json:"description"`
	MonthlySubscriptionCurrency string                `json:"monthly_subscription_currency"`
	MonthlySubscriptionAmount   string                `json:"monthly_subscription_amount"`
	Attributes                  []APIProductAttribute `json:"attributes"`
}

type APIProductAttribute struct {
	APIProductAttributeID string `json:"api_product_attribute_id"`
	Name                  string `json:"name"`
	Value                 string `json:"value"`
	IsActive              *bool  `json:"is_active"`
}

// attribute returns the value of an active attribute, matching the name case-insensitively.
func (product *APIProduct) attribute(attributeName string) string {
	for _, attribute := range product.Attributes {
		if strings.EqualFold(attribute.Name, attributeName) && (attribute.IsActive == nil || *attribute.IsActive) {
			return strings.TrimSpace(attribute.Value)
		}
	}
	return ""
}

// billedByStripe is true when the product's BILLING_SYSTEM attribute is "stripe".
func (product *APIProduct) billedByStripe() bool {
	return strings.EqualFold(product.attribute("BILLING_SYSTEM"), "stripe")
}

// productKey identifies a product across banks. It is also the Stripe Price lookup_key.
func productKey(bankID, apiProductCode string) string {
	return bankID + ":" + apiProductCode
}

func (client *OBPClient) listAPIProducts(ctx context.Context) ([]APIProduct, error) {
	var response struct {
		APIProducts []APIProduct `json:"api_products"`
	}
	err := client.asApp(ctx, http.MethodGet, obpV600+"/api-products", nil, &response)
	return response.APIProducts, err
}

// getAPIProduct returns one product with its attributes (the list leaves them out).
func (client *OBPClient) getAPIProduct(ctx context.Context, bankID, apiProductCode string) (*APIProduct, error) {
	var product APIProduct
	err := client.asApp(ctx, http.MethodGet,
		obpV600+"/banks/"+pathEscape(bankID)+"/api-products/"+pathEscape(apiProductCode), nil, &product)
	return &product, err
}

// Subscription statuses, as OBP-API names them.
const (
	statusRequested = "requested"
	statusActive    = "active"
	statusPastDue   = "past_due"
	statusSuspended = "suspended"
	statusCancelled = "cancelled"
)

// APIProductSubscription is one Consumer holding one API Product (v7.0.0).
type APIProductSubscription struct {
	APIProductSubscriptionID string                            `json:"api_product_subscription_id"`
	BankID                   string                            `json:"bank_id"`
	APIProductCode           string                            `json:"api_product_code"`
	ConsumerID               string                            `json:"consumer_id"`
	Status                   string                            `json:"status"`
	StartDate                string                            `json:"start_date"`
	EndDate                  string                            `json:"end_date"`
	CreatedByUserID          string                            `json:"created_by_user_id"`
	Attributes               []APIProductSubscriptionAttribute `json:"attributes"`
}

type APIProductSubscriptionAttribute struct {
	APIProductSubscriptionAttributeID string `json:"api_product_subscription_attribute_id"`
	Name                              string `json:"name"`
	Value                             string `json:"value"`
}

func (subscription *APIProductSubscription) attribute(attributeName string) string {
	for _, attribute := range subscription.Attributes {
		if strings.EqualFold(attribute.Name, attributeName) {
			return attribute.Value
		}
	}
	return ""
}

// listMySubscriptions returns the subscriptions of the Consumers the person may act for: their own and their Organisations'.
func (client *OBPClient) listMySubscriptions(ctx context.Context, userToken string) ([]APIProductSubscription, error) {
	var response struct {
		APIProductSubscriptions []APIProductSubscription `json:"api_product_subscriptions"`
	}
	err := client.asUser(ctx, userToken, http.MethodGet, obpV700+"/my/api-product-subscriptions", nil, &response)
	return response.APIProductSubscriptions, err
}

// getMySubscription returns a subscription of a Consumer the person may act for. OBP answers 404 for any other.
func (client *OBPClient) getMySubscription(ctx context.Context, userToken, subscriptionID string) (*APIProductSubscription, error) {
	var subscription APIProductSubscription
	err := client.asUser(ctx, userToken, http.MethodGet,
		obpV700+"/my/api-product-subscriptions/"+pathEscape(subscriptionID), nil, &subscription)
	return &subscription, err
}

func (client *OBPClient) getSubscription(ctx context.Context, subscriptionID string) (*APIProductSubscription, error) {
	var subscription APIProductSubscription
	err := client.asApp(ctx, http.MethodGet,
		obpV700+"/management/api-product-subscriptions/"+pathEscape(subscriptionID), nil, &subscription)
	return &subscription, err
}

func (client *OBPClient) putSubscriptionStatus(ctx context.Context, subscriptionID, status string) (*APIProductSubscription, error) {
	var subscription APIProductSubscription
	err := client.asApp(ctx, http.MethodPut,
		obpV700+"/management/api-product-subscriptions/"+pathEscape(subscriptionID)+"/status",
		map[string]string{"status": status}, &subscription)
	return &subscription, err
}

func (client *OBPClient) createSubscriptionAttribute(ctx context.Context, subscriptionID, attributeName, attributeValue string) error {
	return client.asApp(ctx, http.MethodPost,
		obpV700+"/management/api-product-subscriptions/"+pathEscape(subscriptionID)+"/attribute",
		map[string]string{"name": attributeName, "type": "STRING", "value": attributeValue}, nil)
}

// userAttributeStripeCustomerID is the non-personal user attribute holding the person's Stripe customer.
// It belongs to the payer, not to one subscription, so one customer pays for all their subscriptions.
const userAttributeStripeCustomerID = "STRIPE_CUSTOMER_ID"

// subscriptionAttributeStripeSubscriptionID is the subscription attribute holding its Stripe subscription.
const subscriptionAttributeStripeSubscriptionID = "STRIPE_SUBSCRIPTION_ID"

// getUserNonPersonalAttribute returns the value of a non-personal attribute of a user, or "" if not set.
func (client *OBPClient) getUserNonPersonalAttribute(ctx context.Context, userID, attributeName string) (string, error) {
	var response struct {
		UserAttributes []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"user_attributes"`
	}
	err := client.asApp(ctx, http.MethodGet, obpV510+"/users/"+pathEscape(userID)+"/non-personal/attributes", nil, &response)
	if err != nil {
		return "", err
	}
	for _, attribute := range response.UserAttributes {
		if attribute.Name == attributeName {
			return attribute.Value, nil
		}
	}
	return "", nil
}

func (client *OBPClient) createUserNonPersonalAttribute(ctx context.Context, userID, attributeName, attributeValue string) error {
	return client.asApp(ctx, http.MethodPost, obpV510+"/users/"+pathEscape(userID)+"/non-personal/attributes",
		map[string]string{"name": attributeName, "type": "STRING", "value": attributeValue}, nil)
}

// PlatformAppScope is one Scope a Platform App declares, and in the response whether its Consumer holds it.
type PlatformAppScope struct {
	RoleName  string `json:"role_name"`
	BankID    string `json:"bank_id"`
	NeededFor string `json:"needed_for"`
	Optional  bool   `json:"optional"`
	Held      bool   `json:"held,omitempty"`
}

// PlatformApp is the answer to a declaration.
type PlatformApp struct {
	ConsumerID     string             `json:"consumer_id"`
	ConsumerName   string             `json:"consumer_name"`
	State          string             `json:"state"`
	RequiredScopes []PlatformAppScope `json:"required_scopes"`
}

// declarePlatformApp tells OBP which Scopes OBP-Stripe needs and why. It is refused (404) until an
// administrator has marked OBP-Stripe's Consumer as a Platform App.
func (client *OBPClient) declarePlatformApp(ctx context.Context, version string, scopes []PlatformAppScope) (*PlatformApp, error) {
	requestBody := struct {
		Version        string             `json:"version"`
		RequiredScopes []PlatformAppScope `json:"required_scopes"`
	}{version, scopes}
	var platformApp PlatformApp
	err := client.asApp(ctx, http.MethodPut, obpV700+"/consumers/current/platform-app", requestBody, &platformApp)
	return &platformApp, err
}
