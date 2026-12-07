package openapi

import (
	"errors"
	"fmt"
	"math"
	"regexp/syntax"
	"strconv"
	"strings"

	schemaValidation "github.com/pb33f/libopenapi-validator/schema_validation"
	"github.com/pb33f/libopenapi/datamodel/high/base"
	"gopkg.in/yaml.v3"
)

// RequestFixtures is deterministic, tool-owned request data generated from an OpenAPI document.
type RequestFixtures struct {
	Version        int                `yaml:"version" json:"version"`
	SourceVersion  string             `yaml:"sourceVersion" json:"sourceVersion"`
	OpenAPIVersion string             `yaml:"openapiVersion" json:"openapiVersion"`
	Operations     []FixtureOperation `yaml:"operations" json:"operations"`
}

// FixtureOperation contains generated bodies for one OpenAPI operation.
type FixtureOperation struct {
	OperationID string             `yaml:"operationId" json:"operationId"`
	Method      string             `yaml:"method" json:"method"`
	Path        string             `yaml:"path" json:"path"`
	Parameters  []FixtureParameter `yaml:"parameters,omitempty" json:"parameters,omitempty"`
	Requests    []FixtureRequest   `yaml:"requests,omitempty" json:"requests,omitempty"`
}

// FixtureParameter contains generated values for a path, query, header, or cookie parameter.
type FixtureParameter struct {
	Name     string           `yaml:"name" json:"name"`
	In       string           `yaml:"in" json:"in"`
	Required bool             `yaml:"required" json:"required"`
	Valid    any              `yaml:"valid" json:"valid"`
	Boundary FixtureBoundary  `yaml:"boundary" json:"boundary"`
	Invalid  []FixtureInvalid `yaml:"invalid,omitempty" json:"invalid,omitempty"`
}

// FixtureRequest contains valid and boundary request examples for one media type.
type FixtureRequest struct {
	MediaType string           `yaml:"mediaType" json:"mediaType"`
	Valid     any              `yaml:"valid" json:"valid"`
	Boundary  FixtureBoundary  `yaml:"boundary" json:"boundary"`
	Invalid   []FixtureInvalid `yaml:"invalid,omitempty" json:"invalid,omitempty"`
}

// FixtureBoundary contains values at the valid lower and upper constraints.
type FixtureBoundary struct {
	Minimum any `yaml:"minimum" json:"minimum"`
	Maximum any `yaml:"maximum" json:"maximum"`
}

// FixtureInvalid is a value proven by schema validation to be invalid.
type FixtureInvalid struct {
	Kind  string `yaml:"kind" json:"kind"`
	Path  string `yaml:"path" json:"path"`
	Value any    `yaml:"value" json:"value"`
}

type fixtureMode int

const (
	fixtureMinimum fixtureMode = iota
	fixtureMaximum
)

