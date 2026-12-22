// Copyright (C) 2026 Project Tick.
// All Rights Reserved.
//
// Unless explicitly acquired and licensed from Licensor under another
// license, the contents of this file are subject to the Reciprocal Public
// License ("RPL") Version 1.5, or subsequent versions as allowed by the RPL,
// and You may not copy or use this file in either source code or executable
// form, except in compliance with the terms and conditions of the RPL.
//
// All software distributed under the RPL is provided strictly on an "AS
// IS" basis, WITHOUT WARRANTY OF ANY KIND, EITHER EXPRESS OR IMPLIED, AND
// LICENSOR HEREBY DISCLAIMS ALL SUCH WARRANTIES, INCLUDING WITHOUT
// LIMITATION, ANY WARRANTIES OF MERCHANTABILITY, FITNESS FOR A PARTICULAR
// PURPOSE, QUIET ENJOYMENT, OR NON-INFRINGEMENT. See the RPL for specific
// language governing rights and limitations under the RPL.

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

	"github.com/bmatcuk/doublestar/v4"
	"go.yaml.in/yaml/v3"
)

type AgreementSource struct {
	Kind    string `yaml:"kind"`
	Version string `yaml:"version"`
	Ref     string `yaml:"ref"`
	Path    string `yaml:"path"`
}

type CLAPolicy struct {
	ProjectID             int64   `yaml:"project_id"`
	GroupPath             string  `yaml:"group_path"`
	BypassUserIDs         []int64 `yaml:"bypass_user_ids"`
	CorporateOrganization string  `yaml:"corporate_organization"`
	CorporateMemberIDs    []int64 `yaml:"corporate_member_ids"`
	ExternalStatusCheckID int64   `yaml:"external_status_check_id"`
}

type RunnerConfig struct {
	Token                     string   `yaml:"token"`
	Executor                  string   `yaml:"executor"`
	Tag                       string   `yaml:"tag"`
	Enabled                   bool     `yaml:"enabled"`
	SystemID                  string   `yaml:"system_id"`
	AllowedProjectIDs         []int64  `yaml:"allowed_project_ids"`
	AllowedLabels             []string `yaml:"allowed_labels"`
	DefaultLabel              string   `yaml:"default_label"`
	MaxConcurrent             int      `yaml:"max_concurrent"`
	PayloadKey                string   `yaml:"payload_key"`
	CacheDirectory            string   `yaml:"cache_directory"`
	ArtifactDirectory         string   `yaml:"artifact_directory"`
	MaxTransferBytes          int64    `yaml:"max_transfer_bytes"`
	MaxCacheBytes             int64    `yaml:"max_cache_bytes"`
	Privileged                bool     `yaml:"privileged"`
	ServicesPrivileged        *bool    `yaml:"services_privileged"`
	AllowedPrivilegedImages   []string `yaml:"allowed_privileged_images"`
	AllowedPrivilegedServices []string `yaml:"allowed_privileged_services"`
}

func (r RunnerConfig) Kind() string {
	if r.Executor == "" {
		return "docker"
	}
	return r.Executor
}

func (r RunnerConfig) RequiredTag() string {
	if r.Tag != "" {
		return r.Tag
	}
	switch r.Kind() {
	case "shell":
		return "foreman-shell"
	case "windows":
		return "foreman-win32"
	case "macos":
		return "foreman-osx"
	default:
		return "foreman"
	}
}

