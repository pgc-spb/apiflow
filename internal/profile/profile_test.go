package profile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseResolvesEnvironmentAndDefaults(t *testing.T) {
	environment := map[string]string{
		"APIFLOW_CLIENT_ID":     "client-id",
		"APIFLOW_CLIENT_SECRET": "super-secret",
	}
	lookup := func(name string) (string, bool) {
		value, ok := environment[name]
		return value, ok
	}

	value, err := Parse(strings.NewReader(`
name: third-party-core-rec
api:
  base_url: https://recex-bapi.spb.eu/spb-api-thirdparty-core/api/v1
  openapi_url: https://recex-bapi.spb.eu/spb-api-thirdparty-core/api/v1/api-docs/third-party-core-api
auth:
  type: oauth2-client-credentials
  token_url: https://recex-sso.spb.eu/auth/realms/spb-api-external/protocol/openid-connect/token
  client_id: ${APIFLOW_CLIENT_ID}
  client_secret: ${APIFLOW_CLIENT_SECRET}
  scopes: [urn:spb:eu:api:thirdparty:core:read]
  refresh_skew: 1m
http:
  request_timeout: 15s
  response_body_limit: 2097152
cleanup:
  default: always
`), lookup)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	if value.Name != "third-party-core-rec" {
		t.Fatalf("name = %q", value.Name)
	}
	if value.Auth.ClientID != "client-id" || value.Auth.ClientSecret != "super-secret" {
		t.Fatalf("credentials were not resolved safely")
	}
	if value.Auth.RefreshSkew != time.Minute {
		t.Fatalf("refresh skew = %s", value.Auth.RefreshSkew)
	}
	if value.HTTP.RequestTimeout != 15*time.Second {
		t.Fatalf("request timeout = %s", value.HTTP.RequestTimeout)
	}
	if value.Cleanup != CleanupAlways {
		t.Fatalf("cleanup = %q", value.Cleanup)
	}
}

func TestParseRejectsMissingSecretWithoutEchoingValues(t *testing.T) {
	_, err := Parse(strings.NewReader(`
name: test
api:
  base_url: https://api.example.test/v1
  openapi_url: https://api.example.test/openapi.json
auth:
  type: oauth2-client-credentials
  token_url: https://auth.example.test/token
  client_id: public-client
  client_secret: ${APIFLOW_CLIENT_SECRET}
cleanup:
  default: never
`), func(string) (string, bool) { return "", false })
	if err == nil {
		t.Fatal("Parse succeeded, want error")
	}
	if strings.Contains(err.Error(), "super-secret") {
		t.Fatalf("error exposed a secret: %v", err)
	}
	if !strings.Contains(err.Error(), "APIFLOW_CLIENT_SECRET") {
		t.Fatalf("error = %v, want variable name", err)
	}
}

func TestParseRejectsUnknownFields(t *testing.T) {
	_, err := Parse(strings.NewReader(`
name: test
unexpected: true
api:
  base_url: https://api.example.test/v1
  openapi_url: https://api.example.test/openapi.json
auth:
  type: oauth2-client-credentials
  token_url: https://auth.example.test/token
  client_id: id
  client_secret: secret
cleanup:
  default: never
`), func(string) (string, bool) { return "", false })
	if err == nil || !strings.Contains(err.Error(), "field unexpected") {
		t.Fatalf("error = %v, want unknown field", err)
	}
}

func TestParseValidatesCleanupPolicyAndURLs(t *testing.T) {
	tests := []struct {
		name    string
		cleanup string
		baseURL string
		wantErr string
	}{
		{name: "cleanup", cleanup: "sometimes", baseURL: "https://api.example.test", wantErr: "cleanup.default"},
		{name: "base URL", cleanup: "never", baseURL: "not-a-url", wantErr: "base_url"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			input := strings.ReplaceAll(`
name: test
api:
  base_url: BASE_URL
  openapi_url: https://api.example.test/openapi.json
auth:
  type: oauth2-client-credentials
  token_url: https://auth.example.test/token
  client_id: id
  client_secret: secret
cleanup:
  default: CLEANUP
`, "BASE_URL", test.baseURL)
			input = strings.ReplaceAll(input, "CLEANUP", test.cleanup)

			_, err := Parse(strings.NewReader(input), func(string) (string, bool) { return "", false })
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("error = %v, want %q", err, test.wantErr)
			}
		})
	}
}

func TestParseDefaultsOpenAPIFileToConvention(t *testing.T) {
	value, err := Parse(strings.NewReader(`
name: test
api:
  base_url: https://api.example.test/v1
auth:
  type: oauth2-client-credentials
  token_url: https://auth.example.test/token
  client_id: id
  client_secret: secret
cleanup:
  default: never
`), func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if value.API.OpenAPIFile != "openapi.json" {
		t.Fatalf("openapi file = %q", value.API.OpenAPIFile)
	}
}

func TestParseRejectsOpenAPIURLAndFile(t *testing.T) {
	_, err := Parse(strings.NewReader(`
name: test
api:
  base_url: https://api.example.test/v1
  openapi_url: https://api.example.test/openapi.json
  openapi_file: openapi.json
auth:
  type: oauth2-client-credentials
  token_url: https://auth.example.test/token
  client_id: id
  client_secret: secret
cleanup:
  default: never
`), func(string) (string, bool) { return "", false })
	if err == nil || !strings.Contains(err.Error(), "cannot declare both") {
		t.Fatalf("error = %v, want mutually exclusive source error", err)
	}
}

func TestLoadFileResolvesOpenAPIFileRelativeToProfile(t *testing.T) {
	root := t.TempDir()
	profilePath := filepath.Join(root, "profiles", "test.profile.yaml")
	if err := os.MkdirAll(filepath.Dir(profilePath), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(profilePath, []byte(`
name: test
api:
  base_url: https://api.example.test/v1
  openapi_file: ../openapi.json
auth:
  type: oauth2-client-credentials
  token_url: https://auth.example.test/token
  client_id: id
  client_secret: secret
cleanup:
  default: never
`), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	value, err := LoadFile(profilePath)
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	want := filepath.Join(root, "openapi.json")
	if value.API.OpenAPIFile != want {
		t.Fatalf("openapi file = %q, want %q", value.API.OpenAPIFile, want)
	}
}