// GenerateRequestFixtures creates deterministic request parameter and body values from normalized schemas.
func (index *Index) GenerateRequestFixtures() (RequestFixtures, error) {
	result := RequestFixtures{
		Version:        2,
		SourceVersion:  index.SourceVersion,
		OpenAPIVersion: index.OpenAPIVersion,
		Operations:     make([]FixtureOperation, 0),
	}
	validator := schemaValidation.NewSchemaValidator()
	defer validator.Release()
	version, err := openAPIMajorMinor(index.OpenAPIVersion)
	if err != nil {
		return RequestFixtures{}, err
	}

	for position, operation := range index.Operations {
		schemas := index.requestSchemas[position]
		parameters := index.parameters[position]
		if len(schemas) == 0 && len(parameters) == 0 {
			continue
		}
		if operation.ID == "" {
			return RequestFixtures{}, fmt.Errorf("generate fixtures: %s %s has request inputs but no operationId", operation.Method, operation.Path)
		}
		fixtureOperation := FixtureOperation{
			OperationID: operation.ID,
			Method:      operation.Method,
			Path:        operation.Path,
			Parameters:  make([]FixtureParameter, 0, len(parameters)),
			Requests:    make([]FixtureRequest, 0, len(schemas)),
		}
		for _, parameter := range parameters {
			fixtureParameter, err := generateParameterFixture(parameter, validator, version)
			if err != nil {
				return RequestFixtures{}, fmt.Errorf("generate parameter fixtures for %s %s: %w", operation.Method, operation.ID, err)
			}
			fixtureOperation.Parameters = append(fixtureOperation.Parameters, fixtureParameter)
		}
		for _, schema := range schemas {
			valid, err := generateFixtureValue(schema.Schema, fixtureMinimum, make(map[string]bool))
			if err != nil {
				return RequestFixtures{}, fmt.Errorf("generate fixtures for %s %s: %w", operation.Method, operation.ID, err)
			}
			maximum, err := generateFixtureValue(schema.Schema, fixtureMaximum, make(map[string]bool))
			if err != nil {
				return RequestFixtures{}, fmt.Errorf("generate maximum fixtures for %s %s: %w", operation.Method, operation.ID, err)
			}
			if err := validateGeneratedValue(validator, schema.Schema, valid, version, "minimum"); err != nil {
				return RequestFixtures{}, fmt.Errorf("generate fixtures for %s %s: %w", operation.Method, operation.ID, err)
			}
			if err := validateGeneratedValue(validator, schema.Schema, maximum, version, "maximum"); err != nil {
				return RequestFixtures{}, fmt.Errorf("generate maximum fixtures for %s %s: %w", operation.Method, operation.ID, err)
			}
			invalid := generateInvalidCases(schema.Schema, valid, validator, version)
			request := FixtureRequest{MediaType: schema.MediaType, Valid: valid, Invalid: invalid}
			request.Boundary.Minimum = valid
			request.Boundary.Maximum = maximum
			fixtureOperation.Requests = append(fixtureOperation.Requests, request)
		}
		result.Operations = append(result.Operations, fixtureOperation)
	}
	return result, nil
}

func generateParameterFixture(parameter requestParameter, validator schemaValidation.SchemaValidator, version float32) (FixtureParameter, error) {
	if parameter.Schema == nil {
		return FixtureParameter{}, fmt.Errorf("%s parameter %q has no schema", parameter.In, parameter.Name)
	}
	minimum, err := generateFixtureValue(parameter.Schema, fixtureMinimum, make(map[string]bool))
	if err != nil {
		return FixtureParameter{}, fmt.Errorf("%s parameter %q: %w", parameter.In, parameter.Name, err)
	}
	maximum, err := generateFixtureValue(parameter.Schema, fixtureMaximum, make(map[string]bool))
	if err != nil {
		return FixtureParameter{}, fmt.Errorf("%s parameter %q: %w", parameter.In, parameter.Name, err)
	}
	if err := validateGeneratedValue(validator, parameter.Schema, minimum, version, "minimum"); err != nil {
		return FixtureParameter{}, err
	}
	if err := validateGeneratedValue(validator, parameter.Schema, maximum, version, "maximum"); err != nil {
		return FixtureParameter{}, err
	}
	return FixtureParameter{
		Name:     parameter.Name,
		In:       parameter.In,
		Required: parameter.Required,
		Valid:    minimum,
		Boundary: FixtureBoundary{Minimum: minimum, Maximum: maximum},
		Invalid:  generateInvalidCases(parameter.Schema, minimum, validator, version),
	}, nil
}

// RenderRequestFixtures serializes request fixtures in a stable YAML shape.
func RenderRequestFixtures(fixtures RequestFixtures) ([]byte, error) {
	return yaml.Marshal(fixtures)
}

func generateInvalidCases(rootProxy *base.SchemaProxy, rootValue any, validator schemaValidation.SchemaValidator, version float32) []FixtureInvalid {
	var cases []FixtureInvalid
	seen := make(map[string]bool)
	collectInvalidCases(rootProxy, rootProxy, rootValue, nil, rootValue, validator, version, make(map[string]bool), seen, &cases)
	return cases
}

