package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/stripe/stripe-go/v76"
	stripesubscription "github.com/stripe/stripe-go/v76/subscription"
)

// Stripe metadata keys. Checkout puts them on the Checkout Session and on the Stripe subscription it
// creates, so every later Stripe event leads back to the API Product Subscription.
const (
	metadataSubscriptionID = "api_product_subscription_id"
	metadataBankID         = "bank_id"
	metadataAPIProductCode = "api_product_code"
	metadataConsumerID     = "consumer_id"
	metadataUserID         = "obp_user_id"
)

// obpStatusForStripe says which API Product Subscription status a Stripe subscription status means.
// The second result is false when the Stripe status calls for no change.
func obpStatusForStripe(stripeStatus stripe.SubscriptionStatus) (string, bool) {
	switch stripeStatus {
	case stripe.SubscriptionStatusActive, stripe.SubscriptionStatusTrialing:
		return statusActive, true
	case stripe.SubscriptionStatusPastDue:
		// Stripe is retrying the card. OBP-API treats past_due as a grace period and keeps access.
		return statusPastDue, true
	case stripe.SubscriptionStatusUnpaid:
		// Stripe has stopped retrying and keeps the subscription open but unpaid.
		return statusSuspended, true
	case stripe.SubscriptionStatusCanceled, stripe.SubscriptionStatusIncompleteExpired:
		return statusCancelled, true
	default:
		// incomplete (first payment not finished yet) and paused: wait.
		return "", false
	}
}

// adapterMayChange says whether OBP-Stripe moves a subscription from one status to another. It is
// narrower than what OBP-API allows: OBP-Stripe never reinstates a suspended subscription, because a
// bank administrator may have suspended it (for abuse, for example), and only they may lift that.
func adapterMayChange(fromStatus, toStatus string) bool {
	if fromStatus == toStatus {
		return false
	}
	switch toStatus {
	case statusActive:
		return fromStatus == statusRequested || fromStatus == statusPastDue
	case statusPastDue:
		return fromStatus == statusActive
	case statusSuspended:
		return fromStatus == statusActive || fromStatus == statusPastDue
	case statusCancelled:
		return fromStatus != statusCancelled
	}
	return false
}

// Synchroniser keeps API Product Subscriptions and Stripe subscriptions in step.
type Synchroniser struct {
	obpClient *OBPClient
}

// syncFromStripe applies one Stripe subscription to its API Product Subscription. Stripe subscriptions
// that OBP-Stripe did not create (no api_product_subscription_id in their metadata) are left alone.
//
// Stripe decides payment: paid, overdue, given up, ended. OBP-API decides access, and a subscription
// cancelled in OBP (for example by the developer in the Portal) or deleted there is cancelled in Stripe,
// so nobody pays for access they no longer have.
func (synchroniser *Synchroniser) syncFromStripe(ctx context.Context, stripeSubscription *stripe.Subscription) error {
	subscriptionID := stripeSubscription.Metadata[metadataSubscriptionID]
	if subscriptionID == "" {
		return nil
	}
	obpSubscription, err := synchroniser.obpClient.getSubscription(ctx, subscriptionID)
	if isOBPStatus(err, http.StatusNotFound) {
		return synchroniser.cancelInStripe(stripeSubscription, subscriptionID, "it no longer exists in OBP")
	}
	if err != nil {
		return fmt.Errorf("reading API Product Subscription %s: %w", subscriptionID, err)
	}
	if obpSubscription.Status == statusCancelled {
		return synchroniser.cancelInStripe(stripeSubscription, subscriptionID, "it is cancelled in OBP")
	}

	// Only the Stripe subscription recorded on it may change an API Product Subscription. Another one
	// for the same subscription means it was paid twice, for example in two browser tabs.
	if recorded := obpSubscription.attribute(subscriptionAttributeStripeSubscriptionID); recorded != "" && recorded != stripeSubscription.ID {
		if stripeSubscription.Status != stripe.SubscriptionStatusCanceled && stripeSubscription.Status != stripe.SubscriptionStatusIncompleteExpired {
			log.Printf("WARNING: sync: API Product Subscription %s is paid by two Stripe subscriptions, %s and %s; cancel and refund %s in Stripe",
				subscriptionID, recorded, stripeSubscription.ID, stripeSubscription.ID)
		}
		return nil
	}

	targetStatus, changes := obpStatusForStripe(stripeSubscription.Status)
	if !changes {
		return nil
	}
	if targetStatus == statusActive {
		synchroniser.recordStripeSubscriptionID(ctx, obpSubscription, stripeSubscription.ID)
	}
	if !adapterMayChange(obpSubscription.Status, targetStatus) {
		if obpSubscription.Status != targetStatus {
			log.Printf("INFO: sync: API Product Subscription %s is %s in OBP and %s in Stripe (%s); OBP-Stripe leaves it to a bank administrator",
				subscriptionID, obpSubscription.Status, stripeSubscription.Status, stripeSubscription.ID)
		}
		return nil
	}
	if _, err := synchroniser.obpClient.putSubscriptionStatus(ctx, subscriptionID, targetStatus); err != nil {
		if isStatusTransitionRefused(err) && synchroniser.alreadyHasStatus(ctx, subscriptionID, targetStatus) {
			// Stripe sends several events for one change, and the person's return from Stripe applies it too.
			// Another one set this status after this one read the subscription: nothing is left to do.
			log.Printf("INFO: sync: API Product Subscription %s is already %s, set by another event", subscriptionID, targetStatus)
			return nil
		}
		return fmt.Errorf("setting API Product Subscription %s to %s: %w", subscriptionID, targetStatus, err)
	}
	log.Printf("INFO: sync: API Product Subscription %s is now %s (was %s; Stripe subscription %s is %s)",
		subscriptionID, targetStatus, obpSubscription.Status, stripeSubscription.ID, stripeSubscription.Status)
	return nil
}

