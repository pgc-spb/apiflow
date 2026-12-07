package auth

import (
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

const defaultRefreshSkew = 30 * time.Second

// Config describes an OAuth2 client-credentials flow.
type Config struct {
	TokenURL     string
	ClientID     string
	ClientSecret string
	Scopes       []string
	RefreshSkew  time.Duration
}

// Client fetches and caches OAuth2 access tokens.
type Client struct {
	config     Config
	httpClient *http.Client
	now        func() time.Time

	mu        sync.Mutex
	token     string
	expiresAt time.Time
}

type tokenResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	ExpiresIn   int64  `json:"expires_in"`
}

// NewClient creates an OAuth2 client-credentials client.
func NewClient(config Config, httpClient *http.Client, now func() time.Time) *Client {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	if now == nil {
		now = time.Now
	}

	return &Client{
		config:     config,
		httpClient: httpClient,
		now:        now,
	}
}

// Token returns a non-expired bearer token, refreshing it when necessary.
func (client *Client) Token(ctx context.Context) (string, error) {
	if err := validateConfig(client.config); err != nil {
		return "", err
	}

	client.mu.Lock()
	defer client.mu.Unlock()

	if client.token != "" && client.now().Add(refreshSkew(client.config.RefreshSkew)).Before(client.expiresAt) {
		return client.token, nil
	}

	token, expiresAt, err := client.fetchToken(ctx)
	if err != nil {
		return "", err
	}

	client.token = token
	client.expiresAt = expiresAt
	return token, nil
}

func (client *Client) fetchToken(ctx context.Context) (string, time.Time, error) {
	form := url.Values{
		"grant_type":    []string{"client_credentials"},
		"client_id":     []string{client.config.ClientID},
		"client_secret": []string{client.config.ClientSecret},
	}
	if scopes := strings.Join(client.config.Scopes, " "); scopes != "" {
		form.Set("scope", scopes)
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, client.config.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", time.Time{}, fmt.Errorf("create token request: %w", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "application/json")

	response, err := client.httpClient.Do(request)
	if err != nil {
		return "", time.Time{}, errors.New("request OAuth token: request failed")
	}
	defer response.Body.Close()

	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		return "", time.Time{}, fmt.Errorf("request OAuth token: status %d", response.StatusCode)
	}

	var payload tokenResponse
	decoder := json.NewDecoder(io.LimitReader(response.Body, 64*1024))
	if err := decoder.Decode(&payload); err != nil {
		return "", time.Time{}, errors.New("request OAuth token: invalid JSON response")
	}
	if payload.AccessToken == "" {
		return "", time.Time{}, errors.New("request OAuth token: response omitted access_token")
	}
	if payload.TokenType != "" && !strings.EqualFold(payload.TokenType, "Bearer") {
		return "", time.Time{}, errors.New("request OAuth token: response used an unsupported token type")
	}
	if payload.ExpiresIn <= 0 {
		return "", time.Time{}, errors.New("request OAuth token: response omitted a positive expires_in")
	}

	return payload.AccessToken, client.now().Add(time.Duration(payload.ExpiresIn) * time.Second), nil
}

func validateConfig(config Config) error {
	if strings.TrimSpace(config.TokenURL) == "" {
		return errors.New("OAuth token URL is required")
	}
	if parsed, err := url.ParseRequestURI(config.TokenURL); err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return errors.New("OAuth token URL must be an absolute URL")
	}
	if config.ClientID == "" {
		return errors.New("OAuth client ID is required")
	}
	if config.ClientSecret == "" {
		return errors.New("OAuth client secret is required")
	}
	if config.RefreshSkew < 0 {
		return errors.New("OAuth refresh skew cannot be negative")
	}
	return nil
}

func refreshSkew(configured time.Duration) time.Duration {
	if configured == 0 {
		return defaultRefreshSkew
	}
	return configured
}
