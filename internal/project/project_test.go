package project

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestLoadResolvesProjectEnvironment(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "apiflow.yaml")
	if err := os.WriteFile(configPath, []byte(`
version: 1
artifacts: artifacts
projects:
  third-party-core:
    profiles: apiflow/profiles/third-party-core-{env}.yaml
    scenarios: apiflow/scenarios/third-party-core
    fixtures: generated/third-party-core-{env}.yaml
`), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	configuration, err := Load(configPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	resolved, err := configuration.Resolve("third-party-core", "rec")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	if resolved.Profile != filepath.Join(root, "apiflow", "profiles", "third-party-core-rec.yaml") {
		t.Fatalf("profile = %q", resolved.Profile)
	}
	if resolved.Scenarios != filepath.Join(root, "apiflow", "scenarios", "third-party-core") {
		t.Fatalf("scenarios = %q", resolved.Scenarios)
	}
	if resolved.Fixtures != filepath.Join(root, "generated", "third-party-core-rec.yaml") {
		t.Fatalf("fixtures = %q", resolved.Fixtures)
	}
	if resolved.Artifacts != filepath.Join(root, "artifacts", "third-party-core", "rec") {
		t.Fatalf("artifacts = %q", resolved.Artifacts)
	}
}

func TestLoadRejectsUnknownProjectConfigFields(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "apiflow.yaml")
	if err := os.WriteFile(configPath, []byte(`
version: 1
unknown: true
projects: {}
`), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	_, err := Load(configPath)
	if err == nil {
		t.Fatal("Load succeeded, want error")
	}
}

func TestConfigurationDiscoverProfilesAndScenarios(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{
		"apiflow/profiles/orders-rec.yaml",
		"apiflow/profiles/orders-local-pp.yaml",
		"apiflow/scenarios/orders/read.yaml",
		"apiflow/scenarios/orders/write.yml",
	} {
		fullPath := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(fullPath), 0o700); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(fullPath, []byte("test"), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	}
	configPath := filepath.Join(root, "apiflow.yaml")
	if err := os.WriteFile(configPath, []byte(`
version: 1
artifacts: artifacts
projects:
  orders:
    profiles: apiflow/profiles/orders-{env}.yaml
    scenarios: apiflow/scenarios/orders
`), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	configuration, err := Load(configPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	profiles, err := configuration.ProfileFiles("orders")
	if err != nil {
		t.Fatalf("ProfileFiles: %v", err)
	}
	resolved, err := configuration.Resolve("orders", "rec")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	scenarios, err := resolved.ScenarioFiles()
	if err != nil {
		t.Fatalf("ScenarioFiles: %v", err)
	}

	if len(profiles) != 2 {
		t.Fatalf("profiles = %#v", profiles)
	}
	wantScenarios := []string{
		filepath.Join(root, "apiflow", "scenarios", "orders", "read.yaml"),
		filepath.Join(root, "apiflow", "scenarios", "orders", "write.yml"),
	}
	if !reflect.DeepEqual(scenarios, wantScenarios) {
		t.Fatalf("scenarios = %#v, want %#v", scenarios, wantScenarios)
	}
}

func TestConfigurationDiscoverScenariosFromGlob(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{
		"apiflow/orders/rec.profile.yaml",
		"apiflow/orders/checkout.scenario.yaml",
		"apiflow/orders/openapi.json",
	} {
		fullPath := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(fullPath), 0o700); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(fullPath, []byte("test"), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	}
	configPath := filepath.Join(root, "apiflow.yaml")
	if err := os.WriteFile(configPath, []byte(`
version: 1
projects:
  orders:
    profiles: apiflow/orders/{env}.profile.yaml
    scenarios: apiflow/orders/*.scenario.yaml
`), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	configuration, err := Load(configPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	profiles, err := configuration.ProfileFiles("orders")
	if err != nil {
		t.Fatalf("ProfileFiles: %v", err)
	}
	resolved, err := configuration.Resolve("orders", "rec")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	scenarios, err := resolved.ScenarioFiles()
	if err != nil {
		t.Fatalf("ScenarioFiles: %v", err)
	}

	wantProfiles := []string{
		filepath.Join(root, "apiflow", "orders", "rec.profile.yaml"),
	}
	wantScenarios := []string{
		filepath.Join(root, "apiflow", "orders", "checkout.scenario.yaml"),
	}
	if !reflect.DeepEqual(profiles, wantProfiles) {
		t.Fatalf("profiles = %#v, want %#v", profiles, wantProfiles)
	}
	if !reflect.DeepEqual(scenarios, wantScenarios) {
		t.Fatalf("scenarios = %#v, want %#v", scenarios, wantScenarios)
	}
}
