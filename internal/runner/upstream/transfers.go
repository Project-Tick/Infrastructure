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

package upstream

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	"gitlab.com/gitlab-org/gitlab-runner/common"
	"gitlab.com/gitlab-org/gitlab-runner/common/spec"
	"gitlab.com/gitlab-org/gitlab-runner/helpers/container/services"
)

type ArtifactPlan struct {
	Index            int      `json:"index"`
	Paths            []string `json:"paths"`
	Exclude          []string `json:"exclude"`
	Untracked        bool     `json:"untracked"`
	Name             string   `json:"name"`
	ExpireIn         string   `json:"expire_in"`
	Format           string   `json:"format"`
	CompressionLevel string   `json:"compression_level"`
	Type             string   `json:"type"`
	OnSuccess        bool     `json:"on_success"`
	OnFailure        bool     `json:"on_failure"`
}

type DependencyPlan struct {
	ID int64 `json:"id"`
}

type CachePlan struct {
	Index             int      `json:"index"`
	Paths             []string `json:"paths"`
	Untracked         bool     `json:"untracked"`
	Pull              bool     `json:"pull"`
	Push              bool     `json:"push"`
	OnSuccess         bool     `json:"on_success"`
	OnFailure         bool     `json:"on_failure"`
	Alternates        int      `json:"alternates"`
	CompressionFormat string   `json:"compression_format"`
	CompressionLevel  string   `json:"compression_level"`
	keys              []string
}

type ServicePlan struct {
	PullPolicies []string `json:"pull_policies"`
	Image        string   `json:"image"`
	Platform     string   `json:"platform"`
	User         string   `json:"user"`
	HealthPort   int      `json:"health_port"`
	Aliases      []string `json:"aliases"`
	Entrypoint   []string `json:"entrypoint"`
	Command      []string `json:"command"`
	Env          []string `json:"env"`
	Privileged   bool     `json:"privileged"`
}

func jobBuild(job *spec.Job) *common.Build { return jobBuildFor(job, "/workspace", "docker") }

func jobBuildFor(job *spec.Job, workspace, executor string) *common.Build {
	root := path.Dir(workspace)
	shell, runnerExecutor := "bash", "shell"
	if executor == "docker" {
		runnerExecutor = "docker"
	}
	if executor == "windows" {
		shell = "pwsh"
	}
	return &common.Build{
		Job: *job, ExecutorFeatures: common.FeaturesInfo{Shared: executor != "docker"}, RootDir: root, BuildDir: workspace, CacheDir: root + "/cache",
		Runner: &common.RunnerConfig{RunnerSettings: common.RunnerSettings{Executor: runnerExecutor, Shell: shell, DebugTraceDisabled: true}},
	}
}

func expandPaths(vars spec.Variables, paths []string, workspace string) ([]string, error) {
	result := make([]string, 0, len(paths))
	for _, p := range paths {
		value := vars.ExpandValue(p)
		if strings.IndexByte(value, 0) >= 0 || strings.ContainsAny(value, "\r\n") || value == "" {
			return nil, fmt.Errorf("invalid archive path")
		}
		// The official helper additionally checks the archive's working-directory boundary.
		clean := path.Clean(strings.ReplaceAll(value, "\\", "/"))
		root := workspace
		if strings.HasPrefix(root, "C:/") {
			clean = strings.ToLower(clean)
			root = strings.ToLower(root)
		}
		absolute := path.IsAbs(clean) || (len(clean) > 1 && clean[1] == ':')
		if clean == ".." || strings.HasPrefix(clean, "../") || (absolute && clean != root && !strings.HasPrefix(clean, root+"/")) {
			return nil, fmt.Errorf("archive path escapes the workspace")
		}
		result = append(result, value)
	}
	return result, nil
}

func compressionLevel(value string) string {
	switch strings.ToLower(value) {
	case "fastest", "fast", "slow", "slowest":
		return strings.ToLower(value)
	default:
		return "default"
	}
}

func cacheCompressionFormat(value string) string {
	switch strings.ToLower(value) {
	case "tarzstd", "zipzstd":
		return strings.ToLower(value)
	default:
		return "zip"
	}
}

