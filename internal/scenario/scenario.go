package scenario

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"

	apiflowopenapi "github.com/pgc-spb/apiflow/internal/openapi"
	"github.com/pgc-spb/apiflow/internal/profile"
	"github.com/pgc-spb/apiflow/internal/runner"
	"gopkg.in/yaml.v3"
)

var captureReference = regexp.MustCompile(`\$\{captures\.([A-Za-z_][A-Za-z0-9_]*)\}`)
var environmentReference = regexp.MustCompile(`\$\{env\.([A-Za-z_][A-Za-z0-9_]*)\}`)
var captureNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Scenario is a human-owned ordered API workflow.
type Scenario struct {
	Name            string   `yaml:"name"`
	Profile         string   `yaml:"profile"`
	Tags            []string `yaml:"tags,omitempty"`
	RequiresCleanup bool     `yaml:"requires_cleanup,omitempty"`
	Steps           []Step   `yaml:"steps"`
	Cleanup         []Step   `yaml:"cleanup,omitempty"`
}

// Step describes one HTTP operation and its assertions.
type Step struct {
	Name            string            `yaml:"name"`
	Request         Request           `yaml:"request"`
	Expect          Expect            `yaml:"expect"`
	Capture         map[string]string `yaml:"capture,omitempty"`
	CaptureOptional map[string]string `yaml:"capture_optional,omitempty"`
	WhenCapture     string            `yaml:"when_capture,omitempty"`
	Operation       string            `yaml:"operation_id,omitempty"`
	Contract        *Contract         `yaml:"contract,omitempty"`
}

// Contract contains explicit, scenario-local corrections to the external contract.
type Contract struct {
	Request  RequestContract  `yaml:"request,omitempty"`
	Response ResponseContract `yaml:"response"`
}

// RequestContract describes permitted request schema overrides.
type RequestContract struct {
	Overrides []ResponseTypeOverride `yaml:"overrides"`
}

// ResponseContract describes permitted response schema overrides.
type ResponseContract struct {
	Overrides    []ResponseTypeOverride `yaml:"overrides"`
	StatusCodes  []int                  `yaml:"status_codes,omitempty"`
	StatusReason string                 `yaml:"status_reason,omitempty"`
}

// ResponseTypeOverride permits declared runtime types at one exact JSON path.
type ResponseTypeOverride struct {
	Path   string   `yaml:"path"`
	Types  []string `yaml:"types"`
	Reason string   `yaml:"reason"`
}

// Request is the human-authored portion of an HTTP request.
type Request struct {
	Method  string            `yaml:"method"`
	Path    string            `yaml:"path"`
	Headers map[string]string `yaml:"headers,omitempty"`
	Body    string            `yaml:"body,omitempty"`
}

// Expect contains explicit business assertions.
type Expect struct {
	Status       int         `yaml:"status"`
	BodyContains string      `yaml:"body_contains,omitempty"`
	Body         *BodyExpect `yaml:"body,omitempty"`
}

// BodyExpect describes assertions against a JSON response body.
type BodyExpect struct {
	JSONPath map[string]JSONPathAssertion `yaml:"jsonpath,omitempty"`
}

// JSONPathAssertion describes one or more assertions for a JSON path.
type JSONPathAssertion struct {
	Equals   any    `yaml:"equals,omitempty"`
	Contains string `yaml:"contains,omitempty"`
	Matches  string `yaml:"matches,omitempty"`
	Exists   *bool  `yaml:"exists,omitempty"`
	IsNull   *bool  `yaml:"is_null,omitempty"`
}

// Report contains captured values and executed step names.
type Report struct {
	Captures          map[string]string
	Executed          []string
	CleanupExecuted   []string
	ContractOverrides []string
}

// HTTPClient executes the low-level HTTP operation.
type HTTPClient interface {
	Do(context.Context, runner.Request) (*runner.Response, error)
}

// Executor runs scenarios with OpenAPI and cleanup policies.
type Executor struct {
	baseURL       string
	httpClient    HTTPClient
	openAPI       *apiflowopenapi.Index
	cleanupPolicy profile.CleanupPolicy
}

