package openapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/getkin/kin-openapi/openapi2"
	"github.com/getkin/kin-openapi/openapi2conv"
	"github.com/getkin/kin-openapi/openapi3"
	"github.com/pb33f/libopenapi"
	validator "github.com/pb33f/libopenapi-validator"
	validatorErrors "github.com/pb33f/libopenapi-validator/errors"
	schemaValidation "github.com/pb33f/libopenapi-validator/schema_validation"
	"github.com/pb33f/libopenapi/datamodel/high/base"
	v3 "github.com/pb33f/libopenapi/datamodel/high/v3"
)

// Index is a normalized view of the operations in an OpenAPI document.
type Index struct {
	Title           string
	DocumentVersion string
	SourceVersion   string
	OpenAPIVersion  string
	Operations      []Operation

	byID              map[string]int
	validator         validator.Validator
	schemaValidator   schemaValidation.SchemaValidator
	validationVersion float32
	hasServers        bool
	requestSchemas    map[int][]requestSchema
	parameters        map[int][]requestParameter
}

// Operation describes the request and response contract used by a scenario.
type Operation struct {
	ID                          string
	Method                      string
	Path                        string
	ResponseCodes               []string
	RequiresAuthorizationHeader bool
}

type requestSchema struct {
	MediaType string
	Schema    *base.SchemaProxy
}

type requestParameter struct {
	Name       string
	In         string
	Required   bool
	Overridden bool
	Schema     *base.SchemaProxy
}

// ResponseTypeOverride permits explicitly declared runtime JSON types at one path.
type ResponseTypeOverride struct {
	Path  string
	Types []string
}

// Compile parses and indexes an OpenAPI 3.x document.
func Compile(source []byte) (*Index, error) {
	document, err := libopenapi.NewDocument(source)
	if err != nil {
		return nil, errors.New("parse OpenAPI document: invalid source")
	}
	sourceVersion := document.GetVersion()
	if strings.HasPrefix(sourceVersion, "2") {
		var swagger openapi2.T
		if err := openapi2.UnmarshalFromData(source, &swagger); err != nil {
			return nil, errors.New("parse Swagger 2 document: invalid source")
		}
		converted, err := openapi2conv.ToV3WithLoader(&swagger, openapi3.NewLoader(), nil)
		if err != nil {
			return nil, errors.New("convert Swagger 2 document to OpenAPI 3")
		}
		normalized, err := converted.MarshalJSON()
		if err != nil {
			return nil, errors.New("serialize normalized OpenAPI document")
		}
		document, err = libopenapi.NewDocument(normalized)
		if err != nil {
			return nil, errors.New("parse normalized OpenAPI document")
		}
	}
	model, err := document.BuildV3Model()
	if err != nil {
		return nil, fmt.Errorf("build OpenAPI model: %w", err)
	}
	if model == nil || model.Model.Paths == nil || model.Model.Paths.PathItems == nil {
		return nil, errors.New("build OpenAPI model: paths are missing")
	}

	validationVersion, err := openAPIMajorMinor(model.Model.Version)
	if err != nil {
		return nil, err
	}
	index := &Index{
		SourceVersion:     sourceVersion,
		OpenAPIVersion:    model.Model.Version,
		byID:              make(map[string]int),
		validator:         validator.NewValidatorFromV3Model(&model.Model),
		schemaValidator:   schemaValidation.NewSchemaValidator(),
		validationVersion: validationVersion,
		hasServers:        len(model.Model.Servers) > 0,
		requestSchemas:    make(map[int][]requestSchema),
		parameters:        make(map[int][]requestParameter),
	}
	if model.Model.Info != nil {
		index.Title = model.Model.Info.Title
		index.DocumentVersion = model.Model.Info.Version
	}

	for path, pathItem := range model.Model.Paths.PathItems.FromOldest() {
		if pathItem == nil {
			continue
		}
		for method, openAPIOperation := range pathItem.GetOperations().FromOldest() {
			if openAPIOperation == nil {
				continue
			}
			operation := Operation{
				ID:     openAPIOperation.OperationId,
				Method: strings.ToUpper(method),
				Path:   path,
			}
			if openAPIOperation.Responses != nil && openAPIOperation.Responses.Codes != nil {
				for code := range openAPIOperation.Responses.Codes.FromOldest() {
					operation.ResponseCodes = append(operation.ResponseCodes, code)
				}
			}
			operationPosition := len(index.Operations)
			if operation.ID != "" {
				if _, exists := index.byID[operation.ID]; exists {
					return nil, fmt.Errorf("build OpenAPI model: duplicate operationId %q", operation.ID)
				}
				index.byID[operation.ID] = operationPosition
			}
			index.parameters[operationPosition] = mergeParameters(pathItem.Parameters, openAPIOperation.Parameters)
			for _, parameter := range index.parameters[operationPosition] {
				if parameter.In == "header" && strings.EqualFold(parameter.Name, "Authorization") && parameter.Required {
					operation.RequiresAuthorizationHeader = true
					break
				}
			}
			if openAPIOperation.RequestBody != nil && openAPIOperation.RequestBody.Content != nil {
				for mediaType, content := range openAPIOperation.RequestBody.Content.FromOldest() {
					if content != nil && content.Schema != nil {
						index.requestSchemas[operationPosition] = append(index.requestSchemas[operationPosition], requestSchema{
							MediaType: mediaType,
							Schema:    content.Schema,
						})
					}
				}
			}
			index.Operations = append(index.Operations, operation)
		}
	}

	return index, nil
}

