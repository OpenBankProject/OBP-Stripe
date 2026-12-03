// OBP-Stripe takes card payments for API Products through Stripe.
//
// A developer subscribes one of their applications (Consumers) to an API Product in the OBP Portal. If
// the product's BILLING_SYSTEM attribute is "stripe", the subscription starts as requested and the
// Portal sends the developer here to pay. OBP-Stripe then keeps the subscription's status in OBP-API in
// step with Stripe: active when paid, past_due when a payment fails, suspended when Stripe gives up,
// cancelled when it ends. OBP-API grants and removes access on each status; OBP-Stripe never grants
// anything itself.
//
// OBP-Stripe works as an OBP Platform App once an administrator marks its Consumer as one: it calls OBP-API as itself with a client credentials token and the
// Scopes it declares at startup.
package main

import (
	"context"
	"embed"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/joho/godotenv"
	"github.com/stripe/stripe-go/v76"
)

//go:embed web/templates web/static
var webFiles embed.FS

// syncInterval is how often OBP-Stripe re-reads the API Products, re-declares its Scopes and goes
// through the Stripe subscriptions. Webhooks apply payments at once; this catches what they miss.
const syncInterval = 5 * time.Minute

func main() {
	// Keep log lines for GET /monitoring/log-cache from the first one on
	startMonitoring()
	// For local development only: in Kubernetes the settings come from the environment.
	if _, err := os.Stat(".env"); err == nil {
		if err := godotenv.Load(); err != nil {
			log.Fatalf("reading .env: %v", err)
		}
	}
	config, err := loadConfig()
	if err != nil {
		log.Fatal(err)
	}
	stripe.Key = config.StripeSecretKey
	app, err := newApp(config)
	if err != nil {
		log.Fatalf("starting: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go app.syncLoop(ctx)

	server := &http.Server{
		Addr:              config.ListenAddr,
		Handler:           app.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      90 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	serverErrors := make(chan error, 1)
	go func() {
		log.Printf("INFO: OBP-Stripe %s listening on %s, public URL %s, OBP-API %s", appVersion, config.ListenAddr, config.Domain, config.APIHost)
		serverErrors <- server.ListenAndServe()
	}()

	select {
	case err := <-serverErrors:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("HTTP server: %v", err)
		}
	case <-ctx.Done():
		log.Printf("INFO: shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			log.Printf("WARNING: shutdown: %v", err)
		}
	}
}

// syncLoop runs a sync cycle at startup and then every syncInterval until ctx ends.
func (app *App) syncLoop(ctx context.Context) {
	for {
		app.syncOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(syncInterval):
		}
	}
}

// syncOnce reads the products billed by Stripe, declares the Scopes they need, then goes through the
// Stripe subscriptions. Several replicas may run it at the same time: every step is safe to repeat.
func (app *App) syncOnce(ctx context.Context) {
	cycleCtx, cancel := context.WithTimeout(ctx, syncInterval)
	defer cancel()
	started := time.Now()
	if err := app.catalogue.sync(cycleCtx); err != nil {
		// The Scopes cannot be known without the products, but the system ones can still be declared,
		// which tells an administrator the app is running.
		log.Printf("WARNING: sync: %v", err)
	}
	app.platformApp.declare(cycleCtx, app.obpClient, app.catalogue.stripeBankIDs(), app.catalogue.allProductBankIDs())
	app.setup.refresh(cycleCtx, app.obpClient, app.config)
	checked, failed := app.synchroniser.syncAll(cycleCtx)
	app.syncState.record(started, checked, failed)
	log.Printf("INFO: sync: %d Stripe subscriptions checked, %d failed, in %s", checked, failed, time.Since(started).Round(time.Millisecond))
}