// obpErrorInvalidStatusTransition is OBP-API's refusal of a status change the subscription cannot make from
// the status it has, including a change to the status it already has.
const obpErrorInvalidStatusTransition = "OBP-30563"

// isStatusTransitionRefused reports whether OBP-API refused a status change as an invalid transition.
func isStatusTransitionRefused(err error) bool {
	var obpError *OBPError
	return errors.As(err, &obpError) && obpError.StatusCode == http.StatusBadRequest &&
		strings.Contains(obpError.Message, obpErrorInvalidStatusTransition)
}

// alreadyHasStatus reads the API Product Subscription again and says whether it has the status.
func (synchroniser *Synchroniser) alreadyHasStatus(ctx context.Context, subscriptionID, status string) bool {
	current, err := synchroniser.obpClient.getSubscription(ctx, subscriptionID)
	return err == nil && current.Status == status
}

// recordStripeSubscriptionID stores the Stripe subscription on the API Product Subscription once, so a
// bank administrator can find it in Stripe.
func (synchroniser *Synchroniser) recordStripeSubscriptionID(ctx context.Context, obpSubscription *APIProductSubscription, stripeSubscriptionID string) {
	if obpSubscription.attribute(subscriptionAttributeStripeSubscriptionID) != "" {
		return
	}
	err := synchroniser.obpClient.createSubscriptionAttribute(ctx, obpSubscription.APIProductSubscriptionID,
		subscriptionAttributeStripeSubscriptionID, stripeSubscriptionID)
	if err != nil {
		log.Printf("WARNING: sync: recording %s on API Product Subscription %s: %v",
			subscriptionAttributeStripeSubscriptionID, obpSubscription.APIProductSubscriptionID, err)
	}
}

// cancelInStripe ends a Stripe subscription at once, so its customer is not charged again.
func (synchroniser *Synchroniser) cancelInStripe(stripeSubscription *stripe.Subscription, subscriptionID, reason string) error {
	if stripeSubscription.Status == stripe.SubscriptionStatusCanceled || stripeSubscription.Status == stripe.SubscriptionStatusIncompleteExpired {
		return nil
	}
	if _, err := stripesubscription.Cancel(stripeSubscription.ID, &stripe.SubscriptionCancelParams{}); err != nil {
		return fmt.Errorf("cancelling Stripe subscription %s: %w", stripeSubscription.ID, err)
	}
	log.Printf("INFO: sync: cancelled Stripe subscription %s because API Product Subscription %s %s", stripeSubscription.ID, subscriptionID, reason)
	return nil
}

// syncWindow is how far back syncAll looks: every Stripe subscription whose current period ended in the
// last 40 days or ends later. That covers every live subscription and any that ended recently, in case
// the webhook saying so was missed, without going through years of old subscriptions every cycle.
const syncWindow = 40 * 24 * time.Hour

// syncAll goes through the Stripe subscriptions in the sync window. It catches anything a missed webhook
// left out of step, and cancellations made in OBP, which send no event to OBP-Stripe.
func (synchroniser *Synchroniser) syncAll(ctx context.Context) (checked int, failed int) {
	listParams := &stripe.SubscriptionListParams{
		Status:                stripe.String("all"),
		CurrentPeriodEndRange: &stripe.RangeQueryParams{GreaterThanOrEqual: time.Now().Add(-syncWindow).Unix()},
	}
	listParams.Filters.AddFilter("limit", "", "100")
	subscriptions := stripesubscription.List(listParams)
	for subscriptions.Next() {
		stripeSubscription := subscriptions.Subscription()
		if stripeSubscription.Metadata[metadataSubscriptionID] == "" {
			continue
		}
		checked++
		if err := synchroniser.syncFromStripe(ctx, stripeSubscription); err != nil {
			failed++
			log.Printf("WARNING: sync: %v", err)
		}
		if ctx.Err() != nil {
			return checked, failed
		}
	}
	if err := subscriptions.Err(); err != nil {
		failed++
		log.Printf("WARNING: sync: listing Stripe subscriptions: %v", err)
	}
	return checked, failed
}