// Parse strictly decodes and validates a scenario.
func Parse(reader io.Reader) (Scenario, error) {
	var scenario Scenario
	decoder := yaml.NewDecoder(reader)
	decoder.KnownFields(true)
	if err := decoder.Decode(&scenario); err != nil {
		return Scenario{}, fmt.Errorf("decode scenario: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return Scenario{}, errors.New("decode scenario: multiple YAML documents are not supported")
		}
		return Scenario{}, fmt.Errorf("decode scenario: %w", err)
	}
	if err := scenario.validate(); err != nil {
		return Scenario{}, err
	}
	return scenario, nil
}

// NewExecutor creates a scenario executor.
func NewExecutor(baseURL string, httpClient HTTPClient, openAPI *apiflowopenapi.Index, cleanupPolicy profile.CleanupPolicy) *Executor {
	return &Executor{
		baseURL:       strings.TrimRight(baseURL, "/"),
		httpClient:    httpClient,
		openAPI:       openAPI,
		cleanupPolicy: cleanupPolicy,
	}
}

// Run executes a scenario and the applicable cleanup steps.
func (executor *Executor) Run(ctx context.Context, scenario Scenario) (Report, error) {
	report := Report{Captures: make(map[string]string)}
	if scenario.RequiresCleanup && len(scenario.Cleanup) == 0 {
		return report, errors.New("scenario requires cleanup but declares no cleanup steps")
	}
	if scenario.RequiresCleanup && executor.cleanupPolicy == profile.CleanupNever {
		return report, errors.New("scenario requires cleanup but profile policy is never")
	}
	if executor.httpClient == nil {
		return report, errors.New("scenario HTTP client is not configured")
	}
	if executor.openAPI == nil {
		return report, errors.New("scenario OpenAPI index is not configured")
	}

	var runErr error
	for _, step := range scenario.Steps {
		stepReport, appliedOverrides, err := executor.executeStep(ctx, step, report.Captures)
		report.Executed = append(report.Executed, stepReport)
		report.ContractOverrides = append(report.ContractOverrides, appliedOverrides...)
		if err != nil {
			runErr = err
			break
		}
	}

	shouldCleanup := executor.cleanupPolicy == profile.CleanupAlways ||
		(executor.cleanupPolicy == profile.CleanupOnSuccess && runErr == nil)
	if shouldCleanup {
		for position := len(scenario.Cleanup) - 1; position >= 0; position-- {
			step := scenario.Cleanup[position]
			if step.WhenCapture != "" {
				if _, captured := report.Captures[step.WhenCapture]; !captured {
					continue
				}
			}
			if missingCaptureReference(step.Request.Path, report.Captures) ||
				missingCaptureReference(step.Request.Body, report.Captures) ||
				missingCaptureReferenceInHeaders(step.Request.Headers, report.Captures) {
				continue
			}
			stepReport, appliedOverrides, err := executor.executeStep(ctx, step, report.Captures)
			report.CleanupExecuted = append(report.CleanupExecuted, stepReport)
			report.ContractOverrides = append(report.ContractOverrides, appliedOverrides...)
			if err != nil {
				cleanupErr := fmt.Errorf("cleanup step %q: %w", step.Name, err)
				if runErr == nil {
					runErr = cleanupErr
				} else {
					runErr = errors.Join(runErr, cleanupErr)
				}
				continue
			}
		}
	}

	return report, runErr
}

func (scenario Scenario) validate() error {
	if strings.TrimSpace(scenario.Name) == "" {
		return errors.New("scenario.name is required")
	}
	if strings.TrimSpace(scenario.Profile) == "" {
		return errors.New("scenario.profile is required")
	}
	if len(scenario.Steps) == 0 {
		return errors.New("scenario.steps must contain at least one step")
	}
	for index, step := range scenario.Steps {
		if err := step.validate(); err != nil {
			return fmt.Errorf("scenario.steps[%d]: %w", index, err)
		}
	}
	for index, step := range scenario.Cleanup {
		if err := step.validate(); err != nil {
			return fmt.Errorf("scenario.cleanup[%d]: %w", index, err)
		}
	}
	return nil
}

