package runner

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
)

const defaultResponseBodyLimit = 4 * 1024 * 1024

// TokenProvider supplies a bearer token for authenticated requests.
type TokenProvider interface {
	Token(context.Context) (string, error)
}

// Request is one HTTP operation in a scenario step.
type Request struct {
	Method  string
	URL     string
	Headers http.Header
	Body    []byte
}

// Response contains a bounded HTTP response.
type Response struct {
	StatusCode int
	Header     http.Header
	Body       []byte
}

// Client executes authenticated HTTP requests.
type Client struct {
	httpClient        *http.Client
	tokenProvider     TokenProvider
	responseBodyLimit int64
}

// NewClient creates an HTTP scenario runner.
func NewClient(httpClient *http.Client, tokenProvider TokenProvider, responseBodyLimit int64) *Client {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	if responseBodyLimit <= 0 {
		responseBodyLimit = defaultResponseBodyLimit
	}

	return &Client{
		httpClient:        httpClient,
		tokenProvider:     tokenProvider,
		responseBodyLimit: responseBodyLimit,
	}
}

// Do executes a request and returns a bounded response.
func (client *Client) Do(ctx context.Context, operation Request) (*Response, error) {
	if strings.TrimSpace(operation.URL) == "" {
		return nil, errors.New("request URL is required")
	}

	method := operation.Method
	if method == "" {
		method = http.MethodGet
	}
	request, err := http.NewRequestWithContext(ctx, method, operation.URL, bytes.NewReader(operation.Body))
	if err != nil {
		return nil, errors.New("create HTTP request: invalid method or URL")
	}
	request.Header = operation.Headers.Clone()

	if client.tokenProvider != nil {
		token, err := client.tokenProvider.Token(ctx)
		if err != nil {
			return nil, errors.New("authentication failed while obtaining a bearer token")
		}
		if token == "" {
			return nil, errors.New("authentication failed: token provider returned an empty token")
		}
		request.Header.Set("Authorization", "Bearer "+token)
	}

	httpResponse, err := client.httpClient.Do(request)
	if err != nil {
		return nil, describeNetworkError(err)
	}
	defer httpResponse.Body.Close()

	body, err := io.ReadAll(io.LimitReader(httpResponse.Body, client.responseBodyLimit+1))
	if err != nil {
		return nil, errors.New("read HTTP response: body read failed")
	}
	if int64(len(body)) > client.responseBodyLimit {
		return nil, fmt.Errorf("read HTTP response: body exceeded limit of %d bytes", client.responseBodyLimit)
	}

	return &Response{
		StatusCode: httpResponse.StatusCode,
		Header:     httpResponse.Header.Clone(),
		Body:       body,
	}, nil
}

func describeNetworkError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return errors.New("execute HTTP request: timeout")
	}
	var dnsError *net.DNSError
	if errors.As(err, &dnsError) {
		if dnsError.Name != "" {
			return fmt.Errorf("execute HTTP request: DNS lookup failed for %s", dnsError.Name)
		}
		return errors.New("execute HTTP request: DNS lookup failed")
	}
	var unknownAuthority x509.UnknownAuthorityError
	if errors.As(err, &unknownAuthority) {
		return errors.New("execute HTTP request: TLS certificate is not trusted")
	}
	var hostnameError x509.HostnameError
	if errors.As(err, &hostnameError) {
		return errors.New("execute HTTP request: TLS certificate hostname mismatch")
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return errors.New("execute HTTP request: connection refused")
	}
	var operationError *net.OpError
	if errors.As(err, &operationError) && operationError.Timeout() {
		return errors.New("execute HTTP request: timeout")
	}
	return errors.New("execute HTTP request: network failure")
}
