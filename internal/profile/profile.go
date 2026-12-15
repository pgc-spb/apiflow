package profile

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	defaultRequestTimeout    = 30 * time.Second
	defaultRefreshSkew       = 30 * time.Second
	defaultResponseBodyLimit = 4 * 1024 * 1024
)

var environmentReference = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// CleanupPolicy controls when scenario cleanup runs.
type CleanupPolicy string

const (
	CleanupNever     CleanupPolicy = "never"
	CleanupOnSuccess CleanupPolicy = "on-success"
	CleanupAlways    CleanupPolicy = "always"
)

// Profile contains validated runtime configuration.
type Profile struct {
	Name    string
	API     API
	Auth    Auth
	HTTP    HTTP
	Cleanup CleanupPolicy
}

// API identifies the live service and its OpenAPI document.
type API struct {
	BaseURL     string
	OpenAPIURL  string
	OpenAPIFile string
}

// Auth configures OAuth2 client credentials.
type Auth struct {
	Type         string
	TokenURL     string
	ClientID     string
	ClientSecret string
	Scopes       []string
	RefreshSkew  time.Duration
}

// HTTP controls request and response limits.
type HTTP struct {
	RequestTimeout    time.Duration
	ResponseBodyLimit int64
}

type rawProfile struct {
	Name string `yaml:"name"`
	API  struct {
		BaseURL     string `yaml:"base_url"`
		OpenAPIURL  string `yaml:"openapi_url,omitempty"`
		OpenAPIFile string `yaml:"openapi_file,omitempty"`
	} `yaml:"api"`
	Auth struct {
		Type         string   `yaml:"type"`
		TokenURL     string   `yaml:"token_url"`
		ClientID     string   `yaml:"client_id"`
		ClientSecret string   `yaml:"client_secret"`
		Scopes       []string `yaml:"scopes"`
		RefreshSkew  string   `yaml:"refresh_skew"`
	} `yaml:"auth"`
	HTTP struct {
		RequestTimeout    string `yaml:"request_timeout"`
		ResponseBodyLimit int64  `yaml:"response_body_limit"`
	} `yaml:"http"`
	Cleanup struct {
		Default CleanupPolicy `yaml:"default"`
	} `yaml:"cleanup"`
}

// LoadFile parses a profile from disk and resolves environment references.
func LoadFile(path string) (Profile, error) {
	return LoadFileWithLookup(path, os.LookupEnv)
}

// LoadFileWithLookup parses a profile and resolves paths relative to its file.
func LoadFileWithLookup(path string, lookupEnv func(string) (string, bool)) (Profile, error) {
	file, err := os.Open(path)
	if err != nil {
		return Profile{}, fmt.Errorf("open profile: %w", err)
	}
	defer file.Close()

	value, err := Parse(file, lookupEnv)
	if err != nil {
		return Profile{}, err
	}
	if value.API.OpenAPIFile != "" {
		value.API.OpenAPIFile = filepath.Clean(filepath.Join(filepath.Dir(path), value.API.OpenAPIFile))
		absolute, err := filepath.Abs(value.API.OpenAPIFile)
		if err != nil {
			return Profile{}, errors.New("resolve api.openapi_file failed")
		}
		value.API.OpenAPIFile = absolute
	}
	return value, nil
}