func ArtifactPlans(job *spec.Job) ([]ArtifactPlan, error) {
	return ArtifactPlansFor(job, "/workspace", "docker")
}
func ArtifactPlansFor(job *spec.Job, workspace, executor string) ([]ArtifactPlan, error) {
	vars := jobBuildFor(job, workspace, executor).GetAllVariables()
	result := make([]ArtifactPlan, 0, len(job.Artifacts))
	for i, a := range job.Artifacts {
		paths, err := expandPaths(vars, a.Paths, workspace)
		if err != nil {
			return nil, err
		}
		exclude, err := expandPaths(vars, a.Exclude, workspace)
		if err != nil {
			return nil, err
		}
		format := string(a.Format)
		if format == "" {
			format = "zip"
		}
		switch format {
		case "zip", "gzip", "raw", "zipzstd", "tarzstd":
		default:
			return nil, fmt.Errorf("unsupported artifact format")
		}
		kind := a.Type
		if kind == "" {
			kind = "archive"
		}
		name := vars.ExpandValue(a.Name)
		if name == "" {
			name = "artifacts"
		}
		result = append(result, ArtifactPlan{Index: i, Paths: paths, Exclude: exclude, Untracked: a.Untracked, Name: name, ExpireIn: vars.ExpandValue(a.ExpireIn), Format: format, CompressionLevel: compressionLevel(vars.Value("ARTIFACT_COMPRESSION_LEVEL")), Type: kind, OnSuccess: a.When.OnSuccess(), OnFailure: a.When.OnFailure()})
	}
	return result, nil
}

func CachePlans(job *spec.Job) ([]CachePlan, error) {
	return CachePlansFor(job, "/workspace", "docker")
}
func CachePlansFor(job *spec.Job, workspace, executor string) ([]CachePlan, error) {
	build := jobBuildFor(job, workspace, executor)
	vars := build.GetAllVariables()
	result := make([]CachePlan, 0, len(job.Cache))
	for i, c := range job.Cache {
		paths, err := expandPaths(vars, c.Paths, workspace)
		if err != nil {
			return nil, err
		}
		c.Policy = spec.CachePolicy(vars.ExpandValue(string(c.Policy)))
		pull, err := c.CheckPolicy(spec.CachePolicyPull)
		if err != nil {
			return nil, err
		}
		push, err := c.CheckPolicy(spec.CachePolicyPush)
		if err != nil {
			return nil, err
		}
		raw := vars.ExpandValue(c.Key)
		if raw == "" {
			raw = path.Join(job.JobInfo.Name, job.GitInfo.Ref)
		}
		keys := []string{raw}
		for _, fallback := range c.FallbackKeys {
			if key := vars.ExpandValue(fallback); key != "" {
				keys = append(keys, key)
			}
		}
		if global := vars.Value("CACHE_FALLBACK_KEY"); global != "" && !slices.Contains(keys, global) {
			keys = append(keys, global)
		}
		// Explicit project and protected-ref isolation, even when GitLab
		// sends an identical key for multiple projects.
		// Only an explicit coordinator-supplied protected flag is trusted.
		protected := job.GitInfo.Protected != nil && *job.GitInfo.Protected
		for n, key := range keys {
			sum := sha256.Sum256([]byte(fmt.Sprintf("%d:%t:%s", job.JobInfo.ProjectID, protected, key)))
			keys[n] = hex.EncodeToString(sum[:])
		}
		result = append(result, CachePlan{Index: i, Paths: paths, Untracked: c.Untracked, Pull: pull, Push: push, OnSuccess: c.When.OnSuccess(), OnFailure: c.When.OnFailure(), Alternates: len(keys) - 1, CompressionFormat: cacheCompressionFormat(vars.Value("CACHE_COMPRESSION_FORMAT")), CompressionLevel: compressionLevel(vars.Value("CACHE_COMPRESSION_LEVEL")), keys: keys})
	}
	return result, nil
}

func (c CachePlan) StorageKey(alternate int) (string, bool) {
	if alternate < 0 || alternate >= len(c.keys) {
		return "", false
	}
	return c.keys[alternate], true
}