func (step Step) validate() error {
	if strings.TrimSpace(step.Name) == "" {
		return errors.New("name is required")
	}
	if strings.TrimSpace(step.Request.Method) == "" {
		return errors.New("request.method is required")
	}
	if strings.TrimSpace(step.Request.Path) == "" || !strings.HasPrefix(step.Request.Path, "/") {
		return errors.New("request.path must be an absolute operation path")
	}
	if step.Expect.Status < 100 || step.Expect.Status > 599 {
		return errors.New("expect.status must be an HTTP status code")
	}
	if strings.TrimSpace(step.WhenCapture) != "" &&
		!captureNamePattern.MatchString(step.WhenCapture) {
		return errors.New("when_capture must be a capture name")
	}
	for name, jsonPath := range step.CaptureOptional {
		if !captureNamePattern.MatchString(name) {
			return fmt.Errorf("capture_optional contains invalid capture name %q", name)
		}
		if strings.TrimSpace(jsonPath) == "" {
			return fmt.Errorf("capture_optional %q JSON path is required", name)
		}
	}
	if step.Expect.Body != nil {
		for jsonPath, assertion := range step.Expect.Body.JSONPath {
			if !strings.HasPrefix(jsonPath, "$.") {
				return fmt.Errorf("expect.body.jsonpath path %q must start with $.", jsonPath)
			}
			if assertion.Matches != "" {
				if _, err := regexp.Compile(assertion.Matches); err != nil {
					return fmt.Errorf("expect.body.jsonpath[%q] has invalid matches pattern: %w", jsonPath, err)
				}
			}
			if assertion.Equals == nil &&
				assertion.Contains == "" &&
				assertion.Matches == "" &&
				assertion.Exists == nil &&
				assertion.IsNull == nil {
				return fmt.Errorf("expect.body.jsonpath[%q] must declare an assertion", jsonPath)
			}
		}
	}
	if step.Contract != nil {
		seenRequestPaths := make(map[string]bool, len(step.Contract.Request.Overrides))
		for index, override := range step.Contract.Request.Overrides {
			if override.Path != "$" && !strings.HasPrefix(override.Path, "$.") {
				return fmt.Errorf("contract.request.overrides[%d].path must be $ or start with $.", index)
			}
			if seenRequestPaths[override.Path] {
				return fmt.Errorf("contract.request.overrides contains duplicate path %q", override.Path)
			}
			seenRequestPaths[override.Path] = true
			if len(override.Types) == 0 {
				return fmt.Errorf("contract.request.overrides[%d].types must not be empty", index)
			}
			for _, typeName := range override.Types {
				if !allowedOverrideType(typeName) {
					return fmt.Errorf("contract.request.overrides[%d] uses unsupported type %q", index, typeName)
				}
			}
			if strings.TrimSpace(override.Reason) == "" {
				return fmt.Errorf("contract.request.overrides[%d].reason is required", index)
			}
		}
		if len(step.Contract.Response.StatusCodes) > 0 && strings.TrimSpace(step.Contract.Response.StatusReason) == "" {
			return errors.New("contract.response.status_reason is required when status_codes is declared")
		}
		seenStatusCodes := make(map[int]bool, len(step.Contract.Response.StatusCodes))
		for _, statusCode := range step.Contract.Response.StatusCodes {
			if statusCode < 100 || statusCode > 599 {
				return fmt.Errorf("contract.response.status_codes contains invalid HTTP status %d", statusCode)
			}
			if seenStatusCodes[statusCode] {
				return fmt.Errorf("contract.response.status_codes contains duplicate status %d", statusCode)
			}
			seenStatusCodes[statusCode] = true
		}
		seenPaths := make(map[string]bool, len(step.Contract.Response.Overrides))
		for index, override := range step.Contract.Response.Overrides {
			if override.Path != "$" && !strings.HasPrefix(override.Path, "$.") {
				return fmt.Errorf("contract.response.overrides[%d].path must be $ or start with $.", index)
			}
			if seenPaths[override.Path] {
				return fmt.Errorf("contract.response.overrides contains duplicate path %q", override.Path)
			}
			seenPaths[override.Path] = true
			if len(override.Types) == 0 {
				return fmt.Errorf("contract.response.overrides[%d].types must not be empty", index)
			}
			for _, typeName := range override.Types {
				if !allowedOverrideType(typeName) {
					return fmt.Errorf("contract.response.overrides[%d] uses unsupported type %q", index, typeName)
				}
			}
			if strings.TrimSpace(override.Reason) == "" {
				return fmt.Errorf("contract.response.overrides[%d].reason is required", index)
			}
		}
	}
	return nil
}

