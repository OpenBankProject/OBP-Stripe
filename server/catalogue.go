package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/stripe/stripe-go/v76"
	"github.com/stripe/stripe-go/v76/price"
	stripeproduct "github.com/stripe/stripe-go/v76/product"
)

// The catalogue is the API Products whose BILLING_SYSTEM attribute is "stripe", each with the Stripe
// Price that bills it. OBP-API is the source of truth: OBP-Stripe creates and updates the Stripe Products
// and Prices from it, and never the other way round. A Price is found by its lookup_key, which is
// "BANK_ID:API_PRODUCT_CODE".

// CatalogueEntry is one product billed by Stripe.
type CatalogueEntry struct {
	Product APIProduct
	// PriceID is the Stripe Price for the product's current amount and currency, empty if Problem is set.
	PriceID string
	// Amount and Currency are what Stripe charges each month.
	Amount   int64
	Currency string
	// Problem says why the product cannot be sold, for example a missing price.
	Problem string
}

// AmountText is the monthly price for people, for example "25.00 EUR".
func (entry *CatalogueEntry) AmountText() string {
	if entry.Problem != "" {
		return ""
	}
	return formatStripeAmount(entry.Amount, entry.Currency)
}

// Catalogue keeps the last synchronised list. It is refreshed by the sync loop and on demand at checkout.
type Catalogue struct {
	obpClient *OBPClient

	mutex   sync.RWMutex
	entries map[string]*CatalogueEntry
	// productBankIDs are the banks with any API Product, billed by Stripe or not.
	productBankIDs []string
	lastSync       time.Time
	lastError      string
	everLoaded     bool
}

func newCatalogue(obpClient *OBPClient) *Catalogue {
	return &Catalogue{obpClient: obpClient, entries: map[string]*CatalogueEntry{}}
}

// sync reads every API Product from OBP-API and makes sure each one billed by Stripe has its Stripe Price.
func (catalogue *Catalogue) sync(ctx context.Context) error {
	products, err := catalogue.obpClient.listAPIProducts(ctx)
	if err != nil {
		catalogue.recordError(fmt.Sprintf("listing API Products: %v", err))
		return err
	}
	entries := map[string]*CatalogueEntry{}
	productBanks := map[string]bool{}
	for _, listedProduct := range products {
		productBanks[listedProduct.BankID] = true
		// The list leaves out attributes, and BILLING_SYSTEM is an attribute.
		product, err := catalogue.obpClient.getAPIProduct(ctx, listedProduct.BankID, listedProduct.APIProductCode)
		if err != nil {
			log.Printf("WARNING: catalogue: reading API Product %s: %v", productKey(listedProduct.BankID, listedProduct.APIProductCode), err)
			continue
		}
		if !product.billedByStripe() {
			continue
		}
		entry := ensureStripePrice(product)
		entries[productKey(product.BankID, product.APIProductCode)] = entry
	}
	catalogue.mutex.Lock()
	catalogue.entries = entries
	catalogue.productBankIDs = sortedKeys(productBanks)
	catalogue.lastSync = time.Now()
	catalogue.lastError = ""
	catalogue.everLoaded = true
	catalogue.mutex.Unlock()
	return nil
}

func (catalogue *Catalogue) recordError(message string) {
	log.Printf("WARNING: catalogue: %s", message)
	catalogue.mutex.Lock()
	catalogue.lastError = message
	catalogue.lastSync = time.Now()
	catalogue.mutex.Unlock()
}

// entry returns the product billed by Stripe, reading it from OBP-API and refreshing its Price, so a
// checkout always charges the product's current price. It returns nil if the product is not billed by Stripe.
func (catalogue *Catalogue) entry(ctx context.Context, bankID, apiProductCode string) (*CatalogueEntry, error) {
	product, err := catalogue.obpClient.getAPIProduct(ctx, bankID, apiProductCode)
	if err != nil {
		return nil, err
	}
	if !product.billedByStripe() {
		return nil, nil
	}
	entry := ensureStripePrice(product)
	catalogue.mutex.Lock()
	catalogue.entries[productKey(bankID, apiProductCode)] = entry
	catalogue.mutex.Unlock()
	return entry, nil
}

// cached returns the last synchronised entry for a product, or nil, without calling anything.
func (catalogue *Catalogue) cached(bankID, apiProductCode string) *CatalogueEntry {
	catalogue.mutex.RLock()
	defer catalogue.mutex.RUnlock()
	return catalogue.entries[productKey(bankID, apiProductCode)]
}

// snapshot returns the entries sorted by key, and the sync state, for the status page.
func (catalogue *Catalogue) snapshot() ([]*CatalogueEntry, time.Time, string, bool) {
	catalogue.mutex.RLock()
	defer catalogue.mutex.RUnlock()
	entries := make([]*CatalogueEntry, 0, len(catalogue.entries))
	for _, entry := range catalogue.entries {
		entries = append(entries, entry)
	}
	sort.Slice(entries, func(left, right int) bool {
		return productKey(entries[left].Product.BankID, entries[left].Product.APIProductCode) <
			productKey(entries[right].Product.BankID, entries[right].Product.APIProductCode)
	})
	return entries, catalogue.lastSync, catalogue.lastError, catalogue.everLoaded
}

// stripeBankIDs returns the banks with at least one product billed by Stripe. OBP-Stripe needs its
// subscription Scopes at each of them.
func (catalogue *Catalogue) stripeBankIDs() []string {
	catalogue.mutex.RLock()
	defer catalogue.mutex.RUnlock()
	seen := map[string]bool{}
	for _, entry := range catalogue.entries {
		seen[entry.Product.BankID] = true
	}
	return sortedKeys(seen)
}

