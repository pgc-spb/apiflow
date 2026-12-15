package runner

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type staticTokenProvider struct {
	token string
	err   error
	calls int
}

func (provider *staticTokenProvider) Token(context.Context) (string, error) {
	provider.calls++
	return provider.token, provider.err
}

func TestClientInjectsBearerTokenAndPreservesHeaders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if got := request.Header.Get("Authorization"); got != "Bearer fresh-token" {
			t.Errorf("Authorization = %q", got)
		}
		if got := request.Header.Get("X-Scenario"); got != "smoke" {
			t.Errorf("X-Scenario = %q", got)
		}
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Fatalf("ReadAll: %v", err)
		}
		if string(body) != `{"hello":"world"}` {
			t.Errorf("body = %q", body)
		}
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusCreated)
		_, _ = writer.Write([]byte(`{"id":"123"}`))
	}))
	defer server.Close()

	provider := &staticTokenProvider{token: "fresh-token"}
	client := NewClient(server.Client(), provider, 1024)
	headers := http.Header{
		"Authorization": []string{"Bearer stale-token"},
		"X-Scenario":    []string{"smoke"},
	}

	response, err := client.Do(context.Background(), Request{
		Method:  http.MethodPost,
		URL:     server.URL + "/resources",
		Headers: headers,
		Body:    []byte(`{"hello":"world"}`),
	})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("status = %d", response.StatusCode)
	}
	if response.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("Content-Type = %q", response.Header.Get("Content-Type"))
	}
	if string(response.Body) != `{"id":"123"}` {
		t.Fatalf("body = %q", response.Body)
	}
	if provider.calls != 1 {
		t.Fatalf("token calls = %d, want 1", provider.calls)
	}
	if got := headers.Get("Authorization"); got != "Bearer stale-token" {
		t.Fatalf("input headers mutated: %q", got)
	}
}

func TestClientBoundsResponseBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = writer.Write([]byte("12345"))
	}))
	defer server.Close()

	client := NewClient(server.Client(), nil, 3)
	_, err := client.Do(context.Background(), Request{Method: http.MethodGet, URL: server.URL})
	if err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("error = %v, want body limit error", err)
	}
}

func TestClientClassifiesTokenFailureWithoutLeakingDetails(t *testing.T) {
	provider := &staticTokenProvider{err: errors.New("secret token endpoint detail")}
	client := NewClient(http.DefaultClient, provider, 1024)

	_, err := client.Do(context.Background(), Request{Method: http.MethodGet, URL: "https://api.example.test/items"})
	if err == nil {
		t.Fatal("Do succeeded, want error")
	}
	if strings.Contains(err.Error(), "secret token endpoint detail") {
		t.Fatalf("error leaked token failure: %v", err)
	}
	if !strings.Contains(err.Error(), "authentication") {
		t.Fatalf("error = %v, want authentication classification", err)
	}
}

func TestClientRejectsInvalidRequest(t *testing.T) {
	client := NewClient(http.DefaultClient, nil, 1024)

	_, err := client.Do(context.Background(), Request{URL: ""})
	if err == nil || !strings.Contains(err.Error(), "URL") {
		t.Fatalf("error = %v, want URL validation", err)
	}
}

func TestDescribeNetworkErrorReportsDNSHost(t *testing.T) {
	err := describeNetworkError(&net.DNSError{Err: "no such host", Name: "api.example.test"})
	if !strings.Contains(err.Error(), "DNS lookup failed for api.example.test") {
		t.Fatalf("error = %v, want DNS host", err)
	}
}
