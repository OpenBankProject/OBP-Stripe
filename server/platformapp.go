package main

import (
	"context"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

// appVersion is reported to OBP-API in the Platform App declaration.
const appVersion = "2.0.0"

// requiredScopes lists the Scopes OBP-Stripe needs as a Platform App: two system Scopes for the
// person's Stripe customer, three Scopes at every bank that has a product billed by Stripe, and
// CanGetApiProduct at every bank with API Products, which is only used where API Products are not public.
func requiredScopes(stripeBankIDs, productBankIDs []string) []PlatformAppScope {
	scopes := []PlatformAppScope{
		{RoleName: "CanGetNonPersonalUserAttributes", NeededFor: "Reading the STRIPE_CUSTOMER_ID attribute of the person paying, so all their subscriptions are paid by one Stripe customer and they can manage billing in Stripe."},
		{RoleName: "CanCreateNonPersonalUserAttribute", NeededFor: "Recording the STRIPE_CUSTOMER_ID attribute of the person paying, after their first payment."},
	}
	for _, bankID := range productBankIDs {
		scopes = append(scopes, PlatformAppScope{RoleName: "CanGetApiProduct", BankID: bankID, Optional: true,
			NeededFor: "Reading API Products and their BILLING_SYSTEM attribute, to find the products billed by Stripe. Only needed if apiOptions.getApiProductsIsPublic is false on this OBP-API."})
	}
	for _, bankID := range stripeBankIDs {
		scopes = append(scopes,
			PlatformAppScope{RoleName: "CanGetApiProductSubscriptionAtOneBank", BankID: bankID, NeededFor: "Reading the API Product Subscriptions paid for in Stripe, to keep their status in step with Stripe."},
			PlatformAppScope{RoleName: "CanUpdateApiProductSubscriptionStatusAtOneBank", BankID: bankID, NeededFor: "Setting a subscription to active when it is paid, past_due when a payment fails, suspended when Stripe gives up, and cancelled when it ends in Stripe."},
			PlatformAppScope{RoleName: "CanCreateApiProductSubscriptionAttributeAtOneBank", BankID: bankID, NeededFor: "Recording the STRIPE_SUBSCRIPTION_ID attribute on a subscription when it is paid."},
		)
	}
	return scopes
}

// PlatformAppState is the last declaration and its answer, for the status page.
type PlatformAppState struct {
	mutex        sync.RWMutex
	declaredAt   time.Time
	platformApp  *PlatformApp
	lastError    string
	notMarkedYet bool
}

// declare sends the declaration for the given banks. OBP refuses it until an administrator marks the
// Consumer as a Platform App, and its message then names the Consumer's consumer_id.
func (state *PlatformAppState) declare(ctx context.Context, obpClient *OBPClient, stripeBankIDs, productBankIDs []string) {
	platformApp, err := obpClient.declarePlatformApp(ctx, appVersion, requiredScopes(stripeBankIDs, productBankIDs))
	state.mutex.Lock()
	defer state.mutex.Unlock()
	state.declaredAt = time.Now()
	if err != nil {
		state.platformApp = nil
		state.lastError = err.Error()
		state.notMarkedYet = isOBPStatus(err, http.StatusNotFound)
		if state.notMarkedYet {
			log.Printf("WARNING: platform app: this Consumer is not a Platform App yet; an administrator must mark it. %v", err)
		} else {
			log.Printf("WARNING: platform app: declaring Scopes failed: %v", err)
		}
		return
	}
	state.platformApp = platformApp
	state.lastError = ""
	state.notMarkedYet = false
	var missing []string
	for _, scope := range platformApp.RequiredScopes {
		if !scope.Held && !scope.Optional {
			missing = append(missing, scopeName(scope))
		}
	}
	if len(missing) > 0 {
		log.Printf("WARNING: platform app: consumer_id %s does not hold these Scopes yet: %s", platformApp.ConsumerID, strings.Join(missing, ", "))
	} else {
		log.Printf("INFO: platform app: consumer_id %s holds every Scope it needs", platformApp.ConsumerID)
	}
}

func scopeName(scope PlatformAppScope) string {
	if scope.BankID == "" {
		return scope.RoleName
	}
	return scope.RoleName + "@" + scope.BankID
}