// ByID returns an operation by its unique OpenAPI operationId.
func (index *Index) ByID(operationID string) (Operation, bool) {
	position, ok := index.byID[operationID]
	if !ok {
		return Operation{}, false
	}
	return index.Operations[position], true
}

func mergeParameters(pathParameters, operationParameters []*v3.Parameter) []requestParameter {
	result := make([]requestParameter, 0, len(pathParameters)+len(operationParameters))
	positions := make(map[string]int, len(pathParameters)+len(operationParameters))
	for _, parameter := range pathParameters {
		appendParameter(&result, positions, parameter, false)
	}
	for _, parameter := range operationParameters {
		appendParameter(&result, positions, parameter, true)
	}
	return result
}

func appendParameter(result *[]requestParameter, positions map[string]int, parameter *v3.Parameter, override bool) {
	if parameter == nil {
		return
	}
	key := parameter.In + "\x00" + parameter.Name
	value := requestParameter{
		Name:       parameter.Name,
		In:         parameter.In,
		Required:   parameter.Required != nil && *parameter.Required,
		Overridden: override,
		Schema:     parameter.Schema,
	}
	if position, exists := positions[key]; exists {
		if override {
			(*result)[position] = value
		}
		return
	}
	positions[key] = len(*result)
	*result = append(*result, value)
}

// Match resolves a concrete request path to an OpenAPI path template.
func (index *Index) Match(method, requestPath string) (Operation, bool) {
	if parsed, err := url.ParseRequestURI(requestPath); err == nil {
		requestPath = parsed.Path
	}
	method = strings.ToUpper(method)

	var match Operation
	matchedScore := -1
	for _, operation := range index.Operations {
		if operation.Method != method {
			continue
		}
		if score, ok := pathMatchScore(operation.Path, requestPath); ok && score > matchedScore {
			match = operation
			matchedScore = score
		}
	}
	return match, matchedScore >= 0
}

// ValidationURL returns the URL representation appropriate to the OpenAPI document.
func (index *Index) ValidationURL(actualURL, operationPath string) string {
	if index.hasServers {
		return actualURL
	}
	return "https://apiflow.invalid/" + strings.TrimLeft(operationPath, "/")
}

// ValidateRequest checks parameters and request bodies against the OpenAPI model.
func (index *Index) ValidateRequest(request *http.Request) error {
	_, err := index.ValidateRequestWithOverrides(request, nil)
	return err
}

// ValidateRequestWithOverrides validates a request while allowing explicit runtime types at exact body paths.
func (index *Index) ValidateRequestWithOverrides(request *http.Request, overrides []ResponseTypeOverride) ([]string, error) {
	if index.validator == nil {
		return nil, errors.New("OpenAPI request validator is not configured")
	}
	var runtimeBody any
	if len(overrides) > 0 && request.Body != nil {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			return nil, errors.New("read request for contract overrides failed")
		}
		request.Body = io.NopCloser(bytes.NewReader(body))
		request.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(body)), nil
		}
		if err := json.Unmarshal(body, &runtimeBody); err != nil {
			return nil, errors.New("request contract override requires a JSON body")
		}
	}
	valid, validationErrors := index.validator.ValidateHttpRequestSync(request)
	if valid {
		return nil, nil
	}
	validationErrors = index.filterOverriddenParameterErrors(request, validationErrors)
	filtered, applied := filterResponseOverrideErrors(runtimeBody, validationErrors, overrides)
	validationErrors = filtered
	if len(validationErrors) == 0 {
		return applied, nil
	}
	return applied, formatValidationErrors(validationErrors, "request")
}