func collectInvalidCases(rootProxy, nodeProxy *base.SchemaProxy, rootValue any, path []string, nodeValue any, validator schemaValidation.SchemaValidator, version float32, stack map[string]bool, seen map[string]bool, cases *[]FixtureInvalid) {
	if nodeProxy == nil {
		return
	}
	reference := nodeProxy.GetReference()
	if reference != "" {
		if stack[reference] {
			return
		}
		stack[reference] = true
		defer delete(stack, reference)
	}
	schema := nodeProxy.Schema()
	if schema == nil {
		return
	}

	if object, ok := nodeValue.(map[string]any); ok {
		for _, required := range schema.Required {
			if _, exists := object[required]; !exists {
				continue
			}
			candidate := cloneFixtureValue(rootValue)
			propertyPath := appendPath(path, required)
			deleteFixturePath(candidate, propertyPath)
			appendInvalidCase(rootProxy, candidate, "missing-required", fixturePath(propertyPath), validator, version, seen, cases)
		}
		for _, property := range orderedRequiredProperties(schema) {
			value, exists := object[property.Name]
			if !exists {
				continue
			}
			collectInvalidCases(rootProxy, property.Schema, rootValue, appendPath(path, property.Name), value, validator, version, stack, seen, cases)
		}
	}

	appendInvalidLeafCases(rootProxy, schema, rootValue, path, nodeValue, validator, version, seen, cases)

	if schema.Items != nil && schema.Items.IsA() && schema.Items.A != nil {
		if array, ok := nodeValue.([]any); ok && len(array) > 0 {
			collectInvalidCases(rootProxy, schema.Items.A, rootValue, appendPath(path, "0"), array[0], validator, version, stack, seen, cases)
		}
	}
}

func appendInvalidLeafCases(rootProxy *base.SchemaProxy, schema *base.Schema, rootValue any, path []string, current any, validator schemaValidation.SchemaValidator, version float32, seen map[string]bool, cases *[]FixtureInvalid) {
	if len(schema.Enum) > 0 {
		appendInvalidMutation(rootProxy, rootValue, path, map[string]any{"apiflow": "invalid-enum"}, "enum", validator, version, seen, cases)
	}

	if schema.MinLength != nil && *schema.MinLength > 0 {
		appendInvalidMutation(rootProxy, rootValue, path, strings.Repeat("a", int(*schema.MinLength-1)), "too-short", validator, version, seen, cases)
	}
	if schema.MaxLength != nil && *schema.MaxLength < 1024 {
		appendInvalidMutation(rootProxy, rootValue, path, strings.Repeat("a", int(*schema.MaxLength+1)), "too-long", validator, version, seen, cases)
	}
	if schema.Pattern != "" {
		for _, candidate := range []string{"\x00", "", "apiflow-invalid-value"} {
			if !schemaValueValid(schema, candidate, validator, version) {
				appendInvalidMutation(rootProxy, rootValue, path, candidate, "pattern", validator, version, seen, cases)
				break
			}
		}
	}

	isInteger := firstType(schema.Type) == "integer"
	if minimum, ok := exclusiveMinimum(schema); ok {
		candidate := math.Nextafter(minimum, math.Inf(-1))
		if isInteger {
			candidate = math.Floor(minimum)
		}
		appendNumericInvalid(rootProxy, rootValue, path, candidate, isInteger, "below-minimum", validator, version, seen, cases)
	} else if schema.Minimum != nil {
		candidate := math.Nextafter(*schema.Minimum, math.Inf(-1))
		if isInteger {
			candidate = math.Floor(*schema.Minimum) - 1
		}
		appendNumericInvalid(rootProxy, rootValue, path, candidate, isInteger, "below-minimum", validator, version, seen, cases)
	}
	if maximum, ok := exclusiveMaximum(schema); ok {
		candidate := math.Nextafter(maximum, math.Inf(1))
		if isInteger {
			candidate = math.Ceil(maximum)
		}
		appendNumericInvalid(rootProxy, rootValue, path, candidate, isInteger, "above-maximum", validator, version, seen, cases)
	} else if schema.Maximum != nil {
		candidate := math.Nextafter(*schema.Maximum, math.Inf(1))
		if isInteger {
			candidate = math.Floor(*schema.Maximum) + 1
		}
		appendNumericInvalid(rootProxy, rootValue, path, candidate, isInteger, "above-maximum", validator, version, seen, cases)
	}

	if array, ok := current.([]any); ok {
		if schema.MinItems != nil && *schema.MinItems > 0 {
			appendInvalidMutation(rootProxy, rootValue, path, append([]any(nil), array[:len(array)-1]...), "too-few-items", validator, version, seen, cases)
		}
		if schema.MaxItems != nil && len(array) > 0 && *schema.MaxItems >= 0 && *schema.MaxItems < 100 {
			candidate := make([]any, int(*schema.MaxItems)+1)
			for position := range candidate {
				candidate[position] = cloneFixtureValue(array[position%len(array)])
			}
			appendInvalidMutation(rootProxy, rootValue, path, candidate, "too-many-items", validator, version, seen, cases)
		}
	}
}

