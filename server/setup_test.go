package main

import (
	"reflect"
	"strings"
	"testing"
)

func TestMissingWebhookEvents(t *testing.T) {
	if missing := missingWebhookEvents([]string{"*"}); missing != nil {
		t.Errorf("an endpoint sending every event misses %v", missing)
	}
	if missing := missingWebhookEvents(stripeWebhookEvents); missing != nil {
		t.Errorf("an endpoint sending the needed events misses %v", missing)
	}
	got := missingWebhookEvents([]string{"checkout.session.completed", "invoice.paid", "customer.created"})
	want := []string{"customer.subscription.created", "customer.subscription.updated", "customer.subscription.deleted", "invoice.payment_failed"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("missing events: got %v, want %v", got, want)
	}
}

func TestIsLocalURL(t *testing.T) {
	for rawURL, want := range map[string]bool{
		"http://localhost:4242":             true,
		"http://127.0.0.1:4242":             true,
		"http://stripe.localhost":           true,
		"https://subscriptions.example.com": false,
	} {
		if got := isLocalURL(rawURL); got != want {
			t.Errorf("isLocalURL(%q) = %v, want %v", rawURL, got, want)
		}
	}
}

// TestSetupPageRenders renders the page before any check has run, which is what the first visitor sees.
func TestSetupPageRenders(t *testing.T) {
	config := &Config{Domain: "http://localhost:4242", APIHost: "http://localhost:8080", SessionSecret: "0123456789abcdef0123456789abcdef"}
	app, err := newApp(config)
	if err != nil {
		t.Fatal(err)
	}
	page := app.setupPage()
	if page.AllDone {
		t.Error("a fresh OBP-Stripe says its setup is done")
	}
	var output strings.Builder
	if err := app.pages["setup"].ExecuteTemplate(&output, "layout.html", page); err != nil {
		t.Fatal(err)
	}
}

// TestSetupPageRendersForAdmin renders step 4's forms, as a logged-in administrator sees them.
func TestSetupPageRendersForAdmin(t *testing.T) {
	config := &Config{Domain: "http://localhost:4242", APIHost: "http://localhost:8080", SessionSecret: "0123456789abcdef0123456789abcdef"}
	app, err := newApp(config)
	if err != nil {
		t.Fatal(err)
	}
	page := app.setupPage()
	page.LoggedIn = true
	page.Admin = SetupAdmin{
		Username: "admin", CSRFToken: "token", DemoCode: demoProductCode, DemoProductTaken: true,
		Banks: []SetupBank{{BankID: "OBP", FullName: "Open Bank"}},
		Candidates: []SetupCandidate{
			{BankID: "OBP", APIProductCode: "gold", Key: "OBP:gold", Name: "Gold", Price: "5.00 EUR a month", HasPrice: true},
			{BankID: "OBP", APIProductCode: "free", Key: "OBP:free", Name: "Free"},
		},
	}
	var output strings.Builder
	if err := app.pages["setup"].ExecuteTemplate(&output, "layout.html", page); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`action="/setup/bill-product"`, `value="gold"`, `action="/setup/demo-product"`, `value="stripe-demo-2"`, "Needs a monthly price"} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("the page has no %s", want)
		}
	}
}
