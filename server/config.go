package main

import (
	"fmt"
	"net/url"
	"os"
	"strings"
)

// Config holds every setting OBP-Stripe reads. Each setting is one environment variable, read once at
// startup. In Kubernetes they come from a ConfigMap and a Secret; for local development a .env file in
// the working directory is loaded first, if there is one.
type Config struct {
	// Domain is the public base URL of OBP-Stripe, for example https://subscriptions.example.com.
	// Stripe and the OAuth2 server send the browser back to it.
	Domain string
	// ListenAddr is the address the HTTP server listens on, ":4242" unless LISTEN_ADDR is set.
	ListenAddr string
	// APIHost is the base URL of OBP-API, for example https://api.example.com.
	APIHost string

	// OAuth2 client of OBP-Stripe's Consumer. The same client is used for people logging in
	// (authorization code) and for OBP-Stripe acting as itself (client credentials).
	OAuthClientID     string
	OAuthClientSecret string
	OAuthAuthURL      string
	OAuthTokenURL     string

	StripeSecretKey     string
	StripeWebhookSecret string

	// SessionSecret signs and encrypts the session cookie. Every replica must have the same value.
	SessionSecret string
}

// setting describes one environment variable for loading and for the status page.
type setting struct {
	name     string
	required bool
	secret   bool
	target   *string
}

func (config *Config) settings() []setting {
	return []setting{
		{"DOMAIN", true, false, &config.Domain},
		{"LISTEN_ADDR", false, false, &config.ListenAddr},
		{"API_HOST", true, false, &config.APIHost},
		{"OAUTH_CLIENT_ID", true, true, &config.OAuthClientID},
		{"OAUTH_CLIENT_SECRET", true, true, &config.OAuthClientSecret},
		{"OAUTH_AUTH_URL", true, false, &config.OAuthAuthURL},
		{"OAUTH_TOKEN_URL", true, false, &config.OAuthTokenURL},
		{"STRIPE_SECRET_KEY", true, true, &config.StripeSecretKey},
		{"STRIPE_WEBHOOK_SECRET", true, true, &config.StripeWebhookSecret},
		{"SESSION_SECRET", true, true, &config.SessionSecret},
	}
}

// loadConfig reads the settings from the environment and refuses to start if a required one is missing
// or looks broken. A value with whitespace or '#' is usually an inline comment in a .env file, which
// dotenv loaders keep as part of the value.
func loadConfig() (*Config, error) {
	config := &Config{}
	var problems []string
	for _, item := range config.settings() {
		value := strings.TrimSpace(os.Getenv(item.name))
		*item.target = value
		if value == "" {
			if item.required {
				problems = append(problems, item.name+" is not set")
			}
			continue
		}
		if strings.ContainsAny(value, " \t#") {
			problems = append(problems, item.name+" contains a space or '#' (an inline comment in a .env file?)")
		}
	}
	if config.ListenAddr == "" {
		config.ListenAddr = ":4242"
	}
	config.Domain = strings.TrimRight(config.Domain, "/")
	config.APIHost = strings.TrimRight(config.APIHost, "/")
	for _, urlSetting := range []struct{ name, value string }{
		{"DOMAIN", config.Domain}, {"API_HOST", config.APIHost},
		{"OAUTH_AUTH_URL", config.OAuthAuthURL}, {"OAUTH_TOKEN_URL", config.OAuthTokenURL},
	} {
		if urlSetting.value == "" {
			continue
		}
		parsed, err := url.Parse(urlSetting.value)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			problems = append(problems, urlSetting.name+" is not an http(s) URL")
		}
	}
	if config.SessionSecret != "" && len(config.SessionSecret) < 32 {
		problems = append(problems, "SESSION_SECRET must be at least 32 characters")
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("configuration: %s", strings.Join(problems, "; "))
	}
	return config, nil
}

// secureCookies is true when OBP-Stripe is served over https, so the session cookie is marked Secure.
func (config *Config) secureCookies() bool {
	return strings.HasPrefix(config.Domain, "https://")
}
