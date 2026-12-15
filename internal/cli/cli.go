package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/pgc-spb/apiflow/internal/auth"
	apiflowopenapi "github.com/pgc-spb/apiflow/internal/openapi"
	"github.com/pgc-spb/apiflow/internal/profile"
	"github.com/pgc-spb/apiflow/internal/project"
	reporting "github.com/pgc-spb/apiflow/internal/report"
	"github.com/pgc-spb/apiflow/internal/runner"
	"github.com/pgc-spb/apiflow/internal/scenario"
)

// Run executes an apiflow command and returns a process exit code.
func Run(arguments []string, stdout, stderr io.Writer) int {
	if len(arguments) == 0 {
		usage(stderr)
		return 2
	}

	var err error
	switch arguments[0] {
	case "validate":
		err = runValidate(arguments[1:], stdout, stderr)
	case "inspect":
		err = runInspect(arguments[1:], stdout, stderr)
	case "run":
		err = runScenario(arguments[1:], stdout, stderr)
	case "test":
		err = runProjectTest(arguments[1:], stdout, stderr)
	case "check":
		err = runProjectCheck(arguments[1:], stdout, stderr)
	case "sync":
		err = runSync(arguments[1:], stdout, stderr)
	case "help", "--help", "-h":
		usage(stdout)
		return 0
	case "version":
		fmt.Fprintln(stdout, "apiflow development")
		return 0
	default:
		fmt.Fprintf(stderr, "apiflow: unknown command %q\n", arguments[0])
		usage(stderr)
		return 2
	}

	if err != nil {
		fmt.Fprintf(stderr, "apiflow: %v\n", err)
		return 1
	}
	return 0
}

func runProjectCheck(arguments []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("check", flag.ContinueOnError)
	flags.SetOutput(stderr)
	configPath := flags.String("config", "apiflow.yaml", "project config path")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("check does not accept positional arguments")
	}

	configuration, err := project.Load(*configPath)
	if err != nil {
		return err
	}
	for _, projectName := range configuration.ProjectNames() {
		profiles, err := configuration.ProfileFiles(projectName)
		if err != nil {
			return err
		}
		for _, profilePath := range profiles {
			value, err := loadProfileForCheck(profilePath)
			if err != nil {
				return err
			}
			fmt.Fprintf(stdout, "profile valid: %s (%s)\n", value.Name, filepath.Base(profilePath))
			if value.API.OpenAPIFile != "" {
				source, err := loadOpenAPISource(context.Background(), value)
				if err != nil {
					return err
				}
				if _, err := apiflowopenapi.Compile(source); err != nil {
					return fmt.Errorf("compile OpenAPI: %w", err)
				}
				fmt.Fprintf(stdout, "OpenAPI valid: %s\n", filepath.Base(value.API.OpenAPIFile))
			}
		}

		environment := ""
		if configuration.RequiresEnvironment(projectName) {
			environment = "check"
		}
		resolved, err := configuration.Resolve(projectName, environment)
		if err != nil {
			return err
		}
		scenarios, err := resolved.ScenarioFiles()
		if err != nil {
			return err
		}
		for _, scenarioPath := range scenarios {
			file, err := os.Open(scenarioPath)
			if err != nil {
				return errors.New("open scenario failed")
			}
			workflow, parseErr := scenario.Parse(file)
			closeErr := file.Close()
			if parseErr != nil {
				return parseErr
			}
			if closeErr != nil {
				return errors.New("close scenario failed")
			}
			fmt.Fprintf(stdout, "scenario valid: %s (%s)\n", workflow.Name, filepath.Base(scenarioPath))
		}
	}
	fmt.Fprintln(stdout, "project config is valid")
	return nil
}