func appendNumericInvalid(rootProxy *base.SchemaProxy, rootValue any, path []string, value float64, integer bool, kind string, validator schemaValidation.SchemaValidator, version float32, seen map[string]bool, cases *[]FixtureInvalid) {
	var candidate any = value
	if integer {
		candidate = int64(value)
	}
	appendInvalidMutation(rootProxy, rootValue, path, candidate, kind, validator, version, seen, cases)
}

func appendInvalidMutation(rootProxy *base.SchemaProxy, rootValue any, path []string, leafValue any, kind string, validator schemaValidation.SchemaValidator, version float32, seen map[string]bool, cases *[]FixtureInvalid) {
	candidate := cloneFixtureValue(rootValue)
	if len(path) == 0 {
		candidate = leafValue
	} else if !setFixturePath(candidate, path, leafValue) {
		return
	}
	appendInvalidCase(rootProxy, candidate, kind, fixturePath(path), validator, version, seen, cases)
}

func appendInvalidCase(rootProxy *base.SchemaProxy, value any, kind, path string, validator schemaValidation.SchemaValidator, version float32, seen map[string]bool, cases *[]FixtureInvalid) {
	key := kind + "\x00" + path
	if seen[key] {
		return
	}
	schema := rootProxy.Schema()
	if schema == nil {
		return
	}
	valid, _ := validator.ValidateSchemaObjectWithVersion(schema, value, version)
	if valid {
		return
	}
	seen[key] = true
	*cases = append(*cases, FixtureInvalid{Kind: kind, Path: path, Value: value})
}

func schemaValueValid(schema *base.Schema, value any, validator schemaValidation.SchemaValidator, version float32) bool {
	valid, _ := validator.ValidateSchemaObjectWithVersion(schema, value, version)
	return valid
}

type requiredProperty struct {
	Name   string
	Schema *base.SchemaProxy
}

func orderedRequiredProperties(schema *base.Schema) []requiredProperty {
	if schema.Properties == nil {
		return nil
	}
	result := make([]requiredProperty, 0, len(schema.Required))
	for _, name := range schema.Required {
		if property, ok := schema.Properties.Get(name); ok {
			result = append(result, requiredProperty{Name: name, Schema: property})
		}
	}
	return result
}

func cloneFixtureValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		clone := make(map[string]any, len(typed))
		for key, child := range typed {
			clone[key] = cloneFixtureValue(child)
		}
		return clone
	case []any:
		clone := make([]any, len(typed))
		for position, child := range typed {
			clone[position] = cloneFixtureValue(child)
		}
		return clone
	default:
		return value
	}
}

func setFixturePath(root any, path []string, value any) bool {
	if len(path) == 0 {
		return false
	}
	if object, ok := root.(map[string]any); ok {
		if len(path) == 1 {
			object[path[0]] = value
			return true
		}
		return setFixturePath(object[path[0]], path[1:], value)
	}
	if array, ok := root.([]any); ok {
		position, err := strconv.Atoi(path[0])
		if err != nil || position < 0 || position >= len(array) {
			return false
		}
		if len(path) == 1 {
			array[position] = value
			return true
		}
		return setFixturePath(array[position], path[1:], value)
	}
	return false
}

func deleteFixturePath(root any, path []string) bool {
	if object, ok := root.(map[string]any); ok {
		if len(path) == 1 {
			delete(object, path[0])
			return true
		}
		return deleteFixturePath(object[path[0]], path[1:])
	}
	return false
}

func appendPath(path []string, segment string) []string {
	result := make([]string, len(path)+1)
	copy(result, path)
	result[len(path)] = segment
	return result
}

