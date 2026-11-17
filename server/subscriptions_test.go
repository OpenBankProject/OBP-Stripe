package main

import (
	"testing"

	"github.com/stripe/stripe-go/v76"
)

func TestOBPStatusForStripe(t *testing.T) {
	cases := map[stripe.SubscriptionStatus]string{
		stripe.SubscriptionStatusActive:            statusActive,
		stripe.SubscriptionStatusTrialing:          statusActive,
		stripe.SubscriptionStatusPastDue:           statusPastDue,
		stripe.SubscriptionStatusUnpaid:            statusSuspended,
		stripe.SubscriptionStatusCanceled:          statusCancelled,
		stripe.SubscriptionStatusIncompleteExpired: statusCancelled,
		stripe.SubscriptionStatusIncomplete:        "",
		stripe.SubscriptionStatusPaused:            "",
	}
	for stripeStatus, wantStatus := range cases {
		gotStatus, changes := obpStatusForStripe(stripeStatus)
		if gotStatus != wantStatus || changes != (wantStatus != "") {
			t.Errorf("obpStatusForStripe(%s) = %q %v, want %q", stripeStatus, gotStatus, changes, wantStatus)
		}
	}
}

func TestAdapterMayChange(t *testing.T) {
	allowed := map[[2]string]bool{
		{statusRequested, statusActive}:    true,
		{statusPastDue, statusActive}:      true,
		{statusActive, statusPastDue}:      true,
		{statusActive, statusSuspended}:    true,
		{statusPastDue, statusSuspended}:   true,
		{statusRequested, statusCancelled}: true,
		{statusActive, statusCancelled}:    true,
		{statusPastDue, statusCancelled}:   true,
		{statusSuspended, statusCancelled}: true,
	}
	statuses := []string{statusRequested, statusActive, statusPastDue, statusSuspended, statusCancelled}
	for _, fromStatus := range statuses {
		for _, toStatus := range statuses {
			want := allowed[[2]string{fromStatus, toStatus}]
			if got := adapterMayChange(fromStatus, toStatus); got != want {
				t.Errorf("adapterMayChange(%s, %s) = %v, want %v", fromStatus, toStatus, got, want)
			}
		}
	}
}

func TestSafeReturnPath(t *testing.T) {
	cases := map[string]string{
		"/checkout?api_product_subscription_id=abc": "/checkout?api_product_subscription_id=abc",
		"":                     "/",
		"https://evil.example": "/",
		"//evil.example":       "/",
		"/\\evil.example":      "/",
	}
	for returnTo, want := range cases {
		if got := safeReturnPath(returnTo); got != want {
			t.Errorf("safeReturnPath(%q) = %q, want %q", returnTo, got, want)
		}
	}
}

func TestStripeProductIDIsStableAndSafe(t *testing.T) {
	first := stripeProductID("gh.29.uk", "Premium Plan/1")
	if first != stripeProductID("gh.29.uk", "Premium Plan/1") {
		t.Fatal("not stable")
	}
	if first == stripeProductID("gh.29.uk", "Premium Plan-1") {
		t.Fatal("two products share an ID")
	}
	if stripeIDUnsafe.MatchString(first) {
		t.Fatalf("unsafe characters in %q", first)
	}
}

func TestPagesParse(t *testing.T) {
	if _, err := parsePages(); err != nil {
		t.Fatal(err)
	}
}