func (index *Index) filterOverriddenParameterErrors(request *http.Request, validationErrors []*validatorErrors.ValidationError) []*validatorErrors.ValidationError {
	operation, ok := index.Match(request.Method, request.URL.Path)
	if !ok {
		return validationErrors
	}
	position, ok := index.byID[operation.ID]
	if !ok {
		return validationErrors
	}

	filtered := make([]*validatorErrors.ValidationError, 0, len(validationErrors))
	for _, validationError := range validationErrors {
		if validationError.ParameterName == "" || !index.overriddenParameterAccepts(request, operation, index.parameters[position], validationError.ParameterName) {
			filtered = append(filtered, validationError)
		}
	}
	return filtered
}

func (index *Index) overriddenParameterAccepts(request *http.Request, operation Operation, parameters []requestParameter, parameterName string) bool {
	for _, parameter := range parameters {
		if !parameter.Overridden || parameter.Name != parameterName || parameter.Schema == nil {
			continue
		}
		rawValue, present := parameterValue(request, operation.Path, parameter)
		if !present {
			return false
		}
		value, ok := decodeParameterValue(parameter.Schema.Schema(), rawValue)
		if !ok {
			return false
		}
		schema := parameter.Schema.Schema()
		valid, _ := index.schemaValidator.ValidateSchemaObjectWithVersion(schema, value, index.validationVersion)
		return valid
	}
	return false
}

func parameterValue(request *http.Request, pathTemplate string, parameter requestParameter) (string, bool) {
	switch parameter.In {
	case "query":
		value, ok := request.URL.Query()[parameter.Name]
		if !ok || len(value) == 0 {
			return "", false
		}
		return value[0], true
	case "header":
		value := request.Header.Values(parameter.Name)
		if len(value) == 0 {
			return "", false
		}
		return value[0], true
	case "cookie":
		cookie, err := request.Cookie(parameter.Name)
		if err != nil {
			return "", false
		}
		return cookie.Value, true
	case "path":
		templateSegments := splitPath(pathTemplate)
		concreteSegments := splitPath(request.URL.Path)
		if len(templateSegments) != len(concreteSegments) {
			return "", false
		}
		for position, segment := range templateSegments {
			if segment == "{"+parameter.Name+"}" {
				return concreteSegments[position], true
			}
		}
	}
	return "", false
}

func decodeParameterValue(schema *base.Schema, rawValue string) (any, bool) {
	if schema == nil {
		return nil, false
	}
	switch firstType(schema.Type) {
	case "integer":
		value, err := strconv.ParseInt(rawValue, 10, 64)
		return value, err == nil
	case "number":
		value, err := strconv.ParseFloat(rawValue, 64)
		return value, err == nil
	case "boolean":
		value, err := strconv.ParseBool(rawValue)
		return value, err == nil
	default:
		return rawValue, true
	}
}

// ValidateResponse checks the response status, headers, and body against the request operation.
func (index *Index) ValidateResponse(request *http.Request, response *http.Response) error {
	_, err := index.ValidateResponseWithOverrides(request, response, nil)
	return err
}

// ValidateResponseWithOverrides validates a response while allowing explicitly declared runtime types at exact JSON paths.
func (index *Index) ValidateResponseWithOverrides(request *http.Request, response *http.Response, overrides []ResponseTypeOverride) ([]string, error) {
	if index.validator == nil {
		return nil, errors.New("OpenAPI response validator is not configured")
	}
	var runtimeBody any
	if len(overrides) > 0 && response.Body != nil {
		body, err := io.ReadAll(response.Body)
		if err != nil {
			return nil, errors.New("read response for contract overrides failed")
		}
		response.Body = io.NopCloser(strings.NewReader(string(body)))
		if err := json.Unmarshal(body, &runtimeBody); err != nil {
			return nil, errors.New("response contract override requires a JSON body")
		}
	}

	valid, validationErrors := index.validator.ValidateHttpResponse(request, response)
	if valid {
		return nil, nil
	}
	filtered, applied := filterResponseOverrideErrors(runtimeBody, validationErrors, overrides)
	if len(filtered) == 0 {
		return applied, nil
	}
	return applied, formatValidationErrors(filtered, "response")
}