// allProductBankIDs returns the banks with any API Product, as of the last sync.
func (catalogue *Catalogue) allProductBankIDs() []string {
	catalogue.mutex.RLock()
	defer catalogue.mutex.RUnlock()
	return append([]string(nil), catalogue.productBankIDs...)
}

func sortedKeys(set map[string]bool) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

var stripeIDUnsafe = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

// stripeProductID is the Stripe Product ID for an API Product: readable, and unique through a short hash,
// so the same API Product always finds the same Stripe Product.
func stripeProductID(bankID, apiProductCode string) string {
	readable := stripeIDUnsafe.ReplaceAllString(bankID+"_"+apiProductCode, "-")
	if len(readable) > 60 {
		readable = readable[:60]
	}
	hash := sha256.Sum256([]byte(productKey(bankID, apiProductCode)))
	return "obp_" + readable + "_" + hex.EncodeToString(hash[:])[:10]
}

// ensureStripePrice makes sure Stripe has a monthly Price with the product's amount and currency under
// its lookup_key, and returns it. A changed price gets a new Stripe Price (Prices cannot be edited);
// existing Stripe subscriptions keep the price they started on.
func ensureStripePrice(product *APIProduct) *CatalogueEntry {
	entry := &CatalogueEntry{Product: *product}
	amount, currency, err := toStripeAmount(product.MonthlySubscriptionAmount, product.MonthlySubscriptionCurrency)
	if err != nil {
		entry.Problem = err.Error()
		return entry
	}
	entry.Amount, entry.Currency = amount, currency
	lookupKey := productKey(product.BankID, product.APIProductCode)

	listParams := &stripe.PriceListParams{LookupKeys: stripe.StringSlice([]string{lookupKey}), Active: stripe.Bool(true)}
	var oldPrice *stripe.Price
	prices := price.List(listParams)
	for prices.Next() {
		oldPrice = prices.Price()
	}
	if err := prices.Err(); err != nil {
		entry.Problem = "reading the Stripe Price: " + err.Error()
		return entry
	}
	if oldPrice != nil && oldPrice.UnitAmount == amount && string(oldPrice.Currency) == currency &&
		oldPrice.Recurring != nil && oldPrice.Recurring.Interval == stripe.PriceRecurringIntervalMonth &&
		oldPrice.Recurring.IntervalCount == 1 {
		entry.PriceID = oldPrice.ID
		ensureStripeProductName(oldPrice, product)
		return entry
	}

	productID, err := ensureStripeProduct(product)
	if err != nil {
		entry.Problem = "creating the Stripe Product: " + err.Error()
		return entry
	}
	newPriceParams := &stripe.PriceParams{
		Product:           stripe.String(productID),
		Currency:          stripe.String(currency),
		UnitAmount:        stripe.Int64(amount),
		Recurring:         &stripe.PriceRecurringParams{Interval: stripe.String(string(stripe.PriceRecurringIntervalMonth))},
		LookupKey:         stripe.String(lookupKey),
		TransferLookupKey: stripe.Bool(true),
	}
	newPriceParams.AddMetadata("bank_id", product.BankID)
	newPriceParams.AddMetadata("api_product_code", product.APIProductCode)
	newPrice, err := price.New(newPriceParams)
	if err != nil {
		entry.Problem = "creating the Stripe Price: " + err.Error()
		return entry
	}
	log.Printf("INFO: catalogue: Stripe Price %s for %s is %s", newPrice.ID, lookupKey, formatStripeAmount(amount, currency))
	if oldPrice != nil {
		// No new checkout may use the old amount. Subscriptions already on it are not affected.
		if _, err := price.Update(oldPrice.ID, &stripe.PriceParams{Active: stripe.Bool(false)}); err != nil {
			log.Printf("WARNING: catalogue: archiving the old Stripe Price %s: %v", oldPrice.ID, err)
		}
	}
	entry.PriceID = newPrice.ID
	return entry
}

// ensureStripeProduct returns the Stripe Product for an API Product, creating it if needed.
func ensureStripeProduct(product *APIProduct) (string, error) {
	productID := stripeProductID(product.BankID, product.APIProductCode)
	existing, err := stripeproduct.Get(productID, nil)
	if err == nil {
		if !existing.Active || existing.Name != stripeProductName(product) {
			_, err = stripeproduct.Update(productID, &stripe.ProductParams{
				Name: stripe.String(stripeProductName(product)), Active: stripe.Bool(true)})
		}
		return productID, err
	}
	var stripeError *stripe.Error
	if !errors.As(err, &stripeError) || stripeError.Code != stripe.ErrorCodeResourceMissing {
		return "", err
	}
	productParams := &stripe.ProductParams{ID: stripe.String(productID), Name: stripe.String(stripeProductName(product))}
	productParams.AddMetadata("bank_id", product.BankID)
	productParams.AddMetadata("api_product_code", product.APIProductCode)
	_, err = stripeproduct.New(productParams)
	return productID, err
}

// ensureStripeProductName keeps the Stripe Product's name in step with the API Product's name.
func ensureStripeProductName(stripePrice *stripe.Price, product *APIProduct) {
	if stripePrice.Product == nil || stripePrice.Product.ID == "" {
		return
	}
	existing, err := stripeproduct.Get(stripePrice.Product.ID, nil)
	if err != nil || existing.Name == stripeProductName(product) {
		return
	}
	if _, err := stripeproduct.Update(existing.ID, &stripe.ProductParams{Name: stripe.String(stripeProductName(product))}); err != nil {
		log.Printf("WARNING: catalogue: renaming Stripe Product %s: %v", existing.ID, err)
	}
}

// stripeProductName is what people see in Stripe Checkout and on invoices.
func stripeProductName(product *APIProduct) string {
	name := strings.TrimSpace(product.Name)
	if name == "" {
		name = product.APIProductCode
	}
	return name
}