func allowedOverrideType(typeName string) bool {
	switch typeName {
	case "string", "number", "integer", "boolean", "object", "array", "null":
		return true
	default:
		return false
	}
}

func (executor *Executor) executeStep(ctx context.Context, step Step, captures map[string]string) (string, []string, error) {
	path, err := interpolate(step.Request.Path, captures)
	if err != nil {
		return step.Name, nil, fmt.Errorf("step %q: %w", step.Name, err)
	}
	operation, ok := executor.openAPI.Match(step.Request.Method, path)
	if !ok {
		return step.Name, nil, fmt.Errorf("step %q: request does not match an OpenAPI operation", step.Name)
	}
	if step.Operation != "" && step.Operation != operation.ID {
		return step.Name, nil, fmt.Errorf("step %q: operation_id %q does not match request operation %q", step.Name, step.Operation, operation.ID)
	}

	body, err := interpolate(step.Request.Body, captures)
	if err != nil {
		return step.Name, nil, fmt.Errorf("step %q: %w", step.Name, err)
	}
	headers := make(http.Header, len(step.Request.Headers))
	for name, value := range step.Request.Headers {
		resolved, err := interpolate(value, captures)
		if err != nil {
			return step.Name, nil, fmt.Errorf("step %q: %w", step.Name, err)
		}
		headers.Set(name, resolved)
	}

	method := strings.ToUpper(step.Request.Method)
	requestURL := executor.baseURL + "/" + strings.TrimLeft(path, "/")
	validationURL := executor.openAPI.ValidationURL(requestURL, path)
	contractRequest, err := http.NewRequestWithContext(ctx, method, validationURL, bytes.NewReader([]byte(body)))
	if err != nil {
		return step.Name, nil, fmt.Errorf("step %q: request URL is invalid", step.Name)
	}
	contractRequest.Header = headers.Clone()
	if operation.RequiresAuthorizationHeader && contractRequest.Header.Get("Authorization") == "" {
		contractRequest.Header.Set("Authorization", "Bearer apiflow-managed")
	}
	appliedOverrides := make([]string, 0)
	var requestOverrides []apiflowopenapi.ResponseTypeOverride
	if step.Contract != nil {
		requestOverrides = make([]apiflowopenapi.ResponseTypeOverride, 0, len(step.Contract.Request.Overrides))
		for _, override := range step.Contract.Request.Overrides {
			requestOverrides = append(requestOverrides, apiflowopenapi.ResponseTypeOverride{
				Path:  override.Path,
				Types: override.Types,
			})
		}
	}
	appliedRequestPaths, err := executor.openAPI.ValidateRequestWithOverrides(contractRequest, requestOverrides)
	if err != nil {
		return step.Name, nil, fmt.Errorf("step %q: request contract: %w", step.Name, err)
	}
	for _, path := range appliedRequestPaths {
		appliedOverrides = append(appliedOverrides, step.Name+": request "+path)
	}

	response, err := executor.httpClient.Do(ctx, runner.Request{
		Method:  method,
		URL:     requestURL,
		Headers: headers,
		Body:    []byte(body),
	})
	if err != nil {
		return step.Name, nil, fmt.Errorf("step %q: HTTP execution failed: %w", step.Name, err)
	}

	contractResponse := &http.Response{
		StatusCode: response.StatusCode,
		Header:     response.Header.Clone(),
		Body:       io.NopCloser(bytes.NewReader(response.Body)),
		Request:    contractRequest,
	}
	statusCode := strconv.Itoa(response.StatusCode)
	statusDocumented := contains(operation.ResponseCodes, statusCode)
	statusAllowed := contractAllowsStatus(step.Contract, response.StatusCode)
	if statusAllowed && !statusDocumented {
		appliedOverrides = append(appliedOverrides, step.Name+": HTTP "+statusCode+" ("+strings.TrimSpace(step.Contract.Response.StatusReason)+")")
	}
	if statusDocumented {
		responseOverrides := responseTypeOverrides(step.Contract)
		appliedPaths, err := executor.openAPI.ValidateResponseWithOverrides(contractRequest, contractResponse, responseOverrides)
		if err != nil {
			return step.Name, nil, fmt.Errorf("step %q: response contract: %w", step.Name, err)
		}
		for _, path := range appliedPaths {
			appliedOverrides = append(appliedOverrides, step.Name+": "+path)
		}
	} else if !statusAllowed {
		return step.Name, appliedOverrides, fmt.Errorf("step %q: response status %d is not documented by OpenAPI", step.Name, response.StatusCode)
	}

	if strings.TrimSpace(step.Expect.BodyContains) != "" &&
		!strings.Contains(string(response.Body), step.Expect.BodyContains) {
		return step.Name, appliedOverrides, fmt.Errorf(
			"step %q: response body does not contain %q",
			step.Name,
			step.Expect.BodyContains,
		)
	}
	if step.Expect.Body != nil {
		if err := validateJSONPathAssertions(response.Body, step.Expect.Body.JSONPath); err != nil {
			return step.Name, appliedOverrides, fmt.Errorf("step %q: response body assertion: %w", step.Name, err)
		}
	}

	captureFailures := make(map[string]error)
	for name, jsonPath := range step.Capture {
		value, err := jsonValue(response.Body, jsonPath)
		if err != nil {
			captureFailures[name] = err
			continue
		}
		captures[name] = value
	}
	for name, jsonPath := range step.CaptureOptional {
		value, err := jsonValue(response.Body, jsonPath)
		if err == nil {
			captures[name] = value
		}
	}
	if response.StatusCode != step.Expect.Status {
		return step.Name, appliedOverrides, fmt.Errorf("step %q: response status %d, want %d", step.Name, response.StatusCode, step.Expect.Status)
	}
	for name := range captureFailures {
		return step.Name, appliedOverrides, fmt.Errorf("step %q: capture %q failed", step.Name, name)
	}
	return step.Name, appliedOverrides, nil
}