func filterResponseOverrideErrors(runtimeBody any, validationErrors []*validatorErrors.ValidationError, overrides []ResponseTypeOverride) ([]*validatorErrors.ValidationError, []string) {
	if len(overrides) == 0 {
		return validationErrors, nil
	}
	appliedSet := make(map[string]bool)
	filtered := make([]*validatorErrors.ValidationError, 0, len(validationErrors))
	for _, validationError := range validationErrors {
		if validationError == nil || len(validationError.SchemaValidationErrors) == 0 {
			filtered = append(filtered, validationError)
			continue
		}
		remaining := make([]*validatorErrors.SchemaValidationFailure, 0, len(validationError.SchemaValidationErrors))
		for _, schemaError := range validationError.SchemaValidationErrors {
			path := normalizeJSONPath(schemaError.FieldPath)
			if overrideAllowsRuntimeValue(runtimeBody, path, overrides) {
				appliedSet[path] = true
				continue
			}
			remaining = append(remaining, schemaError)
		}
		if len(remaining) == len(validationError.SchemaValidationErrors) {
			filtered = append(filtered, validationError)
			continue
		}
		if len(remaining) > 0 {
			copy := *validationError
			copy.SchemaValidationErrors = remaining
			filtered = append(filtered, &copy)
		}
	}

	applied := make([]string, 0, len(appliedSet))
	for _, override := range overrides {
		path := normalizeJSONPath(override.Path)
		if appliedSet[path] {
			applied = append(applied, path)
			delete(appliedSet, path)
		}
	}
	return filtered, applied
}

func overrideAllowsRuntimeValue(runtimeBody any, path string, overrides []ResponseTypeOverride) bool {
	value, found := valueAtJSONPath(runtimeBody, path)
	if !found {
		return false
	}
	actualType := jsonRuntimeType(value)
	for _, override := range overrides {
		if normalizeJSONPath(override.Path) != path {
			continue
		}
		for _, allowedType := range override.Types {
			if allowedType == actualType || (allowedType == "number" && actualType == "integer") {
				return true
			}
		}
	}
	return false
}

func normalizeJSONPath(path string) string {
	if strings.Contains(path, "[") {
		parts := strings.Builder{}
		for _, character := range path {
			switch character {
			case '[':
				parts.WriteByte('.')
			case ']':
			default:
				parts.WriteRune(character)
			}
		}
		path = parts.String()
	}
	if path == "$" || strings.HasPrefix(path, "$.") {
		return path
	}
	if path == "" {
		return "$"
	}
	return "$." + strings.TrimPrefix(path, ".")
}

func valueAtJSONPath(root any, path string) (any, bool) {
	if path == "$" {
		return root, true
	}
	if !strings.HasPrefix(path, "$.") {
		return nil, false
	}
	current := root
	for _, segment := range strings.Split(strings.TrimPrefix(path, "$."), ".") {
		switch typed := current.(type) {
		case map[string]any:
			value, ok := typed[segment]
			if !ok {
				return nil, false
			}
			current = value
		case []any:
			position, err := strconv.Atoi(segment)
			if err != nil || position < 0 || position >= len(typed) {
				return nil, false
			}
			current = typed[position]
		default:
			return nil, false
		}
	}
	return current, true
}

func jsonRuntimeType(value any) string {
	switch typed := value.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case bool:
		return "boolean"
	case map[string]any:
		return "object"
	case []any:
		return "array"
	case float64:
		if math.Trunc(typed) == typed {
			return "integer"
		}
		return "number"
	default:
		return "unknown"
	}
}

func formatValidationErrors(validationErrors []*validatorErrors.ValidationError, direction string) error {
	if len(validationErrors) == 0 {
		return fmt.Errorf("OpenAPI %s validation failed", direction)
	}
	first := validationErrors[0]
	parts := make([]string, 0, 2)
	if len(first.SchemaValidationErrors) > 0 {
		failure := first.SchemaValidationErrors[0]
		if failure.FieldPath != "" {
			parts = append(parts, failure.FieldPath)
		} else if failure.FieldName != "" {
			parts = append(parts, failure.FieldName)
		}
		parts = append(parts, failure.Reason)
	} else {
		parts = append(parts, first.Reason)
		if first.ParameterName != "" {
			parts = append(parts, first.ParameterName)
		}
	}
	message := strings.Join(filterNonEmpty(parts), ": ")
	if message == "" {
		message = first.Message
	}
	return fmt.Errorf("OpenAPI %s validation failed: %s", direction, message)
}

func filterNonEmpty(values []string) []string {
	filtered := values[:0]
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			filtered = append(filtered, value)
		}
	}
	return filtered
}

func pathMatchScore(template, concrete string) (int, bool) {
	templateSegments := splitPath(template)
	concreteSegments := splitPath(concrete)
	if len(templateSegments) != len(concreteSegments) {
		return 0, false
	}

	score := 0
	for position, templateSegment := range templateSegments {
		if isPathParameter(templateSegment) {
			if concreteSegments[position] == "" {
				return 0, false
			}
			continue
		}
		if templateSegment != concreteSegments[position] {
			return 0, false
		}
		score++
	}
	return score, true
}

func splitPath(path string) []string {
	if path == "/" {
		return nil
	}
	return strings.Split(strings.Trim(path, "/"), "/")
}

func isPathParameter(segment string) bool {
	return len(segment) >= 3 && strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}")
}
