package openapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	schemaValidation "github.com/pb33f/libopenapi-validator/schema_validation"
)

func TestGenerateRequestFixturesIsConstraintDrivenAndDeterministic(t *testing.T) {
	index, err := Compile([]byte(`
openapi: 3.1.0
info: {title: Fixture Test, version: v1}
paths:
  /subscriptions:
    post:
      operationId: createSubscription
      requestBody:
        required: true
        content:
          application/json:
            schema:
              $ref: "#/components/schemas/SubscriptionRequest"
components:
  schemas:
    SubscriptionRequest:
      type: object
      required: [product, amount, note, labels]
      properties:
        product:
          type: object
          required: [code]
          properties:
            code:
              type: string
              pattern: '^\d{3}$'
        amount:
          type: integer
          minimum: 10
          maximum: 20
        note:
          type: string
          minLength: 2
          maxLength: 4
        labels:
          type: array
          minItems: 2
          maxItems: 3
          items:
            type: string
            enum: [basic, premium]
        optional:
          type: string
          maxLength: 8
`))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	fixtures, err := index.GenerateRequestFixtures()
	if err != nil {
		t.Fatalf("GenerateRequestFixtures: %v", err)
	}
	first, err := RenderRequestFixtures(fixtures)
	if err != nil {
		t.Fatalf("RenderRequestFixtures: %v", err)
	}
	secondFixtures, err := index.GenerateRequestFixtures()
	if err != nil {
		t.Fatalf("second GenerateRequestFixtures: %v", err)
	}
	second, err := RenderRequestFixtures(secondFixtures)
	if err != nil {
		t.Fatalf("second RenderRequestFixtures: %v", err)
	}
	if string(first) != string(second) {
		t.Fatal("fixture output is not deterministic")
	}

	for _, expected := range []string{
		"version: 2",
		"operationId: createSubscription",
		"mediaType: application/json",
		"code: \"000\"",
		"amount: 10",
		"note: aa",
		"labels:",
		"- basic",
		"- basic",
		"amount: 20",
		"note: aaaa",
		"- basic",
	} {
		if !strings.Contains(string(first), expected) {
			t.Fatalf("fixture output missing %q:\n%s", expected, first)
		}
	}
	if strings.Contains(string(first), "optional:") {
		t.Fatalf("optional property was generated in valid fixture:\n%s", first)
	}
	for name, body := range map[string]any{
		"valid":   fixtures.Operations[0].Requests[0].Valid,
		"minimum": fixtures.Operations[0].Requests[0].Boundary.Minimum,
		"maximum": fixtures.Operations[0].Requests[0].Boundary.Maximum,
	} {
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("Marshal %s: %v", name, err)
		}
		request, err := http.NewRequest(http.MethodPost, "https://apiflow.invalid/subscriptions", bytes.NewReader(payload))
		if err != nil {
			t.Fatalf("NewRequest %s: %v", name, err)
		}
		request.Header.Set("Content-Type", "application/json")
		if err := index.ValidateRequest(request); err != nil {
			t.Fatalf("%s fixture is not schema-valid: %v", name, err)
		}
	}
}

func TestGenerateRequestFixturesRejectsSchemaInvalidExample(t *testing.T) {
	index, err := Compile([]byte(`
openapi: 3.1.0
info: {title: Invalid Example, version: v1}
paths:
  /values:
    post:
      operationId: createValue
      requestBody:
        content:
          application/json:
            schema:
              type: object
              required: [name]
              properties:
                name:
                  type: string
                  minLength: 3
              example:
                name: no
      responses: {"201": {description: Created}}
`))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	_, err = index.GenerateRequestFixtures()
	if err == nil || !strings.Contains(err.Error(), "schema-invalid") {
		t.Fatalf("error = %v, want schema-invalid generated value", err)
	}
}

func TestGenerateRequestFixturesRespectExclusiveIntegerBounds(t *testing.T) {
	index, err := Compile([]byte(`
openapi: 3.1.0
info: {title: Exclusive, version: v1}
paths:
  /values:
    post:
      operationId: createValue
      requestBody:
        content:
          application/json:
            schema:
              type: object
              required: [value]
              properties:
                value:
                  type: integer
                  exclusiveMinimum: 10
                  exclusiveMaximum: 20
      responses: {"201": {description: Created}}
`))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	fixtures, err := index.GenerateRequestFixtures()
	if err != nil {
		t.Fatalf("GenerateRequestFixtures: %v", err)
	}
	request := fixtures.Operations[0].Requests[0]
	minimum := request.Boundary.Minimum.(map[string]any)["value"]
	maximum := request.Boundary.Maximum.(map[string]any)["value"]
	if minimum != int64(11) || maximum != int64(19) {
		t.Fatalf("exclusive boundaries = %#v, %#v", minimum, maximum)
	}
}