func responseTypeOverrides(contract *Contract) []apiflowopenapi.ResponseTypeOverride {
	if contract == nil {
		return nil
	}
	overrides := make([]apiflowopenapi.ResponseTypeOverride, 0, len(contract.Response.Overrides))
	for _, override := range contract.Response.Overrides {
		overrides = append(overrides, apiflowopenapi.ResponseTypeOverride{
			Path:  override.Path,
			Types: override.Types,
		})
	}
	return overrides
}

func contractAllowsStatus(contract *Contract, statusCode int) bool {
	if contract == nil {
		return false
	}
	for _, allowedStatusCode := range contract.Response.StatusCodes {
		if allowedStatusCode == statusCode {
			return true
		}
	}
	return false
}

func missingCaptureReference(value string, captures map[string]string) bool {
	matches := captureReference.FindAllStringSubmatch(value, -1)
	for _, match := range matches {
		if _, ok := captures[match[1]]; !ok {
			return true
		}
	}
	return false
}

func missingCaptureReferenceInHeaders(headers map[string]string, captures map[string]string) bool {
	for _, value := range headers {
		if missingCaptureReference(value, captures) {
			return true
		}
	}
	return false
}

func interpolate(value string, captures map[string]string) (string, error) {
	missing := ""
	resolved := captureReference.ReplaceAllStringFunc(value, func(reference string) string {
		matches := captureReference.FindStringSubmatch(reference)
		captured, ok := captures[matches[1]]
		if !ok {
			missing = matches[1]
			return reference
		}
		return captured
	})
	if missing != "" {
		return "", fmt.Errorf("capture %q is not available", missing)
	}

	missingEnvironment := ""
	resolved = environmentReference.ReplaceAllStringFunc(resolved, func(reference string) string {
		matches := environmentReference.FindStringSubmatch(reference)
		value, ok := os.LookupEnv(matches[1])
		if !ok || strings.TrimSpace(value) == "" {
			missingEnvironment = matches[1]
			return reference
		}
		return value
	})
	if missingEnvironment != "" {
		return "", fmt.Errorf("environment variable %q is not set", missingEnvironment)
	}
	return resolved, nil
}

