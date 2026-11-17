package main

import (
	"fmt"
	"math/big"
	"strings"
)

// Stripe amounts are integers in the currency's smallest unit. Most currencies have two decimal places;
// these have none or three (https://docs.stripe.com/currencies#zero-decimal).
var zeroDecimalCurrencies = map[string]bool{
	"bif": true, "clp": true, "djf": true, "gnf": true, "jpy": true, "kmf": true, "krw": true, "mga": true,
	"pyg": true, "rwf": true, "ugx": true, "vnd": true, "vuv": true, "xaf": true, "xof": true, "xpf": true,
}

var threeDecimalCurrencies = map[string]bool{"bhd": true, "jod": true, "kwd": true, "omr": true, "tnd": true}

// toStripeAmount converts an API Product's monthly_subscription_amount (a decimal string such as
// "25.00") and currency (such as "EUR") into Stripe's lower-case currency and smallest-unit amount.
func toStripeAmount(amountText, currencyText string) (int64, string, error) {
	currency := strings.ToLower(strings.TrimSpace(currencyText))
	if len(currency) != 3 {
		return 0, "", fmt.Errorf("monthly_subscription_currency %q is not a three-letter currency code", currencyText)
	}
	amount, ok := new(big.Rat).SetString(strings.TrimSpace(amountText))
	if !ok {
		return 0, "", fmt.Errorf("monthly_subscription_amount %q is not a number", amountText)
	}
	if amount.Sign() <= 0 {
		return 0, "", fmt.Errorf("monthly_subscription_amount must be more than zero for a product billed by Stripe")
	}
	decimalPlaces := int64(2)
	if zeroDecimalCurrencies[currency] {
		decimalPlaces = 0
	} else if threeDecimalCurrencies[currency] {
		decimalPlaces = 3
	}
	scale := new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(decimalPlaces), nil))
	minorUnits := new(big.Rat).Mul(amount, scale)
	if !minorUnits.IsInt() {
		return 0, "", fmt.Errorf("monthly_subscription_amount %q has more decimal places than %s allows", amountText, strings.ToUpper(currency))
	}
	if !minorUnits.Num().IsInt64() {
		return 0, "", fmt.Errorf("monthly_subscription_amount %q is too large", amountText)
	}
	return minorUnits.Num().Int64(), currency, nil
}

// formatStripeAmount shows a smallest-unit amount for people, for example "25.00 EUR".
func formatStripeAmount(minorUnits int64, currency string) string {
	decimalPlaces := 2
	if zeroDecimalCurrencies[currency] {
		decimalPlaces = 0
	} else if threeDecimalCurrencies[currency] {
		decimalPlaces = 3
	}
	amount := new(big.Rat).SetFrac(big.NewInt(minorUnits), new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimalPlaces)), nil))
	return amount.FloatString(decimalPlaces) + " " + strings.ToUpper(currency)
}