func runProjectTest(arguments []string, stdout, stderr io.Writer) error {
	projectName, remaining, err := consumeProjectName(arguments, "test")
	if err != nil {
		return err
	}
	flags := flag.NewFlagSet("test", flag.ContinueOnError)
	flags.SetOutput(stderr)
	configPath := flags.String("config", "apiflow.yaml", "project config path")
	environment := flags.String("env", "", "environment name")
	scenarioFilter := flags.String("scenario", "", "scenario file name or stem")
	if err := flags.Parse(remaining); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("test accepts one project name")
	}
	configuration, err := project.Load(*configPath)
	if err != nil {
		return err
	}
	resolved, err := configuration.Resolve(projectName, *environment)
	if err != nil {
		return err
	}
	scenarios, err := resolved.ScenarioFiles()
	if err != nil {
		return err
	}
	if *scenarioFilter != "" {
		scenarios = filterScenarioFiles(scenarios, *scenarioFilter)
		if len(scenarios) == 0 {
			return fmt.Errorf("scenario %q was not found", *scenarioFilter)
		}
	}
	selectedProfile, err := profile.LoadFile(resolved.Profile)
	if err != nil {
		return err
	}
	matchingScenarios := make([]string, 0, len(scenarios))
	for _, scenarioPath := range scenarios {
		workflow, err := parseScenarioFile(scenarioPath)
		if err != nil {
			return err
		}
		if workflow.Profile == selectedProfile.Name {
			matchingScenarios = append(matchingScenarios, scenarioPath)
		}
	}
	if len(matchingScenarios) == 0 {
		return fmt.Errorf("no scenarios for profile %q", selectedProfile.Name)
	}
	scenarios = matchingScenarios
	if err := os.MkdirAll(resolved.Artifacts, 0o700); err != nil {
		return errors.New("create artifact directory failed")
	}

	for _, scenarioPath := range scenarios {
		stem := scenarioStem(scenarioPath)
		runArguments := []string{
			"--profile", resolved.Profile,
			"--scenario", scenarioPath,
			"--json-report", filepath.Join(resolved.Artifacts, stem+".json"),
			"--junit-report", filepath.Join(resolved.Artifacts, stem+".junit.xml"),
		}
		if err := runScenario(runArguments, stdout, stderr); err != nil {
			return err
		}
	}
	return nil
}

func runProjectSync(arguments []string, stdout, stderr io.Writer) error {
	projectName, remaining, err := consumeProjectName(arguments, "sync")
	if err != nil {
		return err
	}
	flags := flag.NewFlagSet("sync", flag.ContinueOnError)
	flags.SetOutput(stderr)
	configPath := flags.String("config", "apiflow.yaml", "project config path")
	environment := flags.String("env", "", "environment name")
	check := flags.Bool("check", false, "fail when generated fixtures are out of date")
	if err := flags.Parse(remaining); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("sync accepts one project name")
	}
	configuration, err := project.Load(*configPath)
	if err != nil {
		return err
	}
	resolved, err := configuration.Resolve(projectName, *environment)
	if err != nil {
		return err
	}
	if resolved.Fixtures == "" {
		return fmt.Errorf("project %q does not configure fixtures", projectName)
	}
	runArguments := []string{"--profile", resolved.Profile, "--output", resolved.Fixtures}
	if *check {
		runArguments = append(runArguments, "--check")
	}
	return runSync(runArguments, stdout, stderr)
}

func consumeProjectName(arguments []string, command string) (string, []string, error) {
	if len(arguments) == 0 || strings.HasPrefix(arguments[0], "-") {
		return "", nil, fmt.Errorf("%s requires a project name", command)
	}
	return arguments[0], arguments[1:], nil
}

func filterScenarioFiles(paths []string, filter string) []string {
	filter = strings.TrimSpace(filter)
	result := make([]string, 0, 1)
	for _, path := range paths {
		base := filepath.Base(path)
		stem := strings.TrimSuffix(base, filepath.Ext(path))
		workflowName := scenarioStem(path)
		if base == filter || stem == filter || workflowName == filter {
			result = append(result, path)
		}
	}
	return result
}

func scenarioStem(path string) string {
	stem := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	return strings.TrimSuffix(stem, ".scenario")
}

func loadProfileForCheck(path string) (profile.Profile, error) {
	return profile.LoadFileWithLookup(path, func(name string) (string, bool) {
		if value, ok := os.LookupEnv(name); ok {
			return value, true
		}
		return "offline-check-placeholder", true
	})
}

