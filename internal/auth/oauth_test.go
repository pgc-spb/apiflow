package auth

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestClientTokenSendsClientCredentialsAndCachesToken(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests.Add(1)

		if request.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", request.Method)
		}
		if got := request.Header.Get("Content-Type"); !strings.HasPrefix(got, "application/x-www-form-urlencoded") {
			t.Errorf("Content-Type = %q, want form encoded", got)
		}
		if err := request.ParseForm(); err != nil {
			t.Fatalf("ParseForm: %v", err)
		}
		if got := request.Form.Get("grant_type"); got != "client_credentials" {
			t.Errorf("grant_type = %q", got)
		}
		if got := request.Form.Get("client_id"); got != "client-id" {
			t.Errorf("client_id = %q", got)
		}
		if got := request.Form.Get("client_secret"); got != "top-secret" {
			t.Errorf("client_secret = %q", got)
		}
		if got := request.Form["scope"]; len(got) != 1 || got[0] != "api:read api:write" {
			t.Errorf("scope = %#v", got)
		}

		writer.Header().Set("Content-Type", "application/json")
		fmt.Fprint(writer, `{"access_token":"token-value","token_type":"Bearer","expires_in":3600}`)
	}))
	defer server.Close()

	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	client := NewClient(Config{
		TokenURL:     server.URL,
		ClientID:     "client-id",
		ClientSecret: "top-secret",
		Scopes:       []string{"api:read", "api:write"},
		RefreshSkew:  time.Minute,
	}, server.Client(), func() time.Time { return now })

	first, err := client.Token(context.Background())
	if err != nil {
		t.Fatalf("first Token: %v", err)
	}
	second, err := client.Token(context.Background())
	if err != nil {
		t.Fatalf("second Token: %v", err)
	}

	if first != "token-value" || second != "token-value" {
		t.Fatalf("tokens = %q, %q", first, second)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("token requests = %d, want 1", got)
	}
}

func TestClientTokenRefreshesInsideSkew(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		request := requests.Add(1)
		fmt.Fprintf(writer, `{"access_token":"token-%d","expires_in":120}`, request)
	}))
	defer server.Close()

	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	client := NewClient(Config{
		TokenURL:     server.URL,
		ClientID:     "client-id",
		ClientSecret: "top-secret",
		RefreshSkew:  30 * time.Second,
	}, server.Client(), func() time.Time { return now })

	if _, err := client.Token(context.Background()); err != nil {
		t.Fatalf("initial Token: %v", err)
	}
	now = now.Add(91 * time.Second)
	second, err := client.Token(context.Background())
	if err != nil {
		t.Fatalf("refreshed Token: %v", err)
	}

	if second != "token-2" {
		t.Fatalf("refreshed token = %q, want token-2", second)
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("token requests = %d, want 2", got)
	}
}

func TestClientTokenRedactsSecretsAndDoesNotReturnResponseBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(writer, `{"error":"invalid_client","echoed_secret":"top-secret"}`)
	}))
	defer server.Close()

	client := NewClient(Config{
		TokenURL:     server.URL,
		ClientID:     "client-id",
		ClientSecret: "top-secret",
	}, server.Client(), time.Now)

	_, err := client.Token(context.Background())
	if err == nil {
		t.Fatal("Token succeeded, want error")
	}
	if strings.Contains(err.Error(), "top-secret") {
		t.Fatalf("error leaked client secret: %v", err)
	}
	if strings.Contains(err.Error(), "invalid_client") {
		t.Fatalf("error included an untrusted response body: %v", err)
	}
	if !strings.Contains(err.Error(), "401") {
		t.Fatalf("error = %v, want status", err)
	}
}

func TestClientTokenRejectsInvalidConfiguration(t *testing.T) {
	client := NewClient(Config{}, http.DefaultClient, time.Now)

	_, err := client.Token(context.Background())
	if err == nil {
		t.Fatal("Token succeeded, want error")
	}
	if !strings.Contains(err.Error(), "token URL") {
		t.Fatalf("error = %v, want token URL validation", err)
	}
}