func ServicePlans(job *spec.Job) ([]ServicePlan, error) {
	build := jobBuild(job)
	vars := build.GetAllVariables()
	plans := make([]ServicePlan, 0, len(job.Services))
	for _, image := range job.Services {
		name := vars.ExpandValue(image.Name)
		if !imageName.MatchString(name) {
			return nil, fmt.Errorf("unsupported service image")
		}
		platform, user, err := dockerOptions(image, vars)
		if err != nil {
			return nil, err
		}
		aliases := append(slices.Clone(services.SplitNameAndVersion(name).Aliases), strings.Fields(strings.ReplaceAll(vars.ExpandValue(image.Alias), ",", " "))...)
		out := make([]string, 0, len(aliases))
		for _, alias := range aliases {
			if alias == "" || strings.ContainsAny(alias, "\x00\r\n :/") {
				return nil, fmt.Errorf("invalid service alias")
			}
			if !slices.Contains(out, alias) {
				out = append(out, alias)
			}
		}
		env := make([]string, 0)
		serviceVars := build.GetServiceVariables(image)
		healthPort := 0
		if value := serviceVars.Value("HEALTHCHECK_TCP_PORT"); value != "" {
			healthPort, err = strconv.Atoi(value)
			if err != nil || healthPort < 1 || healthPort > 65535 {
				return nil, fmt.Errorf("invalid_service_healthcheck_port")
			}
		}
		for _, v := range serviceVars {
			if !variableName.MatchString(v.Key) || strings.IndexByte(v.Value, 0) >= 0 {
				return nil, fmt.Errorf("invalid service variable")
			}
			// GitLab marks only public/internal job variables as service-visible.
			if !v.File {
				env = append(env, v.Key+"="+v.Value)
			}
		}
		pull, err := normalizePullPolicies(image.PullPolicies)
		if err != nil {
			return nil, err
		}
		plans = append(plans, ServicePlan{Image: name, Platform: platform, User: user, HealthPort: healthPort, PullPolicies: pull, Aliases: out, Entrypoint: image.Entrypoint, Command: image.Command, Env: env})
	}
	return plans, nil
}

func (c *Coordinator) UploadArtifact(job *spec.Job, plan ArtifactPlan, filename, file string) (common.UploadState, error) {
	provider := common.StreamProvider{ReaderFactory: func() (io.ReadCloser, error) { return os.Open(file) }}
	state, _, err := c.transferClient.UploadRawArtifacts(*c.credentials(job), provider, common.ArtifactsOptions{
		BaseName: filename, ExpireIn: plan.ExpireIn, Type: plan.Type, Format: spec.ArtifactFormat(plan.Format),
	})
	return state, err
}

func CacheRequestTimeout(job *spec.Job, workspace, executor string) int {
	return cacheTimeoutMinutes(jobBuildFor(job, workspace, executor).Settings())
}

func cacheTimeoutMinutes(settings common.BuildSettings) int {
	if settings.CacheRequestTimeout <= 0 {
		return common.DefaultCacheRequestTimeout
	}
	// A transfer cannot outlive GitHub Actions' six-hour job limit.
	return min(settings.CacheRequestTimeout, 360)
}

func ArtifactDirectDownload(job *spec.Job, workspace, executor string) bool {
	return jobBuildFor(job, workspace, executor).Settings().ArtifactDirectDownload
}

func (c *Coordinator) DownloadArtifact(dependency spec.Dependency, dest io.WriteCloser, directDownload *bool) common.DownloadState {
	return c.transferClient.DownloadArtifacts(common.JobCredentials{ID: dependency.ID, Token: dependency.Token, URL: c.config.URL}, dest, directDownload)
}

func normalizePullPolicies(policies []spec.PullPolicy) ([]string, error) {
	if len(policies) == 0 {
		return []string{"always"}, nil
	}
	result := make([]string, 0, len(policies))
	for _, policy := range policies {
		switch string(policy) {
		case "always", "if-not-present", "never":
			result = append(result, string(policy))
		default:
			return nil, fmt.Errorf("unsupported image pull policy")
		}
	}
	return result, nil
}
