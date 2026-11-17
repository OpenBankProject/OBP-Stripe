package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/stripe/stripe-go/v76"
	stripesubscription "github.com/stripe/stripe-go/v76/subscription"
	"github.com/stripe/stripe-go/v76/webhook"
)

// handleWebhook receives Stripe events. Each event only says which Stripe subscription changed:
// OBP-Stripe reads that subscription again and applies its current state, so events arriving twice or
// out of order do no harm. The Stripe webhook endpoint should send checkout.session.completed,
// customer.subscription.created, customer.subscription.updated, customer.subscription.deleted,
// invoice.paid and invoice.payment_failed.
func (app *App) handleWebhook(writer http.ResponseWriter, request *http.Request) {
	payload, err := io.ReadAll(http.MaxBytesReader(writer, request.Body, 65536))
	if err != nil {
		http.Error(writer, "could not read the request body", http.StatusBadRequest)
		return
	}
	// The endpoint's API version in the Stripe dashboard may differ from the library's. Only the
	// subscription ID is read from the event, and that is the same in every version.
	event, err := webhook.ConstructEventWithOptions(payload, request.Header.Get("Stripe-Signature"),
		app.config.StripeWebhookSecret, webhook.ConstructEventOptions{IgnoreAPIVersionMismatch: true})
	if err != nil {
		log.Printf("WARNING: webhook: signature check failed: %v", err)
		http.Error(writer, "bad signature", http.StatusBadRequest)
		return
	}

	ctx, cancel := context.WithTimeout(request.Context(), 25*time.Second)
	defer cancel()
	stripeSubscriptionID := ""
	switch event.Type {
	case "checkout.session.completed":
		var checkoutSession stripe.CheckoutSession
		if err := json.Unmarshal(event.Data.Raw, &checkoutSession); err != nil {
			http.Error(writer, "bad event", http.StatusBadRequest)
			return
		}
		if checkoutSession.Mode != stripe.CheckoutSessionModeSubscription || checkoutSession.Subscription == nil {
			break
		}
		stripeSubscriptionID = checkoutSession.Subscription.ID
		if checkoutSession.Customer != nil {
			app.rememberStripeCustomer(ctx, checkoutSession.Metadata[metadataUserID], checkoutSession.Customer.ID)
		}
	case "customer.subscription.created", "customer.subscription.updated", "customer.subscription.deleted":
		var eventSubscription stripe.Subscription
		if err := json.Unmarshal(event.Data.Raw, &eventSubscription); err != nil {
			http.Error(writer, "bad event", http.StatusBadRequest)
			return
		}
		stripeSubscriptionID = eventSubscription.ID
	case "invoice.paid", "invoice.payment_failed":
		var invoice stripe.Invoice
		if err := json.Unmarshal(event.Data.Raw, &invoice); err != nil {
			http.Error(writer, "bad event", http.StatusBadRequest)
			return
		}
		if invoice.Subscription != nil {
			stripeSubscriptionID = invoice.Subscription.ID
		}
	}
	if stripeSubscriptionID == "" {
		writer.WriteHeader(http.StatusOK)
		return
	}

	stripeSubscription, err := stripesubscription.Get(stripeSubscriptionID, nil)
	if err != nil {
		log.Printf("WARNING: webhook: %s (%s): reading Stripe subscription %s: %v", event.Type, event.ID, stripeSubscriptionID, err)
		// Stripe sends the event again later.
		http.Error(writer, "could not read the subscription", http.StatusServiceUnavailable)
		return
	}
	if err := app.synchroniser.syncFromStripe(ctx, stripeSubscription); err != nil {
		log.Printf("WARNING: webhook: %s (%s): %v", event.Type, event.ID, err)
		http.Error(writer, "could not update OBP", http.StatusServiceUnavailable)
		return
	}
	writer.WriteHeader(http.StatusOK)
}

// rememberStripeCustomer records the person's Stripe customer the first time they pay, so their next
// checkout and the Stripe billing page use the same customer.
func (app *App) rememberStripeCustomer(ctx context.Context, userID, stripeCustomerID string) {
	if userID == "" || stripeCustomerID == "" {
		return
	}
	existing, err := app.obpClient.getUserNonPersonalAttribute(ctx, userID, userAttributeStripeCustomerID)
	if err != nil {
		log.Printf("WARNING: webhook: reading %s of user %s: %v", userAttributeStripeCustomerID, userID, err)
		return
	}
	if existing != "" {
		return
	}
	if err := app.obpClient.createUserNonPersonalAttribute(ctx, userID, userAttributeStripeCustomerID, stripeCustomerID); err != nil {
		log.Printf("WARNING: webhook: recording %s of user %s: %v", userAttributeStripeCustomerID, userID, err)
	}
}