func TestGenerateRequestFixturesIncludesInheritedAndOverriddenParameters(t *testing.T) {
	index, err := Compile([]byte(`
openapi: 3.1.0
info: {title: Parameters, version: v1}
paths:
  /subscriptions/{subscriptionId}:
    parameters:
      - name: subscriptionId
        in: path
        required: true
        schema: {type: string, pattern: '^SUB-\d{3}$'}
      - name: locale
        in: query
        required: true
        schema: {type: string, enum: [fr, en]}
    get:
      operationId: getSubscription
      parameters:
        - name: locale
          in: query
          required: true
          schema: {type: string, enum: [de]}
        - name: X-Request-Version
          in: header
          required: true
          schema: {type: integer, minimum: 2, maximum: 4}
      responses: {"200": {description: OK}}
`))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	fixtures, err := index.GenerateRequestFixtures()
	if err != nil {
		t.Fatalf("GenerateRequestFixtures: %v", err)
	}
	if len(fixtures.Operations) != 1 {
		t.Fatalf("operations = %#v", fixtures.Operations)
	}
	parameters := fixtures.Operations[0].Parameters
	if len(parameters) != 3 {
		t.Fatalf("parameters = %#v", parameters)
	}
	got := make(map[string]FixtureParameter)
	for _, parameter := range parameters {
		got[parameter.In+":"+parameter.Name] = parameter
	}
	if got["path:subscriptionId"].Valid != "SUB-000" {
		t.Fatalf("path parameter = %#v", got["path:subscriptionId"])
	}
	if got["query:locale"].Valid != "de" {
		t.Fatalf("overridden query parameter = %#v", got["query:locale"])
	}
	if got["header:X-Request-Version"].Boundary.Minimum != int64(2) || got["header:X-Request-Version"].Boundary.Maximum != int64(4) {
		t.Fatalf("header parameter = %#v", got["header:X-Request-Version"])
	}

	output, err := RenderRequestFixtures(fixtures)
	if err != nil {
		t.Fatalf("RenderRequestFixtures: %v", err)
	}
	for _, expected := range []string{"in: path", "in: query", "in: header", "name: locale", "valid: de"} {
		if !strings.Contains(string(output), expected) {
			t.Fatalf("fixture output missing %q:\n%s", expected, output)
		}
	}

	request, err := http.NewRequest(http.MethodGet, "https://apiflow.invalid/subscriptions/SUB-000?locale=de", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	request.Header.Set("X-Request-Version", "2")
	if err := index.ValidateRequest(request); err != nil {
		t.Fatalf("generated parameter request is not OpenAPI-valid: %v", err)
	}
	invalidOverride, err := http.NewRequest(http.MethodGet, "https://apiflow.invalid/subscriptions/SUB-000?locale=fr", nil)
	if err != nil {
		t.Fatalf("NewRequest invalid override: %v", err)
	}
	invalidOverride.Header.Set("X-Request-Version", "2")
	if err := index.ValidateRequest(invalidOverride); err == nil {
		t.Fatal("inherited parameter value bypassed the operation override")
	}
}

func TestGenerateRequestFixturesSkipsOperationsWithoutRequestInputs(t *testing.T) {
	index, err := Compile([]byte(`
openapi: 3.1.0
info: {title: Read Only, version: v1}
paths:
  /health:
    get:
      operationId: getHealth
      responses: {"200": {description: OK}}
`))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	fixtures, err := index.GenerateRequestFixtures()
	if err != nil {
		t.Fatalf("GenerateRequestFixtures: %v", err)
	}
	if len(fixtures.Operations) != 0 {
		t.Fatalf("operations = %#v", fixtures.Operations)
	}
}

func TestGenerateInvalidBodyFixturesAreBoundaryNegativeAndSchemaInvalid(t *testing.T) {
	index, err := Compile([]byte(`
openapi: 3.1.0
info: {title: Invalid Fixtures, version: v1}
paths:
  /items:
    post:
      operationId: createItem
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              required: [name, amount, category, tags, nested]
              properties:
                name: {type: string, minLength: 2, maxLength: 4}
                amount: {type: integer, minimum: 10, maximum: 20}
                category: {type: string, enum: [basic, premium]}
                tags:
                  type: array
                  minItems: 1
                  maxItems: 4
                  items: {type: string, minLength: 1}
                nested:
                  type: object
                  required: [code]
                  properties:
                    code: {type: string, pattern: '^\d{3}$'}
      responses: {"201": {description: Created}}
`))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	fixtures, err := index.GenerateRequestFixtures()
	if err != nil {
		t.Fatalf("GenerateRequestFixtures: %v", err)
	}
	invalid := fixtures.Operations[0].Requests[0].Invalid
	for _, kind := range []string{"missing-required", "below-minimum", "above-maximum", "too-short", "too-long", "too-few-items", "too-many-items", "enum", "pattern"} {
		if !hasInvalidKind(invalid, kind) {
			t.Fatalf("invalid cases missing %q: %#v", kind, invalid)
		}
	}

	validator := schemaValidation.NewSchemaValidator()
	defer validator.Release()
	operation := index.requestSchemas[index.byID["createItem"]][0]
	schema := operation.Schema.Schema()
	for _, invalidCase := range invalid {
		valid, _ := validator.ValidateSchemaObject(schema, invalidCase.Value)
		if valid {
			t.Fatalf("case %q at %s unexpectedly validates: %#v", invalidCase.Kind, invalidCase.Path, invalidCase.Value)
		}
	}
}

func hasInvalidKind(cases []FixtureInvalid, kind string) bool {
	for _, fixtureCase := range cases {
		if fixtureCase.Kind == kind {
			return true
		}
	}
	return false
}

func TestCompileRejectsRecursiveRequiredSchema(t *testing.T) {
	_, err := Compile([]byte(`
openapi: 3.1.0
info: {title: Recursive, version: v1}
paths:
  /nodes:
    post:
      operationId: createNode
      requestBody:
        content:
          application/json:
            schema: {$ref: "#/components/schemas/Node"}
      responses: {"201": {description: Created}}
components:
  schemas:
    Node:
      type: object
      required: [child]
      properties:
        child: {$ref: "#/components/schemas/Node"}
`))
	if err == nil || !strings.Contains(err.Error(), "circular reference") {
		t.Fatalf("error = %v, want circular schema failure", err)
	}
}