func parseScenarioFile(path string) (scenario.Scenario, error) {
	file, err := os.Open(path)
	if err != nil {
		return scenario.Scenario{}, errors.New("open scenario failed")
	}
	workflow, parseErr := scenario.Parse(file)
	closeErr := file.Close()
	if parseErr != nil {
		return scenario.Scenario{}, parseErr
	}
	if closeErr != nil {
		return scenario.Scenario{}, errors.New("close scenario failed")
	}
	return workflow, nil
}

func runValidate(arguments []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("validate", flag.ContinueOnError)
	flags.SetOutput(stderr)
	profilePath := flags.String("profile", "", "profile YAML path")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	if *profilePath == "" {
		return errors.New("--profile is required")
	}
	if flags.NArg() != 0 {
		return errors.New("validate does not accept positional arguments")
	}

	value, err := profile.LoadFile(*profilePath)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "profile is valid: %s\n", value.Name)
	return nil
}

func runInspect(arguments []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("inspect", flag.ContinueOnError)
	flags.SetOutput(stderr)
	profilePath := flags.String("profile", "", "profile YAML path")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	if *profilePath == "" {
		return errors.New("--profile is required")
	}
	if flags.NArg() != 0 {
		return errors.New("inspect does not accept positional arguments")
	}

	_, openAPI, _, err := loadProfileAndOpenAPI(context.Background(), *profilePath)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "OpenAPI %s | %s %s | %d operations\n", openAPI.OpenAPIVersion, openAPI.Title, openAPI.DocumentVersion, len(openAPI.Operations))
	for _, operation := range openAPI.Operations {
		fmt.Fprintf(stdout, "%s %s %s\n", operation.Method, operation.Path, operation.ID)
	}
	return nil
}

func runSync(arguments []string, stdout, stderr io.Writer) error {
	if len(arguments) > 0 && !strings.HasPrefix(arguments[0], "-") {
		return runProjectSync(arguments, stdout, stderr)
	}
	flags := flag.NewFlagSet("sync", flag.ContinueOnError)
	flags.SetOutput(stderr)
	profilePath := flags.String("profile", "", "profile YAML path")
	outputPath := flags.String("output", "", "managed fixture output path")
	check := flags.Bool("check", false, "fail when generated fixtures are out of date")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	if *profilePath == "" {
		return errors.New("--profile is required")
	}
	if *outputPath == "" {
		return errors.New("--output is required")
	}
	if flags.NArg() != 0 {
		return errors.New("sync does not accept positional arguments")
	}

	_, openAPI, _, err := loadProfileAndOpenAPI(context.Background(), *profilePath)
	if err != nil {
		return err
	}
	fixtures, err := openAPI.GenerateRequestFixtures()
	if err != nil {
		return err
	}
	generated, err := apiflowopenapi.RenderRequestFixtures(fixtures)
	if err != nil {
		return errors.New("render generated fixtures failed")
	}

	if *check {
		current, err := os.ReadFile(*outputPath)
		if err != nil {
			if os.IsNotExist(err) {
				return errors.New("generated fixtures are out of date: output file is missing")
			}
			return errors.New("read generated fixtures failed")
		}
		if !bytes.Equal(current, generated) {
			return errors.New("generated fixtures are out of date: run apiflow sync")
		}
		fmt.Fprintln(stdout, "generated fixtures are current")
		return nil
	}

	if err := os.MkdirAll(filepath.Dir(*outputPath), 0o700); err != nil {
		return errors.New("create generated fixture directory failed")
	}
	if err := os.WriteFile(*outputPath, generated, 0o600); err != nil {
		return errors.New("write generated fixtures failed")
	}
	fmt.Fprintf(stdout, "generated fixtures updated: %d operations\n", len(fixtures.Operations))
	return nil
}

