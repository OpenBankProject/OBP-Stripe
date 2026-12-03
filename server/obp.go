package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// OBP API versions. Never older than v5.1.0.
const (
	obpV510 = "/obp/v5.1.0"
	obpV600 = "/obp/v6.0.0"
	obpV700 = "/obp/v7.0.0"
)

// tokenMargin is how long before its expiry the application token is replaced, so a request never
// leaves with a token that expires on the way.
const tokenMargin = 30 * time.Second

// OBPClient calls OBP-API. Calls made with appToken are OBP-Stripe acting as itself: a client
// credentials token of its Consumer, which is a Platform App, so OBP checks the Consumer's Scopes.
// Calls made with a person's token act for that person.
type OBPClient struct {
	config     *Config
	httpClient *http.Client

	tokenMutex     sync.Mutex
	appToken       string
	appTokenExpiry time.Time
}

func newOBPClient(config *Config) *OBPClient {
	return &OBPClient{config: config, httpClient: &http.Client{Timeout: 30 * time.Second}}
}

// OBPError is a response from OBP-API that was not 2xx.
type OBPError struct {
	Method     string
	Path       string
	StatusCode int
	// Message is OBP's error message, for example "OBP-20006: User is missing one or more roles: ...".
	Message string
}

func (obpError *OBPError) Error() string {
	return fmt.Sprintf("%s %s returned %d: %s", obpError.Method, obpError.Path, obpError.StatusCode, obpError.Message)
}

// isOBPStatus reports whether err is an OBP response with the given HTTP status.
func isOBPStatus(err error, statusCode int) bool {
	var obpError *OBPError
	return errors.As(err, &obpError) && obpError.StatusCode == statusCode
}

// fetchAppToken gets a new application token with the client credentials grant.
func (client *OBPClient) fetchAppToken(ctx context.Context) error {
	form := url.Values{"grant_type": {"client_credentials"}, "scope": {"openid"}}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, client.config.OAuthTokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	request.SetBasicAuth(client.config.OAuthClientID, client.config.OAuthClientSecret)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := client.httpClient.Do(request)
	if err != nil {
		return fmt.Errorf("client credentials token request failed: %w", err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("client credentials token request returned %d: %s", response.StatusCode, strings.TrimSpace(string(body)))
	}
	var tokenResponse struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tokenResponse); err != nil || tokenResponse.AccessToken == "" {
		return fmt.Errorf("client credentials token response has no access_token")
	}
	expiresIn := time.Duration(tokenResponse.ExpiresIn) * time.Second
	if expiresIn <= tokenMargin {
		expiresIn = 5 * time.Minute
	}
	client.appToken = tokenResponse.AccessToken
	client.appTokenExpiry = time.Now().Add(expiresIn - tokenMargin)
	return nil
}

// getAppToken returns a valid application token, fetching a new one when needed.
func (client *OBPClient) getAppToken(ctx context.Context) (string, error) {
	client.tokenMutex.Lock()
	defer client.tokenMutex.Unlock()
	if client.appToken == "" || !time.Now().Before(client.appTokenExpiry) {
		if err := client.fetchAppToken(ctx); err != nil {
			return "", err
		}
	}
	return client.appToken, nil
}

// dropAppToken forgets the application token, so the next call fetches a new one.
func (client *OBPClient) dropAppToken() {
	client.tokenMutex.Lock()
	client.appToken = ""
	client.tokenMutex.Unlock()
}

// asApp calls OBP-API as OBP-Stripe itself. On a 401 it fetches a new token and tries once more,
// because the token may have been revoked.
func (client *OBPClient) asApp(ctx context.Context, method, path string, requestBody, responseBody any) error {
	for attempt := 0; ; attempt++ {
		token, err := client.getAppToken(ctx)
		if err != nil {
			return err
		}
		err = client.call(ctx, token, method, path, requestBody, responseBody)
		if attempt == 0 && isOBPStatus(err, http.StatusUnauthorized) {
			client.dropAppToken()
			continue
		}
		return err
	}
}

// asUser calls OBP-API with a person's access token.
func (client *OBPClient) asUser(ctx context.Context, userToken, method, path string, requestBody, responseBody any) error {
	if userToken == "" {
		return &OBPError{Method: method, Path: path, StatusCode: http.StatusUnauthorized, Message: "not logged in"}
	}
	return client.call(ctx, userToken, method, path, requestBody, responseBody)
}

func (client *OBPClient) call(ctx context.Context, token, method, path string, requestBody, responseBody any) error {
	var bodyReader io.Reader
	if requestBody != nil {
		encoded, err := json.Marshal(requestBody)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, client.config.APIHost+path, bodyReader)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	started := time.Now()
	response, err := client.httpClient.Do(request)
	if err != nil {
		// Timed for GET /monitoring/telemetry as stripe.obp_api.calls, by outcome
		monitor.recordOBPAPICall(0, time.Since(started).Seconds())
		return fmt.Errorf("%s %s failed: %w", method, path, err)
	}
	monitor.recordOBPAPICall(response.StatusCode, time.Since(started).Seconds())
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 10<<20))
	if err != nil {
		return fmt.Errorf("%s %s: reading the response failed: %w", method, path, err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return &OBPError{Method: method, Path: path, StatusCode: response.StatusCode, Message: obpErrorMessage(body)}
	}
	if responseBody == nil || len(body) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, responseBody); err != nil {
		return fmt.Errorf("%s %s: unexpected response: %w", method, path, err)
	}
	return nil
}

// obpErrorMessage reads the message from an OBP error body, or returns the body itself.
func obpErrorMessage(body []byte) string {
	var errorBody struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &errorBody) == nil && errorBody.Message != "" {
		return errorBody.Message
	}
	text := strings.TrimSpace(string(body))
	if len(text) > 500 {
		text = text[:500] + "…"
	}
	return text
}

// pathEscape escapes one path segment.
func pathEscape(segment string) string {
	return url.PathEscape(segment)
}
