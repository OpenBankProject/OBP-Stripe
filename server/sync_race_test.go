package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stripe/stripe-go/v76"
)

// fakeOBP is an OBP-API with one API Product Subscription. It refuses a status change the way OBP-API does
// (OBP-30563): to the status the subscription already has, from cancelled, and from suspended back to past_due.
// shownStatus is what a read returns; a status other than the real one stands for a second writer that changed
// the subscription after this one had read it.
type fakeOBP struct {
	mutex       sync.Mutex
	status      string
	shownStatus string
	puts        []string
	server      *httptest.Server
}

func newFakeOBP(t *testing.T, realStatus, shownStatus string) *fakeOBP {
	t.Helper()
	fake := &fakeOBP{status: realStatus, shownStatus: shownStatus}
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = writer.Write([]byte(`{"access_token":"test-token","expires_in":3600}`))
	})
	mux.HandleFunc("/obp/v7.0.0/management/api-product-subscriptions/", func(writer http.ResponseWriter, request *http.Request) {
		fake.mutex.Lock()
		defer fake.mutex.Unlock()
		writer.Header().Set("Content-Type", "application/json")
		switch {
		case request.Method == http.MethodGet:
			// A read shows the stale status once; after that the real one.
			shown := fake.shownStatus
			fake.shownStatus = fake.status
			_ = json.NewEncoder(writer).Encode(APIProductSubscription{APIProductSubscriptionID: "s1", Status: shown})
		case request.Method == http.MethodPut && strings.HasSuffix(request.URL.Path, "/status"):
			var body struct {
				Status string `json:"status"`
			}
			_ = json.NewDecoder(request.Body).Decode(&body)
			fake.puts = append(fake.puts, body.Status)
			refused := body.Status == fake.status || fake.status == statusCancelled || (fake.status == statusSuspended && body.Status == statusPastDue)
			if refused {
				writer.WriteHeader(http.StatusBadRequest)
				_, _ = writer.Write([]byte(`{"code":400,"message":"OBP-30563: Invalid ApiProductSubscription status transition. From ` + fake.status + ` to ` + body.Status + `."}`))
				return
			}
			fake.status = body.Status
			_ = json.NewEncoder(writer).Encode(APIProductSubscription{APIProductSubscriptionID: "s1", Status: fake.status})
		default: // attribute
			writer.WriteHeader(http.StatusCreated)
			_, _ = writer.Write([]byte(`{}`))
		}
	})
	fake.server = httptest.NewServer(mux)
	t.Cleanup(fake.server.Close)
	return fake
}

func (fake *fakeOBP) synchroniser() *Synchroniser {
	config := &Config{APIHost: fake.server.URL, OAuthTokenURL: fake.server.URL + "/token", OAuthClientID: "id", OAuthClientSecret: "secret"}
	return &Synchroniser{obpClient: newOBPClient(config)}
}

func stripeSubscriptionIn(status stripe.SubscriptionStatus) *stripe.Subscription {
	return &stripe.Subscription{ID: "sub_1", Status: status, Metadata: map[string]string{metadataSubscriptionID: "s1"}}
}

// Stripe sends several events for one payment at about the same time, and the person's return from Stripe applies
// it as well. When another one has already set the status this one was about to set, the work is done: it must not
// be reported as a failure, because the webhook would answer 503 and Stripe would send the event again for nothing.
func TestSyncAnotherEventAlreadySetTheStatus(t *testing.T) {
	cases := []struct {
		name          string
		realStatus    string
		shownStatus   string
		stripeStatus  stripe.SubscriptionStatus
		wantRealAfter string
	}{
		{"active set by the other event", statusActive, statusRequested, stripe.SubscriptionStatusActive, statusActive},
		{"past_due set by the other event", statusPastDue, statusActive, stripe.SubscriptionStatusPastDue, statusPastDue},
		{"suspended set by the other event", statusSuspended, statusActive, stripe.SubscriptionStatusUnpaid, statusSuspended},
		{"cancelled set by the other event", statusCancelled, statusActive, stripe.SubscriptionStatusCanceled, statusCancelled},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			fake := newFakeOBP(t, testCase.realStatus, testCase.shownStatus)
			if err := fake.synchroniser().syncFromStripe(t.Context(), stripeSubscriptionIn(testCase.stripeStatus)); err != nil {
				t.Fatalf("syncFromStripe failed although the subscription already has the status: %v", err)
			}
			if fake.status != testCase.wantRealAfter {
				t.Fatalf("status is %s, want %s", fake.status, testCase.wantRealAfter)
			}
		})
	}
}

// A refusal for any other reason is still a failure: here a bank administrator suspended the subscription after
// it was read, so past_due is not what it ends up as, and the webhook must ask Stripe to try again.
func TestSyncRefusedForAnotherReasonStillFails(t *testing.T) {
	fake := newFakeOBP(t, statusSuspended, statusActive)
	err := fake.synchroniser().syncFromStripe(t.Context(), stripeSubscriptionIn(stripe.SubscriptionStatusPastDue))
	if err == nil {
		t.Fatal("syncFromStripe reported success, but the subscription is suspended and Stripe says past_due")
	}
	if fake.status != statusSuspended {
		t.Fatalf("status is %s, the suspension must stay", fake.status)
	}
}

// Nothing is retried when the change goes through the first time.
func TestSyncChangesTheStatusOnce(t *testing.T) {
	fake := newFakeOBP(t, statusRequested, statusRequested)
	if err := fake.synchroniser().syncFromStripe(t.Context(), stripeSubscriptionIn(stripe.SubscriptionStatusActive)); err != nil {
		t.Fatal(err)
	}
	if fake.status != statusActive || len(fake.puts) != 1 {
		t.Fatalf("status %s after %d PUTs, want active after 1", fake.status, len(fake.puts))
	}
}
