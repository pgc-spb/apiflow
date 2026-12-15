package scenario

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	apiflowopenapi "github.com/pgc-spb/apiflow/internal/openapi"
	"github.com/pgc-spb/apiflow/internal/profile"
	"github.com/pgc-spb/apiflow/internal/runner"
)

type fakeHTTPClient struct {
	requests []runner.Request
	respond  func(runner.Request) (*runner.Response, error)
}

func (client *fakeHTTPClient) Do(_ context.Context, request runner.Request) (*runner.Response, error) {
	client.requests = append(client.requests, request)
	return client.respond(request)
}

func TestParseRequiresExplicitSteps(t *testing.T) {
	_, err := Parse(strings.NewReader(`
name: empty
profile: rec
steps: []
`))
	if err == nil || !strings.Contains(err.Error(), "steps") {
		t.Fatalf("error = %v", err)
	}
}

func TestParseAcceptsRootResponseTypeOverride(t *testing.T) {
	_, err := Parse(strings.NewReader(`
name: root-response
profile: rec
steps:
  - name: list
    request:
      method: GET
      path: /resources
    expect:
      status: 200
    contract:
      response:
        overrides:
          - path: $
            types: [array]
            reason: live API returns a collection
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
}

func TestParseAcceptsRequestTypeOverride(t *testing.T) {
	_, err := Parse(strings.NewReader(`
name: request-override
profile: rec
steps:
  - name: create
    request:
      method: POST
      path: /resources
    expect:
      status: 200
    contract:
      request:
        overrides:
          - path: $.items.0.details
            types: [object]
            reason: the OpenAPI oneOf is ambiguous
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
}

func TestExecutorCapturesValuesAndRunsCleanupInReverse(t *testing.T) {
	workflow, err := Parse(strings.NewReader(`
name: subscription-crud
profile: rec
steps:
  - name: create
    request:
      method: POST
      path: /resources
      body: '{"name":"first"}'
    expect:
      status: 201
    capture:
      resource_id: response.id
  - name: read
    request:
      method: GET
      path: /resources/${captures.resource_id}
    expect:
      status: 200
cleanup:
  - name: delete-reading
    request:
      method: DELETE
      path: /resources/${captures.resource_id}/reading
    expect:
      status: 204
  - name: delete-resource
    request:
      method: DELETE
      path: /resources/${captures.resource_id}
    expect:
      status: 204
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	index, err := apiflowopenapi.Compile([]byte(`
openapi: 3.1.0
info: {title: Test, version: v1}
paths:
  /resources:
    post:
      operationId: createResource
      responses:
        "201": {description: Created}
  /resources/{id}:
    get:
      operationId: getResource
      responses:
        "200": {description: OK}
    delete:
      operationId: deleteResource
      responses:
        "204": {description: Deleted}
  /resources/{id}/reading:
    delete:
      operationId: deleteReading
      responses:
        "204": {description: Deleted}
`))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	client := &fakeHTTPClient{respond: func(request runner.Request) (*runner.Response, error) {
		switch request.Method {
		case http.MethodPost:
			return &runner.Response{StatusCode: http.StatusCreated, Body: []byte(`{"response":{"id":"res-123"}}`)}, nil
		case http.MethodGet:
			return &runner.Response{StatusCode: http.StatusOK}, nil
		case http.MethodDelete:
			return &runner.Response{StatusCode: http.StatusNoContent}, nil
		default:
			return nil, errors.New("unexpected request")
		}
	}}

	executor := NewExecutor("https://api.example.test", client, index, profile.CleanupAlways)
	report, err := executor.Run(context.Background(), workflow)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	var paths []string
	for _, request := range client.requests {
		paths = append(paths, request.Method+" "+request.URL)
	}
	want := []string{
		"POST https://api.example.test/resources",
		"GET https://api.example.test/resources/res-123",
		"DELETE https://api.example.test/resources/res-123",
		"DELETE https://api.example.test/resources/res-123/reading",
	}
	if !reflect.DeepEqual(paths, want) {
		t.Fatalf("requests = %#v, want %#v", paths, want)
	}
	if report.Captures["resource_id"] != "res-123" {
		t.Fatalf("captures = %#v", report.Captures)
	}
}

func TestExecutorAlwaysRunsCleanupAfterFailure(t *testing.T) {
	workflow, err := Parse(strings.NewReader(`
name: failed-create
profile: rec
requires_cleanup: true
steps:
  - name: create
    request: {method: POST, path: /resources, body: '{}'}
    expect: {status: 201}
    capture: {resource_id: id}
cleanup:
  - name: delete
    request:
      method: DELETE
      path: /resources/${captures.resource_id}
    expect: {status: 204}
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	index, err := apiflowopenapi.Compile([]byte(`
openapi: 3.1.0
info: {title: Test, version: v1}
paths:
  /resources:
    post:
      operationId: create
      responses: {"201": {description: Created}, "503": {description: Unavailable}}
  /resources/{id}:
    delete:
      operationId: delete
      responses: {"204": {description: Deleted}}
`))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	client := &fakeHTTPClient{respond: func(request runner.Request) (*runner.Response, error) {
		if request.Method == http.MethodPost {
			return &runner.Response{StatusCode: http.StatusServiceUnavailable, Body: []byte(`{"id":"res-123"}`)}, nil
		}
		return &runner.Response{StatusCode: http.StatusNoContent}, nil
	}}

	executor := NewExecutor("https://api.example.test", client, index, profile.CleanupAlways)
	_, err = executor.Run(context.Background(), workflow)
	if err == nil || !strings.Contains(err.Error(), "status") {
		t.Fatalf("error = %v", err)
	}
	if len(client.requests) != 2 || client.requests[1].Method != http.MethodDelete {
		t.Fatalf("cleanup did not run: %#v", client.requests)
	}
}

func TestExecutorRejectsUndocumentedResponseStatus(t *testing.T) {
	workflow, err := Parse(strings.NewReader(`
name: contract
profile: rec
steps:
  - name: list
    request: {method: GET, path: /communities}
    expect: {status: 502}
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	index, err := apiflowopenapi.Compile([]byte(`
openapi: 3.1.0
info: {title: Test, version: v1}
paths:
  /communities:
    get:
      operationId: list
      responses: {"200": {description: OK}}
`))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	client := &fakeHTTPClient{respond: func(runner.Request) (*runner.Response, error) {
		return &runner.Response{StatusCode: http.StatusBadGateway}, nil
	}}

	_, err = NewExecutor("https://api.example.test", client, index, profile.CleanupNever).Run(context.Background(), workflow)
	if err == nil || !strings.Contains(err.Error(), "OpenAPI") {
		t.Fatalf("error = %v", err)
	}
}

func TestExecutorValidatesManagedAuthorizationHeader(t *testing.T) {
	workflow, err := Parse(strings.NewReader(`
name: managed-auth
profile: rec
steps:
  - name: list
    request: {method: GET, path: /communities}
    expect: {status: 200}
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	index, err := apiflowopenapi.Compile([]byte(`
openapi: 3.1.0
info: {title: Test, version: v1}
paths:
  /communities:
    get:
      operationId: list
      parameters:
        - name: Authorization
          in: header
          required: true
          schema: {type: string}
      responses: {"200": {description: OK}}
`))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	client := &fakeHTTPClient{respond: func(runner.Request) (*runner.Response, error) {
		return &runner.Response{StatusCode: http.StatusOK}, nil
	}}

	_, err = NewExecutor("https://api.example.test", client, index, profile.CleanupNever).Run(context.Background(), workflow)
	if err != nil {
		t.Fatalf("Run rejected runner-managed Authorization: %v", err)
	}
}

func TestExecutorRejectsInvalidRequestBodyBeforeHTTP(t *testing.T) {
	workflow, err := Parse(strings.NewReader(`
name: invalid-request
profile: rec
steps:
  - name: create
    request:
      method: POST
      path: /resources
      headers: {Content-Type: application/json}
      body: '{"name":""}'
    expect: {status: 201}
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	index := compileContractIndex(t)
	client := &fakeHTTPClient{respond: func(runner.Request) (*runner.Response, error) {
		return &runner.Response{StatusCode: http.StatusCreated}, nil
	}}

	_, err = NewExecutor("https://api.example.test", client, index, profile.CleanupNever).Run(context.Background(), workflow)
	if err == nil || !strings.Contains(err.Error(), "request contract") || !strings.Contains(err.Error(), "name") {
		t.Fatalf("error = %v", err)
	}
	if len(client.requests) != 0 {
		t.Fatalf("invalid request reached HTTP: %#v", client.requests)
	}
}

func TestExecutorAllowsDeclaredUndocumentedStatus(t *testing.T) {
	workflow, err := Parse(strings.NewReader(`
name: rejected-create
profile: rec
steps:
  - name: create
    request: {method: POST, path: /resources, body: '{}'}
    expect:
      status: 400
      body_contains: "already exists"
    contract:
      response:
        status_codes: [400]
        status_reason: The live API returns 400 for the duplicate resource
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	index, err := apiflowopenapi.Compile([]byte(`
openapi: 3.1.0
info: {title: Duplicate Test, version: v1}
paths:
  /resources:
    post:
      operationId: createResource
      responses:
        "200": {description: OK}
`))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	client := &fakeHTTPClient{respond: func(runner.Request) (*runner.Response, error) {
		return &runner.Response{
			StatusCode: http.StatusBadRequest,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       []byte(`{"detail":"resource already exists"}`),
		}, nil
	}}

	report, err := NewExecutor("https://api.example.test", client, index, profile.CleanupNever).Run(context.Background(), workflow)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(report.ContractOverrides) != 1 || !strings.Contains(report.ContractOverrides[0], "HTTP 400") {
		t.Fatalf("contract overrides = %#v", report.ContractOverrides)
	}
}

func TestExecutorCapturesOptionalValueWhenPresent(t *testing.T) {
	workflow, err := Parse(strings.NewReader(`
name: optional-capture-present
profile: rec
steps:
  - name: create
    request: {method: POST, path: /resources, body: '{}'}
    expect: {status: 201}
    capture_optional: {resource_id: id}
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	index, err := apiflowopenapi.Compile([]byte(`
openapi: 3.1.0
info: {title: Optional Capture Present, version: v1}
paths:
  /resources:
    post:
      operationId: createResource
      responses:
        "201": {description: Created}
`))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	client := &fakeHTTPClient{respond: func(runner.Request) (*runner.Response, error) {
		return &runner.Response{
			StatusCode: http.StatusCreated,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       []byte(`{"id":"res-123"}`),
		}, nil
	}}

	report, err := NewExecutor("https://api.example.test", client, index, profile.CleanupNever).Run(context.Background(), workflow)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if report.Captures["resource_id"] != "res-123" {
		t.Fatalf("optional capture = %#v", report.Captures)
	}
}

func TestExecutorAllowsOptionalCaptureToBeMissing(t *testing.T) {
	workflow, err := Parse(strings.NewReader(`
name: optional-capture
profile: rec
steps:
  - name: create
    request: {method: POST, path: /resources, body: '{}'}
    expect: {status: 400}
    capture_optional: {resource_id: id}
    contract:
      response:
        status_codes: [400]
        status_reason: The live API rejects this create request
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	index, err := apiflowopenapi.Compile([]byte(`
openapi: 3.1.0
info: {title: Optional Capture, version: v1}
paths:
  /resources:
    post:
      operationId: createResource
      responses:
        "200": {description: OK}
`))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	client := &fakeHTTPClient{respond: func(runner.Request) (*runner.Response, error) {
		return &runner.Response{
			StatusCode: http.StatusBadRequest,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       []byte(`{"detail":"rejected"}`),
		}, nil
	}}

	report, err := NewExecutor("https://api.example.test", client, index, profile.CleanupNever).Run(context.Background(), workflow)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if _, captured := report.Captures["resource_id"]; captured {
		t.Fatalf("missing optional capture was recorded: %#v", report.Captures)
	}
}

func TestExecutorSkipsCleanupWhenNamedCaptureIsUnavailable(t *testing.T) {
	workflow, err := Parse(strings.NewReader(`
name: conditional-cleanup
profile: rec
requires_cleanup: true
steps:
  - name: create
    request: {method: POST, path: /resources, body: '{}'}
    expect: {status: 400}
    capture_optional: {resource_id: id}
    contract:
      response:
        status_codes: [400]
        status_reason: The live API rejects this create request
cleanup:
  - name: delete
    when_capture: resource_id
    request: {method: DELETE, path: "/resources/${captures.resource_id}"}
    expect: {status: 204}
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	index, err := apiflowopenapi.Compile([]byte(`
openapi: 3.1.0
info: {title: Conditional Cleanup, version: v1}
paths:
  /resources:
    post:
      operationId: createResource
      responses:
        "200": {description: OK}
  /resources/{id}:
    delete:
      operationId: deleteResource
      responses:
        "204": {description: Deleted}
`))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	client := &fakeHTTPClient{respond: func(runner.Request) (*runner.Response, error) {
		return &runner.Response{
			StatusCode: http.StatusBadRequest,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       []byte(`{"detail":"rejected"}`),
		}, nil
	}}

	_, err = NewExecutor("https://api.example.test", client, index, profile.CleanupAlways).Run(context.Background(), workflow)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(client.requests) != 1 {
		t.Fatalf("conditional cleanup ran without its capture: %#v", client.requests)
	}
}

func TestExecutorAllowsJSONPathResponseContains(t *testing.T) {
	workflow, err := Parse(strings.NewReader(`
name: json-response
profile: rec
steps:
  - name: create
    request: {method: POST, path: /resources, body: '{}'}
    expect:
      status: 400
      body:
        jsonpath:
          $.detail:
            contains: "already exists"
    contract:
      response:
        status_codes: [400]
        status_reason: The live API rejects duplicate resources
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	index, err := apiflowopenapi.Compile([]byte(`
openapi: 3.1.0
info: {title: JSON Assertion, version: v1}
paths:
  /resources:
    post:
      operationId: createResource
      responses:
        "200": {description: OK}
`))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	client := &fakeHTTPClient{respond: func(runner.Request) (*runner.Response, error) {
		return &runner.Response{
			StatusCode: http.StatusBadRequest,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       []byte(`{"detail":"resource already exists"}`),
		}, nil
	}}

	_, err = NewExecutor("https://api.example.test", client, index, profile.CleanupNever).Run(context.Background(), workflow)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestExecutorRejectsJSONPathResponseMismatch(t *testing.T) {
	workflow, err := Parse(strings.NewReader(`
name: json-response-mismatch
profile: rec
steps:
  - name: create
    request: {method: POST, path: /resources, body: '{}'}
    expect:
      status: 400
      body:
        jsonpath:
          $.detail:
            contains: "already exists"
    contract:
      response:
        status_codes: [400]
        status_reason: The live API rejects duplicate resources
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	index, err := apiflowopenapi.Compile([]byte(`
openapi: 3.1.0
info: {title: JSON Assertion Mismatch, version: v1}
paths:
  /resources:
    post:
      operationId: createResource
      responses:
        "200": {description: OK}
`))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	client := &fakeHTTPClient{respond: func(runner.Request) (*runner.Response, error) {
		return &runner.Response{
			StatusCode: http.StatusBadRequest,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       []byte(`{"detail":"validation failed"}`),
		}, nil
	}}

	_, err = NewExecutor("https://api.example.test", client, index, profile.CleanupNever).Run(context.Background(), workflow)
	if err == nil || !strings.Contains(err.Error(), "response body assertion") ||
		!strings.Contains(err.Error(), "already exists") {
		t.Fatalf("error = %v", err)
	}
}

func TestExecutorSkipsCleanupWhenCaptureIsUnavailable(t *testing.T) {
	workflow, err := Parse(strings.NewReader(`
name: failed-create
profile: rec
requires_cleanup: true
steps:
  - name: create
    request: {method: POST, path: /resources, body: '{}'}
    expect: {status: 200}
    capture: {resource_id: id}
cleanup:
  - name: delete
    request: {method: DELETE, path: "/resources/${captures.resource_id}"}
    expect: {status: 204}
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	index, err := apiflowopenapi.Compile([]byte(`
openapi: 3.1.0
info: {title: Failed Create, version: v1}
paths:
  /resources:
    post:
      operationId: createResource
      responses:
        "200": {description: OK}
  /resources/{id}:
    delete:
      operationId: deleteResource
      responses:
        "204": {description: Deleted}
`))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	client := &fakeHTTPClient{respond: func(runner.Request) (*runner.Response, error) {
		return &runner.Response{StatusCode: http.StatusBadRequest, Body: []byte(`{"detail":"failed"}`)}, nil
	}}

	_, err = NewExecutor("https://api.example.test", client, index, profile.CleanupAlways).Run(context.Background(), workflow)
	if err == nil {
		t.Fatal("Run unexpectedly succeeded")
	}
	if len(client.requests) != 1 {
		t.Fatalf("cleanup ran after capture was unavailable: %#v", client.requests)
	}
}

func TestExecutorAllowsDeclaredResponseTypeOverride(t *testing.T) {
	workflow, err := Parse(strings.NewReader(`
name: nullable-address-line
profile: rec
steps:
  - name: read
    request: {method: GET, path: /resources/123}
    expect: {status: 200}
    contract:
      response:
        overrides:
          - path: $.insuree.address.line2
            types: [string, "null"]
            reason: The live API currently returns null for addresses without a second line
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	index, err := apiflowopenapi.Compile([]byte(`
openapi: 3.1.0
info: {title: Override Test, version: v1}
paths:
  /resources/{id}:
    get:
      operationId: getResource
      parameters:
        - {name: id, in: path, required: true, schema: {type: string}}
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema:
                type: object
                required: [insuree]
                properties:
                  insuree:
                    type: object
                    required: [address]
                    properties:
                      address:
                        type: object
                        required: [line2]
                        properties:
                          line2: {type: string}
`))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	client := &fakeHTTPClient{respond: func(runner.Request) (*runner.Response, error) {
		return &runner.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       []byte(`{"insuree":{"address":{"line2":null}}}`),
		}, nil
	}}

	report, err := NewExecutor("https://api.example.test", client, index, profile.CleanupNever).Run(context.Background(), workflow)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(report.ContractOverrides) != 1 || report.ContractOverrides[0] != "read: $.insuree.address.line2" {
		t.Fatalf("overrides = %#v", report.ContractOverrides)
	}
}

func TestExecutorDoesNotExtendOverrideBeyondDeclaredTypes(t *testing.T) {
	workflow, err := Parse(strings.NewReader(`
name: invalid-null-override
profile: rec
steps:
  - name: read
    request: {method: GET, path: /resources/123}
    expect: {status: 200}
    contract:
      response:
        overrides:
          - path: $.id
            types: [string, "null"]
            reason: nullable identifier contract defect
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	index := compileContractIndex(t)
	client := &fakeHTTPClient{respond: func(runner.Request) (*runner.Response, error) {
		return &runner.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       []byte(`{"id":123}`),
		}, nil
	}}

	_, err = NewExecutor("https://api.example.test", client, index, profile.CleanupNever).Run(context.Background(), workflow)
	if err == nil || !strings.Contains(err.Error(), "response contract") {
		t.Fatalf("error = %v", err)
	}
}

func TestParseRejectsContractOverrideWithoutReason(t *testing.T) {
	_, err := Parse(strings.NewReader(`
name: undocumented-override
profile: rec
steps:
  - name: read
    request: {method: GET, path: /resources/123}
    expect: {status: 200}
    contract:
      response:
        overrides:
          - path: $.id
            types: [string, "null"]
`))
	if err == nil || !strings.Contains(err.Error(), "reason") {
		t.Fatalf("error = %v", err)
	}
}

func TestExecutorRejectsInvalidResponseBodyAgainstSchema(t *testing.T) {
	workflow, err := Parse(strings.NewReader(`
name: invalid-response
profile: rec
steps:
  - name: read
    request: {method: GET, path: /resources/123}
    expect: {status: 200}
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	index := compileContractIndex(t)
	client := &fakeHTTPClient{respond: func(runner.Request) (*runner.Response, error) {
		return &runner.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       []byte(`{"id":123}`),
		}, nil
	}}

	_, err = NewExecutor("https://api.example.test", client, index, profile.CleanupNever).Run(context.Background(), workflow)
	if err == nil || !strings.Contains(err.Error(), "response contract") || !strings.Contains(err.Error(), "id") {
		t.Fatalf("error = %v", err)
	}
}

func compileContractIndex(t *testing.T) *apiflowopenapi.Index {
	t.Helper()
	index, err := apiflowopenapi.Compile([]byte(`
openapi: 3.1.0
info: {title: Contract Test, version: v1}
paths:
  /resources:
    post:
      operationId: createResource
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              required: [name]
              properties:
                name: {type: string, minLength: 1}
      responses:
        "201": {description: Created}
  /resources/{id}:
    get:
      operationId: getResource
      parameters:
        - {name: id, in: path, required: true, schema: {type: string}}
      responses:
        "200":
          description: OK
          content:
            application/json:
              schema:
                type: object
                required: [id]
                properties:
                  id: {type: string}
`))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	return index
}