func runScenario(arguments []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("run", flag.ContinueOnError)
	flags.SetOutput(stderr)
	profilePath := flags.String("profile", "", "profile YAML path")
	scenarioPath := flags.String("scenario", "", "scenario YAML path")
	cleanup := flags.String("cleanup", "", "cleanup policy override: never, on-success, always")
	jsonReportPath := flags.String("json-report", "", "JSON report output path")
	junitReportPath := flags.String("junit-report", "", "JUnit XML report output path")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	if *profilePath == "" {
		return errors.New("--profile is required")
	}
	if *scenarioPath == "" {
		return errors.New("--scenario is required")
	}
	if flags.NArg() != 0 {
		return errors.New("run does not accept positional arguments")
	}

	value, openAPI, specDigest, err := loadProfileAndOpenAPI(context.Background(), *profilePath)
	if err != nil {
		return err
	}
	cleanupPolicy := value.Cleanup
	if *cleanup != "" {
		cleanupPolicy = profile.CleanupPolicy(*cleanup)
		if cleanupPolicy != profile.CleanupNever && cleanupPolicy != profile.CleanupOnSuccess && cleanupPolicy != profile.CleanupAlways {
			return errors.New("--cleanup must be never, on-success, or always")
		}
	}

	file, err := os.Open(*scenarioPath)
	if err != nil {
		return errors.New("open scenario failed")
	}
	workflow, parseErr := scenario.Parse(file)
	closeErr := file.Close()
	if parseErr != nil {
		return parseErr
	}
	if closeErr != nil {
		return errors.New("close scenario failed")
	}
	if workflow.Profile != value.Name {
		return fmt.Errorf("scenario profile %q does not match loaded profile %q", workflow.Profile, value.Name)
	}

	httpClient := newHTTPClient(value)
	tokenProvider := newTokenProvider(value, httpClient)
	executor := scenario.NewExecutor(value.API.BaseURL, runner.NewClient(httpClient, tokenProvider, value.HTTP.ResponseBodyLimit), openAPI, cleanupPolicy)
	runReport, runErr := executor.Run(context.Background(), workflow)
	result := reporting.Result{
		Scenario:          workflow.Name,
		Profile:           value.Name,
		Success:           runErr == nil,
		ExecutedSteps:     runReport.Executed,
		CleanupSteps:      runReport.CleanupExecuted,
		CaptureKeys:       sortedKeys(runReport.Captures),
		ContractOverrides: append([]string(nil), runReport.ContractOverrides...),
		SpecSource:        openAPISource(value),
		SpecSourceSHA256:  specDigest,
	}
	if runErr != nil {
		result.Error = runErr.Error()
	}
	if err := writeRunReports(*jsonReportPath, *junitReportPath, result); err != nil {
		if runErr != nil {
			return errors.Join(fmt.Errorf("%s: %w", workflow.Name, runErr), err)
		}
		return err
	}
	if runErr != nil {
		return fmt.Errorf("%s: %w", workflow.Name, runErr)
	}

	fmt.Fprintf(stdout, "%s: ok (%d steps, %d cleanup steps)\n", workflow.Name, len(runReport.Executed), len(runReport.CleanupExecuted))
	for _, step := range runReport.Executed {
		fmt.Fprintf(stdout, "  step: %s\n", step)
	}
	for _, step := range runReport.CleanupExecuted {
		fmt.Fprintf(stdout, "  cleanup: %s\n", step)
	}
	for _, key := range result.CaptureKeys {
		fmt.Fprintf(stdout, "  captured: %s=%s\n", key, displayCaptureValue(key, runReport.Captures[key]))
	}
	return nil
}

func displayCaptureValue(key, value string) string {
	normalized := strings.ToLower(key)
	for _, marker := range []string{"token", "secret", "password", "authorization", "cookie", "api_key", "apikey"} {
		if strings.Contains(normalized, marker) {
			return "[REDACTED]"
		}
	}
	return value
}

func loadProfileAndOpenAPI(ctx context.Context, profilePath string) (profile.Profile, *apiflowopenapi.Index, string, error) {
	value, err := profile.LoadFile(profilePath)
	if err != nil {
		return profile.Profile{}, nil, "", err
	}
	source, err := loadOpenAPISource(ctx, value)
	if err != nil {
		return profile.Profile{}, nil, "", err
	}
	openAPI, err := apiflowopenapi.Compile(source)
	if err != nil {
		return profile.Profile{}, nil, "", fmt.Errorf("compile OpenAPI: %w", err)
	}
	digest := sha256.Sum256(source)
	return value, openAPI, hex.EncodeToString(digest[:]), nil
}