func validateJSONPathAssertions(body []byte, assertions map[string]JSONPathAssertion) error {
	var root any
	if err := json.Unmarshal(body, &root); err != nil {
		return errors.New("response body is not valid JSON")
	}
	for jsonPath, assertion := range assertions {
		value, found, err := getJSONPath(root, jsonPath)
		if err != nil {
			return fmt.Errorf("%s: %w", jsonPath, err)
		}
		if assertion.Exists != nil {
			if *assertion.Exists && !found {
				return fmt.Errorf("%s must exist", jsonPath)
			}
			if !*assertion.Exists && found {
				return fmt.Errorf("%s must not exist", jsonPath)
			}
		}
		if !found {
			if assertion.Equals != nil || assertion.Contains != "" ||
				assertion.Matches != "" || assertion.IsNull != nil {
				return fmt.Errorf("%s was not found", jsonPath)
			}
			continue
		}
		if assertion.Equals != nil {
			actualJSON, err := json.Marshal(value)
			if err != nil {
				return fmt.Errorf("%s has an unsupported value", jsonPath)
			}
			expectedJSON, err := json.Marshal(assertion.Equals)
			if err != nil {
				return fmt.Errorf("%s has an unsupported expected value", jsonPath)
			}
			if !bytes.Equal(actualJSON, expectedJSON) {
				return fmt.Errorf("%s expected %s, got %s", jsonPath, expectedJSON, actualJSON)
			}
		}
		if assertion.Contains != "" {
			text, ok := value.(string)
			if !ok {
				return fmt.Errorf("%s expected a string, got %T", jsonPath, value)
			}
			if !strings.Contains(text, assertion.Contains) {
				return fmt.Errorf("%s expected to contain %q, got %q", jsonPath, assertion.Contains, text)
			}
		}
		if assertion.Matches != "" {
			text, ok := value.(string)
			if !ok {
				return fmt.Errorf("%s expected a string, got %T", jsonPath, value)
			}
			matched, err := regexp.MatchString(assertion.Matches, text)
			if err != nil {
				return fmt.Errorf("%s has invalid match pattern %q", jsonPath, assertion.Matches)
			}
			if !matched {
				return fmt.Errorf("%s did not match %q, got %q", jsonPath, assertion.Matches, text)
			}
		}
		if assertion.IsNull != nil {
			isNull := value == nil
			if *assertion.IsNull != isNull {
				return fmt.Errorf("%s is_null=%t assertion failed", jsonPath, *assertion.IsNull)
			}
		}
	}
	return nil
}

func getJSONPath(root any, jsonPath string) (any, bool, error) {
	current := root
	path := strings.TrimPrefix(jsonPath, "$.")
	if path == jsonPath {
		path = strings.TrimPrefix(jsonPath, "$")
	}
	path = strings.Trim(path, ".")
	if path == "" {
		return current, true, nil
	}
	for _, segment := range strings.Split(path, ".") {
		switch value := current.(type) {
		case map[string]any:
			var found bool
			current, found = value[segment]
			if !found {
				return nil, false, nil
			}
		case []any:
			position, err := strconv.Atoi(segment)
			if err != nil || position < 0 || position >= len(value) {
				return nil, false, nil
			}
			current = value[position]
		default:
			return nil, false, nil
		}
	}
	return current, true, nil
}

func jsonValue(body []byte, path string) (string, error) {
	if strings.HasPrefix(path, "$.") || path == "$" {
		var root any
		if err := json.Unmarshal(body, &root); err != nil {
			return "", errors.New("response body is not valid JSON")
		}
		value, found, err := getJSONPath(root, path)
		if err != nil || !found {
			return "", errors.New("JSON path not found")
		}
		return scalarJSONValue(value)
	}
	var current any
	if err := json.Unmarshal(body, &current); err != nil {
		return "", errors.New("response body is not valid JSON")
	}
	for _, segment := range strings.Split(path, ".") {
		switch value := current.(type) {
		case map[string]any:
			var ok bool
			current, ok = value[segment]
			if !ok {
				return "", errors.New("JSON path not found")
			}
		case []any:
			position, err := strconv.Atoi(segment)
			if err != nil || position < 0 || position >= len(value) {
				return "", errors.New("JSON array index not found")
			}
			current = value[position]
		default:
			return "", errors.New("JSON path traversed a scalar")
		}
	}

	return scalarJSONValue(current)
}

func scalarJSONValue(value any) (string, error) {
	switch value := value.(type) {
	case string:
		return value, nil
	case float64:
		return strconv.FormatFloat(value, 'f', -1, 64), nil
	case bool:
		return strconv.FormatBool(value), nil
	default:
		return "", errors.New("captured JSON value is not scalar")
	}
}

func contains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
