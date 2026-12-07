package report

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"strings"
	"testing"
)

func TestWriteJSONProducesMachineReadableRedactedResult(t *testing.T) {
	result := Result{
		Scenario:         "resource-workflow",
		Profile:          "rec",
		Success:          false,
		Error:            "response status 500, want 200",
		ExecutedSteps:    []string{"create", "read"},
		CleanupSteps:     []string{"delete"},
		CaptureKeys:      []string{"resource_id"},
		SpecSource:       "https://api.example.test/openapi.json",
		SpecSourceSHA256: "abc123",
	}

	var output bytes.Buffer
	if err := WriteJSON(&output, result); err != nil {
		t.Fatalf("WriteJSON: %v", err)
	}
	if strings.Contains(output.String(), "access_token") || strings.Contains(output.String(), "client_secret") {
		t.Fatalf("report contains secret field: %s", output.String())
	}

	var decoded Result
	if err := json.Unmarshal(output.Bytes(), &decoded); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if decoded.Scenario != result.Scenario || decoded.Success || decoded.CleanupSteps[0] != "delete" {
		t.Fatalf("decoded = %#v", decoded)
	}
}

func TestWriteJUnitMarksFailedSuite(t *testing.T) {
	result := Result{
		Scenario:      "resource-workflow",
		Profile:       "rec",
		Success:       false,
		Error:         "response contract: $.id expected string",
		ExecutedSteps: []string{"create", "read"},
		CleanupSteps:  []string{"delete"},
	}

	var output bytes.Buffer
	if err := WriteJUnit(&output, result); err != nil {
		t.Fatalf("WriteJUnit: %v", err)
	}
	if err := xml.Unmarshal(output.Bytes(), &struct{}{}); err != nil {
		t.Fatalf("invalid XML: %v", err)
	}

	for _, expected := range []string{`name="resource-workflow"`, `failures="1"`, `<failure`, `response contract`} {
		if !strings.Contains(output.String(), expected) {
			t.Fatalf("output missing %q: %s", expected, output.String())
		}
	}
}

func TestWriteJUnitMarksSuccessfulSuite(t *testing.T) {
	var output bytes.Buffer
	if err := WriteJUnit(&output, Result{Scenario: "smoke", Success: true, ExecutedSteps: []string{"list"}}); err != nil {
		t.Fatalf("WriteJUnit: %v", err)
	}
	if strings.Contains(output.String(), "<failure") || !strings.Contains(output.String(), `failures="0"`) {
		t.Fatalf("output = %s", output.String())
	}
}
