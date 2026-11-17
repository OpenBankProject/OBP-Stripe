package main

import "testing"

func TestToStripeAmount(t *testing.T) {
	cases := []struct {
		amount, currency string
		wantMinorUnits   int64
		wantCurrency     string
		wantError        bool
	}{
		{"25.00", "EUR", 2500, "eur", false},
		{"25", "eur", 2500, "eur", false},
		{"0.1", "USD", 10, "usd", false},
		{"10000", "TZS", 1000000, "tzs", false},
		{"500", "JPY", 500, "jpy", false},
		{"500.5", "JPY", 0, "", true},
		{"1.234", "KWD", 1234, "kwd", false},
		{"1.005", "EUR", 0, "", true},
		{"0", "EUR", 0, "", true},
		{"-5", "EUR", 0, "", true},
		{"", "EUR", 0, "", true},
		{"ten", "EUR", 0, "", true},
		{"10", "", 0, "", true},
		{"10", "EURO", 0, "", true},
	}
	for _, testCase := range cases {
		minorUnits, currency, err := toStripeAmount(testCase.amount, testCase.currency)
		if testCase.wantError {
			if err == nil {
				t.Errorf("toStripeAmount(%q, %q) = %d %s, want an error", testCase.amount, testCase.currency, minorUnits, currency)
			}
			continue
		}
		if err != nil || minorUnits != testCase.wantMinorUnits || currency != testCase.wantCurrency {
			t.Errorf("toStripeAmount(%q, %q) = %d %q %v, want %d %q", testCase.amount, testCase.currency, minorUnits, currency, err, testCase.wantMinorUnits, testCase.wantCurrency)
		}
	}
}

func TestFormatStripeAmount(t *testing.T) {
	if formatted := formatStripeAmount(2500, "eur"); formatted != "25.00 EUR" {
		t.Errorf("got %q", formatted)
	}
	if formatted := formatStripeAmount(500, "jpy"); formatted != "500 JPY" {
		t.Errorf("got %q", formatted)
	}
}
