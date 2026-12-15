package cli

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunValidateProfileStaysOffline(t *testing.T) {
	profilePath := writeFile(t, "profile.yaml", `
name: local
api:
  base_url: http://127.0.0.1:1/api/v1
  openapi_url: http://127.0.0.1:1/openapi.json
auth:
  type: oauth2-client-credentials
  token_url: http://127.0.0.1:1/token
  client_id: ${APIFLOW_CLIENT_ID}
  client_secret: ${APIFLOW_CLIENT_SECRET}
cleanup:
  default: never
`)
	t.Setenv("APIFLOW_CLIENT_ID", "client-id")
	t.Setenv("APIFLOW_CLIENT_SECRET", "client-secret")

	var stdout, stderr bytes.Buffer
	code := Run([]string{"validate", "--profile", profilePath}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "profile is valid") {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestRunInspectFetchesPublicOpenAPIDocumentWithoutToken(t *testing.T) {
	var tokenRequests, specRequests int
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/token":
			tokenRequests++
			writer.Header().Set("Content-Type", "application/json")
			fmt.Fprint(writer, `{"access_token":"token-value","expires_in":3600}`)
		case "/openapi.json":
			specRequests++
			if authorization := request.Header.Get("Authorization"); authorization != "" {
				http.Error(writer, "public specification rejected bearer authentication", http.StatusUnauthorized)
				return
			}
			fmt.Fprint(writer, liveDocument)
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	profilePath := writeProfile(t, server.URL)
	var stdout, stderr bytes.Buffer
	code := Run([]string{"inspect", "--profile", profilePath}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	if tokenRequests != 0 || specRequests != 1 {
		t.Fatalf("requests = token:%d spec:%d", tokenRequests, specRequests)
	}
	for _, expected := range []string{"Third Party Test", "GET /resources/{id}", "getResource"} {
		if !strings.Contains(stdout.String(), expected) {
			t.Fatalf("stdout missing %q: %s", expected, stdout.String())
		}
	}
}

func TestRunInspectReadsLocalOpenAPIFile(t *testing.T) {
	root := t.TempDir()
	specPath := filepath.Join(root, "openapi.json")
	if err := os.WriteFile(specPath, []byte(liveDocument), 0o600); err != nil {
		t.Fatalf("WriteFile spec: %v", err)
	}
	profilePath := filepath.Join(root, "profile.yaml")
	if err := os.WriteFile(profilePath, []byte(`
name: local
api:
  base_url: http://127.0.0.1:1/api/v1
auth:
  type: oauth2-client-credentials
  token_url: http://127.0.0.1:1/token
  client_id: client-id
  client_secret: client-secret
cleanup:
  default: never
`), 0o600); err != nil {
		t.Fatalf("WriteFile profile: %v", err)
	}

	var stdout, stderr bytes.Buffer
	code := Run([]string{"inspect", "--profile", profilePath}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	for _, expected := range []string{"Third Party Test", "GET /resources/{id}", "getResource"} {
		if !strings.Contains(stdout.String(), expected) {
			t.Fatalf("stdout missing %q: %s", expected, stdout.String())
		}
	}
}

func TestRunInspectRetriesProtectedOpenAPIDocumentWithToken(t *testing.T) {
	var tokenRequests, specRequests int
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/token":
			tokenRequests++
			writer.Header().Set("Content-Type", "application/json")
			fmt.Fprint(writer, `{"access_token":"token-value","expires_in":3600}`)
		case "/openapi.json":
			specRequests++
			if request.Header.Get("Authorization") != "Bearer token-value" {
				writer.WriteHeader(http.StatusUnauthorized)
				return
			}
			fmt.Fprint(writer, liveDocument)
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	profilePath := writeProfile(t, server.URL)
	var stdout, stderr bytes.Buffer
	code := Run([]string{"inspect", "--profile", profilePath}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	if tokenRequests != 1 || specRequests != 2 {
		t.Fatalf("requests = token:%d spec:%d", tokenRequests, specRequests)
	}
}

func TestRunExecutesScenarioUsingLiveOpenAPIIndex(t *testing.T) {
	var apiRequests int
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/token":
			fmt.Fprint(writer, `{"access_token":"token-value","expires_in":3600}`)
		case "/openapi.json":
			fmt.Fprint(writer, liveDocument)
		case "/api/v1/resources/123":
			apiRequests++
			if request.Header.Get("Authorization") != "Bearer token-value" {
				t.Errorf("API Authorization = %q", request.Header.Get("Authorization"))
			}
			fmt.Fprint(writer, `{"id":"123","state":"ready"}`)
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	profilePath := writeProfile(t, server.URL)
	scenarioPath := writeFile(t, "workflow.yaml", `
name: resource-smoke
profile: local
steps:
  - name: read-resource
    operation_id: getResource
    request:
      method: GET
      path: /resources/123
    expect:
      status: 200
    capture:
      state: state
`)

	var stdout, stderr bytes.Buffer
	code := Run([]string{"run", "--profile", profilePath, "--scenario", scenarioPath}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	if apiRequests != 1 {
		t.Fatalf("API requests = %d", apiRequests)
	}
	if !strings.Contains(stdout.String(), "resource-smoke: ok") ||
		!strings.Contains(stdout.String(), "step: read-resource") ||
		!strings.Contains(stdout.String(), "captured: state=ready") {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestDisplayCaptureValueRedactsSensitiveNames(t *testing.T) {
	if value := displayCaptureValue("access_token", "secret-value"); value != "[REDACTED]" {
		t.Fatalf("value = %q, want redaction", value)
	}
	if value := displayCaptureValue("subscription_id", "SUB-123"); value != "SUB-123" {
		t.Fatalf("value = %q, want visible business identifier", value)
	}
}

func TestRunWritesJSONAndJUnitReports(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/token":
			fmt.Fprint(writer, `{"access_token":"token-value","expires_in":3600}`)
		case "/openapi.json":
			fmt.Fprint(writer, liveDocument)
		case "/api/v1/resources/123":
			writer.Header().Set("Content-Type", "application/json")
			fmt.Fprint(writer, `{"id":"123","state":"ready"}`)
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	directory := t.TempDir()
	jsonPath := filepath.Join(directory, "report.json")
	junitPath := filepath.Join(directory, "report.xml")
	profilePath := writeProfile(t, server.URL)
	scenarioPath := writeFile(t, "workflow.yaml", `
name: resource-smoke
profile: local
steps:
  - name: read-resource
    operation_id: getResource
    request: {method: GET, path: /resources/123}
    expect: {status: 200}
`)

	var stdout, stderr bytes.Buffer
	code := Run([]string{"run", "--profile", profilePath, "--scenario", scenarioPath, "--json-report", jsonPath, "--junit-report", junitPath}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	jsonReport, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatalf("ReadFile JSON: %v", err)
	}
	junitReport, err := os.ReadFile(junitPath)
	if err != nil {
		t.Fatalf("ReadFile JUnit: %v", err)
	}
	if !bytes.Contains(jsonReport, []byte(`"scenario": "resource-smoke"`)) {
		t.Fatalf("JSON = %s", jsonReport)
	}
	if !bytes.Contains(junitReport, []byte(`name="resource-smoke"`)) {
		t.Fatalf("JUnit = %s", junitReport)
	}
}

func TestRunSyncWritesFixturesAndCheckDetectsStaleFile(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/token":
			fmt.Fprint(writer, `{"access_token":"token-value","expires_in":3600}`)
		case "/openapi.json":
			fmt.Fprint(writer, fixtureDocument)
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	profilePath := writeProfile(t, server.URL)
	outputPath := filepath.Join(t.TempDir(), "generated", "fixtures.yaml")
	var stdout, stderr bytes.Buffer
	code := Run([]string{"sync", "--profile", profilePath, "--output", outputPath}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("sync exit = %d, stderr = %s", code, stderr.String())
	}
	generated, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if !bytes.Contains(generated, []byte("operationId: createResource")) || !bytes.Contains(generated, []byte("maximum:")) {
		t.Fatalf("generated fixture = %s", generated)
	}

	stdout.Reset()
	stderr.Reset()
	code = Run([]string{"sync", "--check", "--profile", profilePath, "--output", outputPath}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("sync check exit = %d, stderr = %s", code, stderr.String())
	}
	if err := os.WriteFile(outputPath, append(generated, []byte("# stale\n")...), 0o600); err != nil {
		t.Fatalf("WriteFile stale: %v", err)
	}
	staleBytes, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatalf("ReadFile stale: %v", err)
	}

	stdout.Reset()
	stderr.Reset()
	code = Run([]string{"sync", "--check", "--profile", profilePath, "--output", outputPath}, &stdout, &stderr)
	if code == 0 || !strings.Contains(stderr.String(), "out of date") {
		t.Fatalf("stale check exit = %d, stderr = %q", code, stderr.String())
	}
	afterCheck, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatalf("ReadFile after check: %v", err)
	}
	if !bytes.Equal(afterCheck, staleBytes) {
		t.Fatal("--check modified the managed fixture file")
	}
}

func TestRunProjectCheckValidatesProfilesAndScenariosOffline(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	writeConsumerProject(t, root)

	var stdout, stderr bytes.Buffer
	code := Run([]string{"check"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	for _, expected := range []string{"orders-rec", "orders-local", "001-workflow.scenario.yaml"} {
		if !strings.Contains(stdout.String(), expected) {
			t.Fatalf("stdout missing %q: %s", expected, stdout.String())
		}
	}
}

func TestRunProjectCheckCompilesConventionalLocalOpenAPI(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	writeRootFile(t, root, "apiflow/orders/rec.profile.yaml", `
name: orders-rec
api:
  base_url: http://127.0.0.1:1/api/v1
auth:
  type: oauth2-client-credentials
  token_url: http://127.0.0.1:1/token
  client_id: id
  client_secret: secret
cleanup:
  default: never
`)
	writeRootFile(t, root, "apiflow/orders/openapi.json", liveDocument)
	writeRootFile(t, root, "apiflow/orders/001-workflow.scenario.yaml", `
name: workflow
profile: orders-rec
steps:
  - name: read
    request: {method: GET, path: /resources/123}
    expect: {status: 200}
`)
	writeRootFile(t, root, "apiflow.yaml", `
version: 1
projects:
  orders:
    profiles: apiflow/orders/{env}.profile.yaml
    scenarios: apiflow/orders/*.scenario.yaml
`)

	var stdout, stderr bytes.Buffer
	code := Run([]string{"check"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "OpenAPI valid: openapi.json") {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestRunProjectCheckRejectsMissingConventionalOpenAPI(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	writeRootFile(t, root, "apiflow/orders/rec.profile.yaml", `
name: orders-rec
api:
  base_url: http://127.0.0.1:1/api/v1
auth:
  type: oauth2-client-credentials
  token_url: http://127.0.0.1:1/token
  client_id: id
  client_secret: secret
cleanup:
  default: never
`)
	writeRootFile(t, root, "apiflow/orders/001-workflow.scenario.yaml", `
name: workflow
profile: orders-rec
steps:
  - name: read
    request: {method: GET, path: /resources/123}
    expect: {status: 200}
`)
	writeRootFile(t, root, "apiflow.yaml", `
version: 1
projects:
  orders:
    profiles: apiflow/orders/{env}.profile.yaml
    scenarios: apiflow/orders/*.scenario.yaml
`)

	var stdout, stderr bytes.Buffer
	code := Run([]string{"check"}, &stdout, &stderr)
	if code == 0 || !strings.Contains(stderr.String(), "inspect OpenAPI file") {
		t.Fatalf("exit = %d, stderr = %q", code, stderr.String())
	}
}

func TestFilterScenarioFilesAcceptsNumberedWorkflowName(t *testing.T) {
	paths := []string{
		filepath.Join("apiflow", "orders", "001-subscriptionLifecycle.scenario.yaml"),
		filepath.Join("apiflow", "orders", "002-refund.scenario.yaml"),
	}

	for _, filter := range []string{
		"001-subscriptionLifecycle",
		"001-subscriptionLifecycle.scenario",
		"001-subscriptionLifecycle.scenario.yaml",
	} {
		matches := filterScenarioFiles(paths, filter)
		if len(matches) != 1 || matches[0] != paths[0] {
			t.Fatalf("filter %q matched %#v", filter, matches)
		}
	}
}

func TestRunProjectTestDiscoversScenarioAndAutomaticReports(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/token":
			fmt.Fprint(writer, `{"access_token":"token-value","expires_in":3600}`)
		case "/openapi.json":
			fmt.Fprint(writer, liveDocument)
		case "/api/v1/resources/123":
			writer.Header().Set("Content-Type", "application/json")
			fmt.Fprint(writer, `{"id":"123","state":"ready"}`)
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	root := t.TempDir()
	t.Chdir(root)
	writeConsumerProject(t, root)
	profilePath := filepath.Join(root, "apiflow", "profiles", "orders-rec.yaml")
	writeTestProfile(t, profilePath, server.URL)

	var stdout, stderr bytes.Buffer
	code := Run([]string{"test", "orders", "--env", "rec"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	for _, name := range []string{"001-workflow.json", "001-workflow.junit.xml"} {
		path := filepath.Join(root, "artifacts", "orders", "rec", name)
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("report %s: %v", path, err)
		}
	}
	if !strings.Contains(stdout.String(), "resource-smoke: ok") {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if _, err := os.Stat(filepath.Join(root, "artifacts", "orders", "rec", "002-localWorkflow.json")); !os.IsNotExist(err) {
		t.Fatalf("scenario from another environment was executed: %v", err)
	}
}

func TestRunProjectSyncUsesAutomaticOutputAndCheck(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/token":
			fmt.Fprint(writer, `{"access_token":"token-value","expires_in":3600}`)
		case "/openapi.json":
			fmt.Fprint(writer, fixtureDocument)
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	root := t.TempDir()
	t.Chdir(root)
	writeConsumerProject(t, root)
	profilePath := filepath.Join(root, "apiflow", "profiles", "orders-rec.yaml")
	writeTestProfile(t, profilePath, server.URL)

	var stdout, stderr bytes.Buffer
	if code := Run([]string{"sync", "orders", "--env", "rec"}, &stdout, &stderr); code != 0 {
		t.Fatalf("sync exit = %d, stderr = %s", code, stderr.String())
	}
	fixturePath := filepath.Join(root, "generated", "orders-rec.yaml")
	if _, err := os.Stat(fixturePath); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := Run([]string{"sync", "orders", "--env", "rec", "--check"}, &stdout, &stderr); code != 0 {
		t.Fatalf("check exit = %d, stderr = %s", code, stderr.String())
	}
}

func TestRunDoesNotExposeClientSecretOnFailure(t *testing.T) {
	profilePath := writeFile(t, "profile.yaml", `
name: invalid
api:
  base_url: not-a-url
  openapi_url: https://api.example.test/openapi.json
auth:
  type: oauth2-client-credentials
  token_url: https://auth.example.test/token
  client_id: client
  client_secret: ${APIFLOW_CLIENT_SECRET}
cleanup:
  default: never
`)
	t.Setenv("APIFLOW_CLIENT_SECRET", "do-not-print")

	var stdout, stderr bytes.Buffer
	code := Run([]string{"validate", "--profile", profilePath}, &stdout, &stderr)
	if code == 0 {
		t.Fatal("validate succeeded")
	}
	if strings.Contains(stderr.String(), "do-not-print") || strings.Contains(stdout.String(), "do-not-print") {
		t.Fatalf("secret leaked: stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
}

func writeConsumerProject(t *testing.T, root string) {
	t.Helper()
	writeRootFile(t, root, "apiflow.yaml", `
version: 1
artifacts: artifacts
projects:
  orders:
    profiles: apiflow/profiles/orders-{env}.yaml
    scenarios: apiflow/scenarios/orders
    fixtures: generated/orders-{env}.yaml
`)
	writeRootFile(t, root, "apiflow/profiles/orders-rec.yaml", `
name: orders-rec
api: {base_url: http://127.0.0.1:1/api/v1, openapi_url: http://127.0.0.1:1/openapi.json}
auth:
  type: oauth2-client-credentials
  token_url: http://127.0.0.1:1/token
  client_id: ${ORDERS_CLIENT_ID}
  client_secret: ${ORDERS_CLIENT_SECRET}
cleanup: {default: never}
`)
	writeRootFile(t, root, "apiflow/profiles/orders-local.yaml", `
name: orders-local
api: {base_url: http://127.0.0.1:1/api/v1, openapi_url: http://127.0.0.1:1/openapi.json}
auth:
  type: oauth2-client-credentials
  token_url: http://127.0.0.1:1/token
  client_id: ${ORDERS_CLIENT_ID}
  client_secret: ${ORDERS_CLIENT_SECRET}
cleanup: {default: never}
`)
	writeRootFile(t, root, "apiflow/scenarios/orders/001-workflow.scenario.yaml", `
name: resource-smoke
profile: orders-rec
steps:
  - name: read-resource
    operation_id: getResource
    request: {method: GET, path: /resources/123}
    expect: {status: 200}
`)
	writeRootFile(t, root, "apiflow/scenarios/orders/002-localWorkflow.scenario.yaml", `
name: local-resource-smoke
profile: orders-local
steps:
  - name: read-resource
    operation_id: getResource
    request: {method: GET, path: /resources/123}
    expect: {status: 200}
`)
}

func writeTestProfile(t *testing.T, path, serverURL string) {
	t.Helper()
	content := fmt.Sprintf(`
name: orders-rec
api: {base_url: %s/api/v1, openapi_url: %s/openapi.json}
auth:
  type: oauth2-client-credentials
  token_url: %s/token
  client_id: client
  client_secret: secret
http: {request_timeout: 5s}
cleanup: {default: never}
`, serverURL, serverURL, serverURL)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile profile: %v", err)
	}
}

func writeRootFile(t *testing.T, root, relativePath, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(relativePath))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
}

func writeProfile(t *testing.T, serverURL string) string {
	t.Helper()
	return writeFile(t, "profile.yaml", fmt.Sprintf(`
name: local
api:
  base_url: %s/api/v1
  openapi_url: %s/openapi.json
auth:
  type: oauth2-client-credentials
  token_url: %s/token
  client_id: client
  client_secret: secret
http:
  request_timeout: 5s
cleanup:
  default: never
`, serverURL, serverURL, serverURL))
}

func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	return path
}

const liveDocument = `
openapi: 3.1.0
info: {title: Third Party Test, version: v1.0}
paths:
  /resources/{id}:
    get:
      operationId: getResource
      responses:
        "200": {description: OK}
`

const fixtureDocument = `
openapi: 3.1.0
info: {title: Fixture API, version: v1.0}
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
                name: {type: string, minLength: 2, maxLength: 5}
      responses:
        "201": {description: Created}
`