func fixturePath(path []string) string {
	if len(path) == 0 {
		return "$"
	}
	return "$." + strings.Join(path, ".")
}

func validateGeneratedValue(validator schemaValidation.SchemaValidator, proxy *base.SchemaProxy, value any, version float32, boundary string) error {
	schema := proxy.Schema()
	if schema == nil {
		return errors.New("generated fixture schema could not be resolved")
	}
	valid, validationErrors := validator.ValidateSchemaObjectWithVersion(schema, value, version)
	if valid {
		return nil
	}
	fieldPath := "root"
	if len(validationErrors) > 0 && len(validationErrors[0].SchemaValidationErrors) > 0 {
		if path := validationErrors[0].SchemaValidationErrors[0].FieldPath; path != "" {
			fieldPath = path
		}
	}
	return fmt.Errorf("generated %s fixture is schema-invalid at %s", boundary, fieldPath)
}

func openAPIMajorMinor(version string) (float32, error) {
	parts := strings.Split(version, ".")
	if len(parts) < 2 {
		return 0, fmt.Errorf("OpenAPI version %q is invalid", version)
	}
	parsed, err := strconv.ParseFloat(parts[0]+"."+parts[1], 32)
	if err != nil {
		return 0, fmt.Errorf("OpenAPI version %q is invalid", version)
	}
	return float32(parsed), nil
}

func generateFixtureValue(proxy *base.SchemaProxy, mode fixtureMode, stack map[string]bool) (any, error) {
	if proxy == nil {
		return nil, errors.New("schema is missing")
	}
	reference := proxy.GetReference()
	if reference != "" {
		if stack[reference] {
			return nil, fmt.Errorf("recursive schema %q cannot be generated for a required value", reference)
		}
		stack[reference] = true
		defer delete(stack, reference)
	}

	schema := proxy.Schema()
	if schema == nil {
		return nil, errors.New("schema could not be resolved")
	}
	if schema.Default != nil {
		var value any
		if err := schema.Default.Decode(&value); err == nil {
			return value, nil
		}
	}
	if schema.Const != nil {
		var value any
		if err := schema.Const.Decode(&value); err == nil {
			return value, nil
		}
	}
	if len(schema.Enum) > 0 {
		selected := schema.Enum[0]
		if mode == fixtureMaximum {
			selected = schema.Enum[len(schema.Enum)-1]
		}
		var value any
		if err := selected.Decode(&value); err != nil {
			return nil, errors.New("enum value cannot be decoded")
		}
		return value, nil
	}
	if len(schema.Examples) > 0 {
		var value any
		if err := schema.Examples[0].Decode(&value); err == nil {
			return value, nil
		}
	}
	if schema.Example != nil {
		var value any
		if err := schema.Example.Decode(&value); err == nil {
			return value, nil
		}
	}
	if len(schema.AllOf) > 0 {
		result := make(map[string]any)
		for _, part := range schema.AllOf {
			value, err := generateFixtureValue(part, mode, stack)
			if err != nil {
				return nil, err
			}
			object, ok := value.(map[string]any)
			if !ok {
				return nil, errors.New("allOf fixture part is not an object")
			}
			for key, child := range object {
				result[key] = child
			}
		}
		return result, nil
	}
	if len(schema.OneOf) > 0 {
		return generateFixtureValue(schema.OneOf[0], mode, stack)
	}
	if len(schema.AnyOf) > 0 {
		return generateFixtureValue(schema.AnyOf[0], mode, stack)
	}

	schemaType := firstType(schema.Type)
	switch schemaType {
	case "object", "":
		if schema.Properties != nil || schemaType == "object" {
			return generateObject(schema, mode, stack)
		}
		return nil, errors.New("schema type is not supported")
	case "string":
		return generateString(schema, mode)
	case "integer":
		return generateNumber(schema, mode, true), nil
	case "number":
		return generateNumber(schema, mode, false), nil
	case "boolean":
		return mode == fixtureMaximum, nil
	case "array":
		return generateArray(schema, mode, stack)
	case "null":
		return nil, nil
	default:
		return nil, fmt.Errorf("schema type %q is not supported", schemaType)
	}
}