func (r RunnerConfig) SupportsLabel(label string) bool {
	switch r.Kind() {
	case "docker", "shell":
		return strings.HasPrefix(label, "ubuntu-") && label != "ubuntu-slim"
	case "windows":
		return strings.HasPrefix(label, "windows-")
	case "macos":
		return strings.HasPrefix(label, "macos-")
	default:
		return false
	}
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
		Policies   []CLAPolicy       `yaml:"policies"`
	} `yaml:"cla"`
	Runner  RunnerConfig   `yaml:"runner"`
	Runners []RunnerConfig `yaml:"runners"`
	Update  struct {
		Enabled     bool   `yaml:"enabled"`
		ProjectID   int64  `yaml:"project_id"`
		Ref         string `yaml:"ref"`
		Job         string `yaml:"job"`
		Mode        string `yaml:"mode"`
		BaselineSHA string `yaml:"baseline_sha"`
	} `yaml:"update"`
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
	if cfg.GitHub.OIDCAudience == "" {
		cfg.GitHub.OIDCAudience = cfg.HTTP.BaseURL
	}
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
	if cfg.Update.Mode == "" {
		cfg.Update.Mode = "rpm"
	}
	if cfg.Update.Mode != "rpm" && cfg.Update.Mode != "binary" {
		return Config{}, fmt.Errorf("update.mode must be rpm or binary")
	}
	cfg.Runner = runnerDefaults(cfg.Runner)
	if len(cfg.Runners) > 0 {
		seen := map[string]bool{}
		seenTokens := map[string]bool{}
		for i, profile := range cfg.Runners {
			if profile.CacheDirectory == "" {
				profile.CacheDirectory = cfg.Runner.CacheDirectory
			}
			if profile.ArtifactDirectory == "" {
				profile.ArtifactDirectory = cfg.Runner.ArtifactDirectory
			}
			if profile.MaxTransferBytes == 0 {
				profile.MaxTransferBytes = cfg.Runner.MaxTransferBytes
			}
			if profile.MaxCacheBytes == 0 {
				profile.MaxCacheBytes = cfg.Runner.MaxCacheBytes
			}
			profile = runnerDefaults(profile)
			if profile.PayloadKey == "" {
				profile.PayloadKey = cfg.Runner.PayloadKey
			}
			if profile.SystemID == "" || seen[profile.SystemID] {
				return Config{}, fmt.Errorf("runner profiles require unique system IDs")
			}
			seen[profile.SystemID] = true
			cfg.Runners[i] = profile
			if profile.Enabled {
				if profile.Token == "" || seenTokens[profile.Token] {
					return Config{}, fmt.Errorf("enabled runner profiles require distinct authentication tokens")
				}
				seenTokens[profile.Token] = true
				if err := cfg.WithRunner(profile).ValidateRunner(); err != nil {
					return Config{}, err
				}
			}
		}
	} else if cfg.Runner.Enabled {
		if err := cfg.ValidateRunner(); err != nil {
			return Config{}, err
		}
	}
	return cfg, nil
}

func runnerDefaults(r RunnerConfig) RunnerConfig {
	r.Tag = r.RequiredTag()
	if r.CacheDirectory == "" {
		r.CacheDirectory = "/var/lib/foreman/cache"
	}
	if r.ArtifactDirectory == "" {
		r.ArtifactDirectory = "/var/lib/foreman/artifacts"
	}
	if r.MaxTransferBytes == 0 {
		r.MaxTransferBytes = 512 << 20
	}
	if r.MaxCacheBytes == 0 {
		r.MaxCacheBytes = 4 << 30
	}
	return r
}

func (cfg Config) RunnerProfiles() []RunnerConfig {
	if len(cfg.Runners) > 0 {
		return cfg.Runners
	}
	profile := cfg.Runner
	if profile.Token == "" {
		profile.Token = cfg.GitLab.RunnerToken
	}
	return []RunnerConfig{profile}
}

func (cfg Config) EnabledRunners() []RunnerConfig {
	profiles := slices.Clone(cfg.RunnerProfiles())
	return slices.DeleteFunc(profiles, func(r RunnerConfig) bool { return !r.Enabled })
}

func (cfg Config) WithRunner(profile RunnerConfig) Config {
	cfg.Runner = profile
	cfg.GitLab.RunnerToken = profile.Token
	return cfg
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
	if !slices.Contains(cfg.Runner.AllowedLabels, cfg.Runner.DefaultLabel) || cfg.Runner.DefaultLabel == "" {
		return fmt.Errorf("runner label allowlist and an allowed default label are required")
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
		if !cfg.Runner.SupportsLabel(label) && !(label == "ubuntu-slim" && (cfg.Runner.Kind() == "docker" || cfg.Runner.Kind() == "shell")) {
			return fmt.Errorf("runner label does not match executor platform")
		}
	}
	if cfg.Runner.Kind() != "docker" && (cfg.Runner.Privileged || cfg.Runner.ServicesPrivileged != nil || len(cfg.Runner.AllowedPrivilegedImages) != 0 || len(cfg.Runner.AllowedPrivilegedServices) != 0) {
		return fmt.Errorf("privileged mode requires a Docker runner")
	}
	for _, pattern := range slices.Concat(cfg.Runner.AllowedPrivilegedImages, cfg.Runner.AllowedPrivilegedServices) {
		if pattern == "" || !doublestar.ValidatePattern(pattern) {
			return fmt.Errorf("invalid privileged image pattern")
		}
	}
	if cfg.Runner.MaxTransferBytes < 1 || cfg.Runner.MaxCacheBytes < cfg.Runner.MaxTransferBytes {
		return fmt.Errorf("invalid runner storage limits")
	}
	if !cfg.Runner.SupportsLabel(cfg.Runner.DefaultLabel) {
		return fmt.Errorf("default runner label is unsupported for executor")
	}
	return nil
}

func (cfg Config) ValidateRunnerIdentity() error {
	if (cfg.Runner.Token == "" && cfg.GitLab.RunnerToken == "") || !regexp.MustCompile(`^[sm]_[a-zA-Z0-9]{1,62}$`).MatchString(cfg.Runner.SystemID) {
		return fmt.Errorf("gitlab.runner_token and a stable runner.system_id are required")
	}
	return nil
}
