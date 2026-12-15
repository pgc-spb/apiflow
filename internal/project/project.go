package project

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

const defaultArtifacts = "artifacts"

var scenarioFileNamePattern = regexp.MustCompile(`^[0-9]{3}-[a-z][A-Za-z0-9]*\.scenario\.yaml$`)

// Configuration describes API projects owned by a consumer repository.
type Configuration struct {
	Version   int                `yaml:"version"`
	Artifacts string             `yaml:"artifacts"`
	Projects  map[string]Project `yaml:"projects"`

	root string
}

// Project maps an environment name to profiles, scenarios, and managed fixtures.
type Project struct {
	Profiles  string `yaml:"profiles"`
	Scenarios string `yaml:"scenarios"`
	Fixtures  string `yaml:"fixtures,omitempty"`
}

// Resolved contains absolute paths for one project environment.
type Resolved struct {
	Profile   string
	Scenarios string
	Fixtures  string
	Artifacts string
}

// Load strictly reads an apiflow.yaml project file.
func Load(path string) (Configuration, error) {
	file, err := os.Open(path)
	if err != nil {
		return Configuration{}, fmt.Errorf("open project config: %w", err)
	}
	defer file.Close()

	var configuration Configuration
	decoder := yaml.NewDecoder(file)
	decoder.KnownFields(true)
	if err := decoder.Decode(&configuration); err != nil {
		return Configuration{}, fmt.Errorf("decode project config: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return Configuration{}, errors.New("decode project config: multiple YAML documents are not supported")
		}
		return Configuration{}, fmt.Errorf("decode project config: %w", err)
	}
	if configuration.Version != 1 {
		return Configuration{}, errors.New("project config version must be 1")
	}
	if len(configuration.Projects) == 0 {
		return Configuration{}, errors.New("project config must define at least one project")
	}
	if configuration.Artifacts == "" {
		configuration.Artifacts = defaultArtifacts
	}
	configuration.root, err = filepath.Abs(filepath.Dir(path))
	if err != nil {
		return Configuration{}, errors.New("resolve project config directory failed")
	}
	for name, item := range configuration.Projects {
		if strings.TrimSpace(name) == "" {
			return Configuration{}, errors.New("project name cannot be empty")
		}
		if strings.TrimSpace(item.Profiles) == "" {
			return Configuration{}, fmt.Errorf("project %q profiles are required", name)
		}
		if item.Scenarios == "" {
			return Configuration{}, fmt.Errorf("project %q scenarios are required", name)
		}
	}
	return configuration, nil
}

// Resolve expands one environment and anchors paths to the project root.
func (configuration Configuration) Resolve(projectName, environment string) (Resolved, error) {
	item, ok := configuration.Projects[projectName]
	if !ok {
		return Resolved{}, fmt.Errorf("project %q is not defined", projectName)
	}
	requiresEnvironment := strings.Contains(item.Profiles, "{env}")
	if requiresEnvironment && strings.TrimSpace(environment) == "" {
		return Resolved{}, errors.New("environment is required")
	}
	if !requiresEnvironment && strings.TrimSpace(environment) != "" {
		return Resolved{}, fmt.Errorf("project %q uses a default profile and does not accept an environment", projectName)
	}
	profile := strings.ReplaceAll(item.Profiles, "{env}", environment)
	fixtures := strings.ReplaceAll(item.Fixtures, "{env}", environment)
	artifactPath := filepath.Join(configuration.Artifacts, projectName)
	if environment != "" {
		artifactPath = filepath.Join(artifactPath, environment)
	}
	return Resolved{
		Profile:   configuration.path(profile),
		Scenarios: configuration.path(item.Scenarios),
		Fixtures:  configuration.path(fixtures),
		Artifacts: configuration.path(artifactPath),
	}, nil
}

// RequiresEnvironment reports whether profile selection depends on an environment.
func (configuration Configuration) RequiresEnvironment(projectName string) bool {
	item := configuration.Projects[projectName]
	return strings.Contains(item.Profiles, "{env}")
}

// ProfileFiles discovers every environment profile for one project.
func (configuration Configuration) ProfileFiles(projectName string) ([]string, error) {
	item, ok := configuration.Projects[projectName]
	if !ok {
		return nil, fmt.Errorf("project %q is not defined", projectName)
	}
	pattern := configuration.path(strings.ReplaceAll(item.Profiles, "{env}", "*"))
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return nil, fmt.Errorf("discover profiles for %q: %w", projectName, err)
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("project %q has no matching profiles", projectName)
	}
	sort.Strings(matches)
	return matches, nil
}

// ProjectNames returns project names in deterministic order.
func (configuration Configuration) ProjectNames() []string {
	names := make([]string, 0, len(configuration.Projects))
	for name := range configuration.Projects {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// ScenarioFiles discovers YAML scenarios in deterministic order.
func (resolved Resolved) ScenarioFiles() ([]string, error) {
	matches := make([]string, 0)
	if containsGlob(resolved.Scenarios) {
		paths, err := filepath.Glob(resolved.Scenarios)
		if err != nil {
			return nil, fmt.Errorf("discover scenarios: %w", err)
		}
		for _, path := range paths {
			info, err := os.Stat(path)
			if err != nil {
				return nil, fmt.Errorf("inspect scenario path: %w", err)
			}
			if info.IsDir() {
				continue
			}
			extension := strings.ToLower(filepath.Ext(path))
			if extension == ".yaml" || extension == ".yml" {
				if !scenarioFileNamePattern.MatchString(filepath.Base(path)) {
					return nil, fmt.Errorf("scenario filename %q must match NNN-camelCase.scenario.yaml", filepath.Base(path))
				}
				matches = append(matches, path)
			}
		}
	} else {
		entries, err := os.ReadDir(resolved.Scenarios)
		if err != nil {
			return nil, fmt.Errorf("read scenarios directory: %w", err)
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			extension := strings.ToLower(filepath.Ext(entry.Name()))
			if extension == ".yaml" || extension == ".yml" {
				if !scenarioFileNamePattern.MatchString(entry.Name()) {
					return nil, fmt.Errorf("scenario filename %q must match NNN-camelCase.scenario.yaml", entry.Name())
				}
				matches = append(matches, filepath.Join(resolved.Scenarios, entry.Name()))
			}
		}
	}
	if len(matches) == 0 {
		return nil, errors.New("project has no YAML scenarios")
	}
	sort.Strings(matches)
	return matches, nil
}

func containsGlob(path string) bool {
	return strings.ContainsAny(path, "*?[")
}

func (configuration Configuration) path(value string) string {
	if value == "" {
		return ""
	}
	if filepath.IsAbs(value) {
		return filepath.Clean(value)
	}
	return filepath.Clean(filepath.Join(configuration.root, filepath.FromSlash(value)))
}