func generateObject(schema *base.Schema, mode fixtureMode, stack map[string]bool) (any, error) {
	result := make(map[string]any)
	if schema.Properties == nil {
		return result, nil
	}
	required := make(map[string]bool, len(schema.Required))
	for _, name := range schema.Required {
		required[name] = true
	}
	for name, property := range schema.Properties.FromOldest() {
		propertySchema := property.Schema()
		if !required[name] || (propertySchema != nil && propertySchema.ReadOnly != nil && *propertySchema.ReadOnly) {
			continue
		}
		value, err := generateFixtureValue(property, mode, stack)
		if err != nil {
			return nil, fmt.Errorf("property %q: %w", name, err)
		}
		result[name] = value
	}
	return result, nil
}

func generateString(schema *base.Schema, mode fixtureMode) (string, error) {
	if schema.Pattern != "" {
		compiled, err := syntax.Parse(schema.Pattern, syntax.Perl)
		if err != nil {
			return "", fmt.Errorf("pattern is not supported: %w", err)
		}
		value, err := generateRegex(compiled.Simplify(), mode, 0)
		if err != nil {
			return "", err
		}
		return value, nil
	}
	if schema.Format != "" {
		if value, ok := formatValue(schema.Format, mode); ok {
			return value, nil
		}
	}

	minimum := int64(1)
	if schema.MinLength != nil {
		minimum = *schema.MinLength
	}
	length := minimum
	if mode == fixtureMaximum {
		if schema.MaxLength != nil {
			length = *schema.MaxLength
		} else {
			length = minimum
		}
	}
	if length > 1024 {
		return "", fmt.Errorf("generated string length %d exceeds safety limit", length)
	}
	return strings.Repeat(stringForMode(mode), int(length)), nil
}

func generateArray(schema *base.Schema, mode fixtureMode, stack map[string]bool) (any, error) {
	if schema.Items == nil || schema.Items.IsB() || schema.Items.A == nil {
		return nil, errors.New("array items schema is missing")
	}
	length := int64(1)
	if schema.MinItems != nil {
		length = *schema.MinItems
	}
	if mode == fixtureMaximum && schema.MaxItems != nil {
		length = *schema.MaxItems
	}
	if length > 100 {
		return nil, fmt.Errorf("generated array length %d exceeds safety limit", length)
	}
	result := make([]any, length)
	for position := range result {
		value, err := generateFixtureValue(schema.Items.A, mode, stack)
		if err != nil {
			return nil, err
		}
		if schema.UniqueItems != nil && *schema.UniqueItems && position > 0 {
			return nil, errors.New("uniqueItems requires a richer deterministic generator")
		}
		result[position] = value
	}
	return result, nil
}

func generateNumber(schema *base.Schema, mode fixtureMode, integer bool) any {
	if mode == fixtureMinimum {
		value := float64(0)
		if schema.Minimum != nil {
			value = *schema.Minimum
		}
		if exclusive, ok := exclusiveMinimum(schema); ok {
			value = exclusive
			if integer {
				return int64(math.Floor(value) + 1)
			}
			return math.Nextafter(value, math.Inf(1))
		}
		if integer {
			return int64(math.Ceil(value))
		}
		return value
	}

	if maximum, ok := exclusiveMaximum(schema); ok {
		if integer {
			return int64(math.Ceil(maximum) - 1)
		}
		return math.Nextafter(maximum, math.Inf(-1))
	}
	if schema.Maximum != nil {
		if integer {
			return int64(math.Floor(*schema.Maximum))
		}
		return *schema.Maximum
	}
	if schema.Minimum != nil {
		if integer {
			return int64(math.Ceil(*schema.Minimum))
		}
		return *schema.Minimum
	}
	if exclusive, ok := exclusiveMinimum(schema); ok {
		if integer {
			return int64(math.Floor(exclusive) + 1)
		}
		return math.Nextafter(exclusive, math.Inf(1))
	}
	if integer {
		return int64(0)
	}
	return float64(0)
}

func exclusiveMinimum(schema *base.Schema) (float64, bool) {
	if schema.ExclusiveMinimum == nil {
		return 0, false
	}
	if schema.ExclusiveMinimum.IsB() {
		return schema.ExclusiveMinimum.B, true
	}
	if schema.ExclusiveMinimum.IsA() && schema.ExclusiveMinimum.A && schema.Minimum != nil {
		return *schema.Minimum, true
	}
	return 0, false
}

