package report

import (
	"encoding/json"
	"encoding/xml"
	"io"
	"strings"
)

// Result is the secret-safe machine-readable outcome of one scenario.
type Result struct {
	Scenario          string   `json:"scenario"`
	Profile           string   `json:"profile"`
	Success           bool     `json:"success"`
	Error             string   `json:"error,omitempty"`
	ExecutedSteps     []string `json:"executedSteps"`
	CleanupSteps      []string `json:"cleanupSteps"`
	CaptureKeys       []string `json:"captureKeys"`
	ContractOverrides []string `json:"contractOverrides,omitempty"`
	SpecSource        string   `json:"specSource,omitempty"`
	SpecSourceSHA256  string   `json:"specSourceSha256,omitempty"`
}

// WriteJSON writes an indented, secret-safe JSON report.
func WriteJSON(writer io.Writer, result Result) error {
	encoder := json.NewEncoder(writer)
	encoder.SetIndent("", "  ")
	return encoder.Encode(result)
}

type testSuites struct {
	XMLName xml.Name    `xml:"testsuites"`
	Tests   int         `xml:"tests,attr"`
	Failure int         `xml:"failures,attr"`
	Suites  []testSuite `xml:"testsuite"`
}

type testSuite struct {
	Name     string     `xml:"name,attr"`
	Tests    int        `xml:"tests,attr"`
	Failures int        `xml:"failures,attr"`
	Cases    []testCase `xml:"testcase"`
}

type testCase struct {
	Name              string   `xml:"name,attr"`
	Classname         string   `xml:"classname,attr"`
	ContractOverrides string   `xml:"contract-overrides,attr,omitempty"`
	Failure           *failure `xml:"failure,omitempty"`
}

type failure struct {
	Message string `xml:"message,attr"`
	Text    string `xml:",chardata"`
}

// WriteJUnit writes a JUnit XML report with one test case per executed step.
func WriteJUnit(writer io.Writer, result Result) error {
	cases := make([]testCase, 0, len(result.ExecutedSteps)+len(result.CleanupSteps))
	for _, step := range result.ExecutedSteps {
		cases = append(cases, testCase{
			Name:              step,
			Classname:         result.Scenario,
			ContractOverrides: joinedOverridesForStep(step, result.ContractOverrides),
		})
	}
	for _, step := range result.CleanupSteps {
		cases = append(cases, testCase{Name: "cleanup/" + step, Classname: result.Scenario})
	}
	if len(cases) == 0 {
		cases = append(cases, testCase{Name: result.Scenario, Classname: result.Profile})
	}
	failures := 0
	if !result.Success {
		failures = 1
		cases[len(cases)-1].Failure = &failure{Message: "scenario failed", Text: result.Error}
	}

	root := testSuites{
		Tests:   len(cases),
		Failure: failures,
		Suites: []testSuite{{
			Name:     result.Scenario,
			Tests:    len(cases),
			Failures: failures,
			Cases:    cases,
		}},
	}
	if _, err := io.WriteString(writer, xml.Header); err != nil {
		return err
	}
	encoder := xml.NewEncoder(writer)
	encoder.Indent("", "  ")
	return encoder.Encode(root)
}

func joinedOverridesForStep(step string, overrides []string) string {
	prefix := step + ": "
	matching := make([]string, 0)
	for _, override := range overrides {
		if len(override) >= len(prefix) && override[:len(prefix)] == prefix {
			matching = append(matching, override[len(prefix):])
		}
	}
	return strings.Join(matching, ",")
}
