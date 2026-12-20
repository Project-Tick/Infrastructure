package config

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

type AgreementSource struct {
	Kind    string `yaml:"kind"`
	Version string `yaml:"version"`
	Ref     string `yaml:"ref"`
	Path    string `yaml:"path"`
}

type Config struct {
	HTTP struct {
		Address string `yaml:"address"`
		BaseURL string `yaml:"base_url"`
	} `yaml:"http"`
	Database struct {
		URL string `yaml:"url"`
	} `yaml:"database"`
	GitLab struct {
		BaseURL             string  `yaml:"base_url"`
		OAuthClientID       string  `yaml:"oauth_client_id"`
		OAuthClientSecret   string  `yaml:"oauth_client_secret"`
		APIToken            string  `yaml:"api_token"`
		AdminToken          string  `yaml:"admin_token"`
		AdminUserIDs        []int64 `yaml:"admin_user_ids"`
		RunnerToken         string  `yaml:"runner_token"`
		WebhookSecret       string  `yaml:"webhook_secret"`
		SystemWebhookSecret string  `yaml:"system_webhook_secret"`
		LegalRepositoryURL  string  `yaml:"legal_repository_url"`
	} `yaml:"gitlab"`
	CLA struct {
		Agreements []AgreementSource `yaml:"agreements"`
	} `yaml:"cla"`
	Runner struct {
		Enabled           bool     `yaml:"enabled"`
		SystemID          string   `yaml:"system_id"`
		AllowedProjectIDs []int64  `yaml:"allowed_project_ids"`
		AllowedLabels     []string `yaml:"allowed_labels"`
		DefaultLabel      string   `yaml:"default_label"`
		MaxConcurrent     int      `yaml:"max_concurrent"`
		PayloadKey        string   `yaml:"payload_key"`
	} `yaml:"runner"`
	GitHub struct {
		AppID               string `yaml:"app_id"`
		InstallationID      string `yaml:"installation_id"`
		PrivateKeyPath      string `yaml:"private_key_path"`
		WebhookSecret       string `yaml:"webhook_secret"`
		ActionsRepository   string `yaml:"actions_repository"`
		ActionsRepositoryID string `yaml:"actions_repository_id"`
		Workflow            string `yaml:"workflow"`
		Ref                 string `yaml:"ref"`
		OIDCAudience        string `yaml:"oidc_audience"`
	} `yaml:"github"`
}

func Load(path string) (Config, error) {
	var cfg Config
	file, err := os.Open(path)
	if err != nil {
		return cfg, err
	}
	defer file.Close()
	decoder := yaml.NewDecoder(file)
	decoder.KnownFields(true)
	if err := decoder.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("invalid YAML configuration")
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return Config{}, fmt.Errorf("configuration must contain one YAML document")
	}
	if cfg.HTTP.Address == "" {
		return Config{}, fmt.Errorf("http.address is required")
	}
	if cfg.Database.URL == "" {
		return Config{}, fmt.Errorf("database.url is required")
	}
	cfg.HTTP.BaseURL = strings.TrimRight(cfg.HTTP.BaseURL, "/")
	cfg.GitLab.BaseURL = strings.TrimRight(cfg.GitLab.BaseURL, "/")
	for name, value := range map[string]string{"http.base_url": cfg.HTTP.BaseURL, "gitlab.base_url": cfg.GitLab.BaseURL} {
		parsed, err := url.Parse(value)
		if err != nil || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Path != "" {
			return Config{}, fmt.Errorf("%s must be an HTTP(S) origin", name)
		}
		if parsed.Scheme == "http" && parsed.Hostname() != "localhost" && parsed.Hostname() != "127.0.0.1" && parsed.Hostname() != "::1" {
			return Config{}, fmt.Errorf("%s must use HTTPS outside loopback", name)
		}
	}
	if (cfg.GitLab.OAuthClientID == "") != (cfg.GitLab.OAuthClientSecret == "") {
		return Config{}, fmt.Errorf("both GitLab OAuth credentials must be configured")
	}
	if cfg.Runner.Enabled {
		if err := cfg.ValidateRunner(); err != nil {
			return Config{}, err
		}
	}
	return cfg, nil
}

func (cfg Config) ValidateRunner() error {
	if err := cfg.ValidateRunnerIdentity(); err != nil {
		return err
	}
	key, err := base64.StdEncoding.DecodeString(cfg.Runner.PayloadKey)
	if err != nil || len(key) != 32 {
		return fmt.Errorf("runner.payload_key must be a base64-encoded 32-byte key")
	}
	if cfg.Runner.MaxConcurrent < 1 || cfg.Runner.MaxConcurrent > 32 {
		return fmt.Errorf("runner.max_concurrent must be between 1 and 32")
	}
	if len(cfg.Runner.AllowedProjectIDs) == 0 || !slices.Contains(cfg.Runner.AllowedLabels, cfg.Runner.DefaultLabel) || cfg.Runner.DefaultLabel == "" {
		return fmt.Errorf("runner project and label allowlists and an allowed default label are required")
	}
	for _, id := range cfg.Runner.AllowedProjectIDs {
		if id <= 0 {
			return fmt.Errorf("runner.allowed_project_ids must contain positive IDs")
		}
	}
	for _, label := range cfg.Runner.AllowedLabels {
		if !regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`).MatchString(label) {
			return fmt.Errorf("invalid runner label")
		}
	}
	return nil
}

func (cfg Config) ValidateRunnerIdentity() error {
	if cfg.GitLab.RunnerToken == "" || !regexp.MustCompile(`^[sm]_[a-zA-Z0-9]{1,62}$`).MatchString(cfg.Runner.SystemID) {
		return fmt.Errorf("gitlab.runner_token and a stable runner.system_id are required")
	}
	return nil
}