func exclusiveMaximum(schema *base.Schema) (float64, bool) {
	if schema.ExclusiveMaximum == nil {
		return 0, false
	}
	if schema.ExclusiveMaximum.IsB() {
		return schema.ExclusiveMaximum.B, true
	}
	if schema.ExclusiveMaximum.IsA() && schema.ExclusiveMaximum.A && schema.Maximum != nil {
		return *schema.Maximum, true
	}
	return 0, false
}

func generateRegex(expression *syntax.Regexp, mode fixtureMode, depth int) (string, error) {
	if depth > 64 {
		return "", errors.New("regex nesting exceeds fixture generation limit")
	}
	switch expression.Op {
	case syntax.OpNoMatch:
		return "", errors.New("regex cannot match any value")
	case syntax.OpEmptyMatch, syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText, syntax.OpEndText, syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return "", nil
	case syntax.OpLiteral:
		return string(expression.Rune), nil
	case syntax.OpCharClass:
		if len(expression.Rune) == 0 {
			return "", errors.New("empty regex character class")
		}
		selected := expression.Rune[0]
		if mode == fixtureMaximum && len(expression.Rune) >= 2 {
			selected = expression.Rune[len(expression.Rune)-1]
		}
		return string(selected), nil
	case syntax.OpAnyCharNotNL, syntax.OpAnyChar:
		if mode == fixtureMaximum {
			return "z", nil
		}
		return "a", nil
	case syntax.OpCapture:
		return generateRegex(expression.Sub[0], mode, depth+1)
	case syntax.OpConcat:
		var result strings.Builder
		for _, subexpression := range expression.Sub {
			part, err := generateRegex(subexpression, mode, depth+1)
			if err != nil {
				return "", err
			}
			result.WriteString(part)
		}
		return result.String(), nil
	case syntax.OpAlternate:
		return generateRegex(expression.Sub[0], mode, depth+1)
	case syntax.OpQuest, syntax.OpStar:
		if mode == fixtureMaximum && expression.Op == syntax.OpQuest && len(expression.Sub) > 0 {
			return generateRegex(expression.Sub[0], mode, depth+1)
		}
		return "", nil
	case syntax.OpPlus, syntax.OpRepeat:
		count := expression.Min
		if mode == fixtureMaximum && expression.Max >= 0 {
			count = expression.Max
		} else if mode == fixtureMaximum && expression.Op == syntax.OpPlus {
			count = max(expression.Min, 1)
		}
		if count > 64 {
			return "", fmt.Errorf("regex repetition %d exceeds fixture generation limit", count)
		}
		var result strings.Builder
		for range count {
			part, err := generateRegex(expression.Sub[0], mode, depth+1)
			if err != nil {
				return "", err
			}
			result.WriteString(part)
		}
		return result.String(), nil
	default:
		return "", fmt.Errorf("regex operation %s is not supported", expression.Op)
	}
}

func formatValue(format string, mode fixtureMode) (string, bool) {
	switch strings.ToLower(format) {
	case "email":
		return "api-test@example.invalid", true
	case "uuid":
		return "00000000-0000-0000-0000-000000000000", true
	case "date":
		return "2026-01-01", true
	case "date-time":
		return "2026-01-01T00:00:00Z", true
	case "time":
		return "00:00:00Z", true
	case "duration":
		return "PT0S", true
	case "uri", "url":
		return "https://example.invalid", true
	case "hostname":
		return "example.invalid", true
	case "ipv4":
		return "127.0.0.1", true
	case "ipv6":
		return "::1", true
	case "byte":
		return "YXBpZmxvdw==", true
	case "binary":
		return "binary", true
	default:
		_ = mode
		return "", false
	}
}

func firstType(types []string) string {
	for _, schemaType := range types {
		if schemaType != "null" {
			return schemaType
		}
	}
	return ""
}

func stringForMode(mode fixtureMode) string {
	if mode == fixtureMaximum {
		return "a"
	}
	return "a"
}
