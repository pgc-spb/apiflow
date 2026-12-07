package openapi

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
)

const sampleDocument = `
openapi: 3.1.0
info:
  title: Third Party Core API
  version: v1.0
paths:
  /api/communities:
    get:
      operationId: getCommunities
      responses:
        "200":
          description: OK
        "503":
          description: Unavailable
  /api/v2/subscription-requests/{subscriptionId}/validate:
    post:
      operationId: validateIndividualSubscriptionRequest
      responses:
        "204":
          description: Validation dispatched
        "400":
          description: Invalid request
components: {}
`

func TestCompileBuildsOperationIndex(t *testing.T) {
	index, err := Compile([]byte(sampleDocument))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if index.Title != "Third Party Core API" || index.OpenAPIVersion != "3.1.0" {
		t.Fatalf("metadata = %#v", index)
	}
	if len(index.Operations) != 2 {
		t.Fatalf("operations = %d, want 2", len(index.Operations))
	}

	operation, ok := index.ByID("validateIndividualSubscriptionRequest")
	if !ok {
		t.Fatal("operation not found by ID")
	}
	if operation.Method != "POST" || operation.Path != "/api/v2/subscription-requests/{subscriptionId}/validate" {
		t.Fatalf("operation = %#v", operation)
	}
	if strings.Join(operation.ResponseCodes, ",") != "204,400" {
		t.Fatalf("response codes = %#v", operation.ResponseCodes)
	}
}

func TestIndexMatchResolvesPathParameters(t *testing.T) {
	index, err := Compile([]byte(sampleDocument))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	operation, ok := index.Match("post", "/api/v2/subscription-requests/sub-123/validate")
	if !ok {
		t.Fatal("operation did not match concrete path")
	}
	if operation.ID != "validateIndividualSubscriptionRequest" {
		t.Fatalf("operation = %#v", operation)
	}
	if _, ok := index.Match("get", "/api/v2/subscription-requests/sub-123/validate"); ok {
		t.Fatal("matched wrong method")
	}
}

func TestCompileRejectsDuplicateOperationIDs(t *testing.T) {
	document := strings.Replace(sampleDocument, "getCommunities", "duplicate", 1)
	document = strings.Replace(document, "validateIndividualSubscriptionRequest", "duplicate", 1)

	_, err := Compile([]byte(document))
	if err == nil {
		t.Fatal("Compile succeeded, want error")
	}
	if !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("error = %v", err)
	}
}

func TestCompileRejectsMalformedDocument(t *testing.T) {
	_, err := Compile([]byte("openapi: ["))
	if err == nil {
		t.Fatal("Compile succeeded, want error")
	}
}

func TestCompileNormalizesSwagger2ForOperationAndSchemaValidation(t *testing.T) {
	index, err := Compile([]byte(`
swagger: "2.0"
info:
  title: Legacy API
  version: v1
basePath: /api
paths:
  /widgets:
    post:
      operationId: createWidget
      consumes: [application/json]
      parameters:
        - name: widget
          in: body
          required: true
          schema:
            $ref: "#/definitions/Widget"
      responses:
        "201":
          description: Created
          schema:
            $ref: "#/definitions/Widget"
definitions:
  Widget:
    type: object
    required: [name]
    properties:
      name:
        type: string
        minLength: 1
`))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if index.SourceVersion != "2.0" {
		t.Fatalf("source version = %q", index.SourceVersion)
	}
	operation, ok := index.ByID("createWidget")
	if !ok || operation.Path != "/widgets" {
		t.Fatalf("operation = %#v", operation)
	}

	request, err := http.NewRequest(http.MethodPost, "https://api.example.test/api/widgets", bytes.NewBufferString(`{"name":""}`))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	if err := index.ValidateRequest(request); err == nil || !strings.Contains(err.Error(), "name") {
		t.Fatalf("validation error = %v", err)
	}
}