func loadOpenAPISource(ctx context.Context, value profile.Profile) ([]byte, error) {
	if value.API.OpenAPIFile != "" {
		info, err := os.Stat(value.API.OpenAPIFile)
		if err != nil {
			return nil, fmt.Errorf("inspect OpenAPI file: %w", err)
		}
		if info.Size() > value.HTTP.ResponseBodyLimit {
			return nil, errors.New("OpenAPI file exceeds response body limit")
		}
		source, err := os.ReadFile(value.API.OpenAPIFile)
		if err != nil {
			return nil, fmt.Errorf("read OpenAPI file: %w", err)
		}
		return source, nil
	}
	httpClient := newHTTPClient(value)
	request := runner.Request{
		Method: http.MethodGet,
		URL:    value.API.OpenAPIURL,
		Headers: http.Header{
			"Accept": []string{"application/json, application/yaml, application/x-yaml"},
		},
	}
	publicClient := runner.NewClient(httpClient, nil, value.HTTP.ResponseBodyLimit)
	response, err := publicClient.Do(ctx, request)
	if err != nil {
		return nil, fmt.Errorf("fetch OpenAPI: %w", err)
	}
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		tokenProvider := newTokenProvider(value, httpClient)
		authenticatedClient := runner.NewClient(httpClient, tokenProvider, value.HTTP.ResponseBodyLimit)
		response, err = authenticatedClient.Do(ctx, request)
		if err != nil {
			return nil, fmt.Errorf("fetch OpenAPI with authentication: %w", err)
		}
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch OpenAPI: status %d", response.StatusCode)
	}
	return response.Body, nil
}

func openAPISource(value profile.Profile) string {
	if value.API.OpenAPIFile != "" {
		return value.API.OpenAPIFile
	}
	return value.API.OpenAPIURL
}

func writeRunReports(jsonPath, junitPath string, result reporting.Result) error {
	var reportErrors []error
	if jsonPath != "" {
		file, err := os.Create(jsonPath)
		if err != nil {
			reportErrors = append(reportErrors, errors.New("create JSON report failed"))
		} else {
			if err := reporting.WriteJSON(file, result); err != nil {
				reportErrors = append(reportErrors, errors.New("write JSON report failed"))
			}
			if err := file.Close(); err != nil {
				reportErrors = append(reportErrors, errors.New("close JSON report failed"))
			}
		}
	}
	if junitPath != "" {
		file, err := os.Create(junitPath)
		if err != nil {
			reportErrors = append(reportErrors, errors.New("create JUnit report failed"))
		} else {
			if err := reporting.WriteJUnit(file, result); err != nil {
				reportErrors = append(reportErrors, errors.New("write JUnit report failed"))
			}
			if err := file.Close(); err != nil {
				reportErrors = append(reportErrors, errors.New("close JUnit report failed"))
			}
		}
	}
	return errors.Join(reportErrors...)
}

func sortedKeys(values map[string]string) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func newHTTPClient(value profile.Profile) *http.Client {
	return &http.Client{Timeout: value.HTTP.RequestTimeout}
}

func newTokenProvider(value profile.Profile, httpClient *http.Client) *auth.Client {
	return auth.NewClient(auth.Config{
		TokenURL:     value.Auth.TokenURL,
		ClientID:     value.Auth.ClientID,
		ClientSecret: value.Auth.ClientSecret,
		Scopes:       value.Auth.Scopes,
		RefreshSkew:  value.Auth.RefreshSkew,
	}, httpClient, nil)
}

func usage(writer io.Writer) {
	fmt.Fprintln(writer, "Usage: apiflow <command> [options]")
	fmt.Fprintln(writer, strings.Join([]string{
		"Project commands:",
		"  check",
		"  test     <project> [--env <environment>] [--scenario <file-or-stem>]",
		"  sync     <project> [--env <environment>] [--check]",
		"Low-level commands:",
		"  validate --profile <path>",
		"  inspect  --profile <path>",
		"  run      --profile <path> --scenario <path> [--cleanup <policy>]",
		"           [--json-report <path>] [--junit-report <path>]",
		"  sync     --profile <path> --output <path> [--check]",
		"  version",
	}, "\n"))
}