// Parse strictly decodes a profile and resolves ${VAR} references.
func Parse(reader io.Reader, lookupEnv func(string) (string, bool)) (Profile, error) {
	var raw rawProfile
	decoder := yaml.NewDecoder(reader)
	decoder.KnownFields(true)
	if err := decoder.Decode(&raw); err != nil {
		return Profile{}, fmt.Errorf("decode profile: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return Profile{}, errors.New("decode profile: multiple YAML documents are not supported")
		}
		return Profile{}, fmt.Errorf("decode profile: %w", err)
	}

	if lookupEnv == nil {
		lookupEnv = os.LookupEnv
	}

	profile := Profile{
		Name: raw.Name,
		API: API{
			BaseURL:     raw.API.BaseURL,
			OpenAPIURL:  raw.API.OpenAPIURL,
			OpenAPIFile: raw.API.OpenAPIFile,
		},
		Auth: Auth{
			Type:         raw.Auth.Type,
			TokenURL:     raw.Auth.TokenURL,
			ClientID:     raw.Auth.ClientID,
			ClientSecret: raw.Auth.ClientSecret,
			Scopes:       append([]string(nil), raw.Auth.Scopes...),
		},
		HTTP: HTTP{
			ResponseBodyLimit: raw.HTTP.ResponseBodyLimit,
		},
		Cleanup: raw.Cleanup.Default,
	}

	resolved, err := resolveEnvironment(profile.API.BaseURL, "api.base_url", lookupEnv)
	if err != nil {
		return Profile{}, err
	}
	profile.API.BaseURL = resolved
	resolved, err = resolveEnvironment(profile.API.OpenAPIURL, "api.openapi_url", lookupEnv)
	if err != nil {
		return Profile{}, err
	}
	profile.API.OpenAPIURL = resolved
	resolved, err = resolveEnvironment(profile.API.OpenAPIFile, "api.openapi_file", lookupEnv)
	if err != nil {
		return Profile{}, err
	}
	profile.API.OpenAPIFile = resolved
	if profile.API.OpenAPIURL == "" && profile.API.OpenAPIFile == "" {
		profile.API.OpenAPIFile = "openapi.json"
	}

	resolved, err = resolveEnvironment(profile.Auth.TokenURL, "auth.token_url", lookupEnv)
	if err != nil {
		return Profile{}, err
	}
	profile.Auth.TokenURL = resolved
	resolved, err = resolveEnvironment(profile.Auth.ClientID, "auth.client_id", lookupEnv)
	if err != nil {
		return Profile{}, err
	}
	profile.Auth.ClientID = resolved
	resolved, err = resolveEnvironment(profile.Auth.ClientSecret, "auth.client_secret", lookupEnv)
	if err != nil {
		return Profile{}, err
	}
	profile.Auth.ClientSecret = resolved

	profile.Auth.RefreshSkew, err = parseDuration(raw.Auth.RefreshSkew, defaultRefreshSkew, "auth.refresh_skew")
	if err != nil {
		return Profile{}, err
	}
	profile.HTTP.RequestTimeout, err = parseDuration(raw.HTTP.RequestTimeout, defaultRequestTimeout, "http.request_timeout")
	if err != nil {
		return Profile{}, err
	}
	if profile.HTTP.ResponseBodyLimit == 0 {
		profile.HTTP.ResponseBodyLimit = defaultResponseBodyLimit
	}

	if err := profile.validate(); err != nil {
		return Profile{}, err
	}
	return profile, nil
}

func (profile Profile) validate() error {
	if strings.TrimSpace(profile.Name) == "" {
		return errors.New("profile.name is required")
	}
	if err := validateURL(profile.API.BaseURL, "api.base_url"); err != nil {
		return err
	}
	if profile.API.OpenAPIURL != "" && profile.API.OpenAPIFile != "" {
		return errors.New("api cannot declare both openapi_url and openapi_file")
	}
	if profile.API.OpenAPIURL != "" {
		if err := validateURL(profile.API.OpenAPIURL, "api.openapi_url"); err != nil {
			return err
		}
	}
	if profile.Auth.Type != "oauth2-client-credentials" {
		return errors.New("auth.type must be oauth2-client-credentials")
	}
	if err := validateURL(profile.Auth.TokenURL, "auth.token_url"); err != nil {
		return err
	}
	if profile.Auth.ClientID == "" {
		return errors.New("auth.client_id is required")
	}
	if profile.Auth.ClientSecret == "" {
		return errors.New("auth.client_secret is required")
	}
	if profile.Auth.RefreshSkew < 0 {
		return errors.New("auth.refresh_skew cannot be negative")
	}
	if profile.HTTP.RequestTimeout <= 0 {
		return errors.New("http.request_timeout must be positive")
	}
	if profile.HTTP.ResponseBodyLimit <= 0 {
		return errors.New("http.response_body_limit must be positive")
	}

	switch profile.Cleanup {
	case CleanupNever, CleanupOnSuccess, CleanupAlways:
		return nil
	default:
		return errors.New("cleanup.default must be never, on-success, or always")
	}
}

func resolveEnvironment(value, field string, lookup func(string) (string, bool)) (string, error) {
	missing := ""
	resolved := environmentReference.ReplaceAllStringFunc(value, func(reference string) string {
		matches := environmentReference.FindStringSubmatch(reference)
		value, ok := lookup(matches[1])
		if !ok {
			missing = matches[1]
			return reference
		}
		return value
	})
	if missing != "" {
		return "", fmt.Errorf("%s references unset environment variable %s", field, missing)
	}
	return resolved, nil
}

func parseDuration(value string, fallback time.Duration, field string) (time.Duration, error) {
	if value == "" {
		return fallback, nil
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("%s must be a Go duration", field)
	}
	return parsed, nil
}

func validateURL(value, field string) error {
	parsed, err := url.ParseRequestURI(value)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return fmt.Errorf("%s must be an absolute URL", field)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return fmt.Errorf("%s must use http or https", field)
	}
	return nil
}
