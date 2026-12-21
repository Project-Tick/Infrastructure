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
	"context"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gitlab.com/gitlab-org/gitlab-runner/common"
	"gitlab.com/gitlab-org/gitlab-runner/common/spec"
	"gitlab.com/gitlab-org/gitlab-runner/shells"
)

var variableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
var imageName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/@:-]{0,511}$`)
var commitSHA = regexp.MustCompile(`^([a-fA-F0-9]{40}|[a-fA-F0-9]{64})$`)

type JobConfig struct {
	Workspace           string             `json:"workspace"`
	Executor            string             `json:"executor"`
	Entrypoint          []string           `json:"entrypoint"`
	PullPolicies        []string           `json:"pull_policies"`
	Image               string             `json:"image"`
	Repository          string             `json:"repository"`
	SHA                 string             `json:"sha"`
	JobToken            string             `json:"job_token"`
	GitStrategy         string             `json:"git_strategy"`
	Checkout            bool               `json:"checkout"`
	GitLabOrigin        string             `json:"gitlab_origin"`
	GitLabHost          string             `json:"gitlab_host"`
	SubmoduleStrategy   string             `json:"submodule_strategy"`
	SubmoduleDepth      int                `json:"submodule_depth"`
	SubmodulePaths      []string           `json:"submodule_paths"`
	SubmoduleForceHTTPS bool               `json:"submodule_force_https"`
	LFSSkipSmudge       bool               `json:"lfs_skip_smudge"`
	Depth               int                `json:"depth"`
	Refspecs            []string           `json:"refspecs"`
	Timeout             int                `json:"timeout"`
	JobID               int64              `json:"job_id"`
	Artifacts           []ArtifactPlan     `json:"artifacts"`
	Dependencies        []DependencyPlan   `json:"dependencies"`
	Caches              []CachePlan        `json:"caches"`
	Services            []ServicePlan      `json:"services"`
	Credentials         []spec.Credentials `json:"credentials"`
}

// Workspace is the absolute build directory used by the remote executor.
func Workspace(executor, id string) string {
	if executor == "docker" || executor == "" {
		return "/workspace"
	}
	prefix := "/tmp/foreman-job-"
	if executor == "windows" {
		prefix = "C:/foreman-job-"
	}
	return prefix + id + "/workspace"
}

func ValidateJob(job *spec.Job, label, gitlabURL string) (JobConfig, error) {
	return ValidateForExecutor(job, label, gitlabURL, "docker", "")
}

func ValidateForExecutor(job *spec.Job, label, gitlabURL, executor, id string) (JobConfig, error) {
	switch executor {
	case "docker", "shell":
		if !strings.HasPrefix(label, "ubuntu-") || label == "ubuntu-slim" {
			return JobConfig{}, fmt.Errorf("unsupported_platform")
		}
	case "windows":
		if !strings.HasPrefix(label, "windows-") {
			return JobConfig{}, fmt.Errorf("unsupported_platform")
		}
	case "macos":
		if !strings.HasPrefix(label, "macos-") {
			return JobConfig{}, fmt.Errorf("unsupported_platform")
		}
	default:
		return JobConfig{}, fmt.Errorf("unsupported_executor")
	}
	if executor != "docker" && (job.Image.Name != "" || len(job.Services) > 0) {
		return JobConfig{}, fmt.Errorf("shell_executor_does_not_accept_images_or_services")
	}
	workspace := Workspace(executor, id)
	if job.Inputs.Len() > 0 || len(job.Run) > 0 || len(job.Secrets) > 0 || len(job.Hooks) > 0 {
		return JobConfig{}, fmt.Errorf("unsupported_job_features")
	}
	if len(job.Image.Command) > 0 || job.UnsupportedOptions() != nil {
		return JobConfig{}, fmt.Errorf("unsupported_image_options")
	}
	for _, step := range job.Steps {
		if step.Name != spec.StepNameScript && step.Name != spec.StepNameAfterScript {
			return JobConfig{}, fmt.Errorf("unsupported_job_step")
		}
	}
	for _, variable := range job.Variables {
		if !variableName.MatchString(variable.Key) || strings.IndexByte(variable.Value, 0) >= 0 {
			return JobConfig{}, fmt.Errorf("invalid_job_variable")
		}
	}
	vars := job.Variables.Expand()
	if vars.Value("GIT_FETCH_EXTRA_FLAGS") != "" || vars.Value("GIT_CLONE_EXTRA_FLAGS") != "" {
		return JobConfig{}, fmt.Errorf("unsupported_git_options")
	}
	submoduleStrategy := vars.Value("GIT_SUBMODULE_STRATEGY")
	switch submoduleStrategy {
	case "", "none":
		submoduleStrategy = "none"
	case "normal", "recursive":
	default:
		return JobConfig{}, fmt.Errorf("invalid_submodule_strategy")
	}
	// The hosted controller performs source preparation. Restrict extra
	// Git arguments to functionality that cannot execute arbitrary host commands.
	if vars.Value("GIT_SUBMODULE_UPDATE_FLAGS") != "" && vars.Value("GIT_SUBMODULE_UPDATE_FLAGS") != "none" {
		return JobConfig{}, fmt.Errorf("unsupported_submodule_update_flags")
	}
	submoduleDepth := job.GitInfo.Depth
	if value := vars.Value("GIT_SUBMODULE_DEPTH"); value != "" {
		var err error
		submoduleDepth, err = strconv.Atoi(value)
		if err != nil || submoduleDepth < 0 {
			return JobConfig{}, fmt.Errorf("invalid_submodule_depth")
		}
	}
	submodulePaths, err := jobBuildFor(job, workspace, executor).GetSubmodulePaths()
	if err != nil {
		return JobConfig{}, fmt.Errorf("invalid_submodule_paths")
	}
	checkout := !strings.EqualFold(vars.Value("GIT_CHECKOUT"), "false")
	if !checkout {
		submoduleStrategy = "none"
	}
	strategy := vars.Value("GIT_STRATEGY")
	if strategy == "" {
		strategy = "fetch"
	}
	switch strategy {
	case "fetch", "clone", "none", "empty":
	default:
		return JobConfig{}, fmt.Errorf("unsupported_git_strategy")
	}
	image := vars.ExpandValue(job.Image.Name)
	if executor == "docker" && image == "" {
		image = "ubuntu:24.04"
	}
	if executor == "docker" && !imageName.MatchString(image) {
		return JobConfig{}, fmt.Errorf("invalid_image")
	}
	repo, err := url.Parse(job.GitInfo.RepoURL)
	base, baseErr := url.Parse(gitlabURL)
	if err != nil || baseErr != nil || repo.Scheme != base.Scheme || !strings.EqualFold(repo.Host, base.Host) || repo.RawQuery != "" || repo.Fragment != "" || !commitSHA.MatchString(job.GitInfo.Sha) {
		return JobConfig{}, fmt.Errorf("invalid_job_repository")
	}
	repo.User = nil
	if strategy == "none" || strategy == "empty" {
		submoduleStrategy = "none"
		checkout = false
	}
	for _, ref := range job.GitInfo.Refspecs {
		if strings.HasPrefix(ref, "-") || strings.ContainsAny(ref, "\r\n\x00") {
			return JobConfig{}, fmt.Errorf("invalid_refspec")
		}
	}
	timeout := job.RunnerInfo.Timeout
	if timeout <= 0 {
		timeout = 3600
	}
	if timeout > 21600 {
		timeout = 21600
	}
	pullPolicies, err := normalizePullPolicies(job.Image.PullPolicies)
	if err != nil {
		return JobConfig{}, err
	}
	artifacts, err := ArtifactPlansFor(job, workspace, executor)
	if err != nil {
		return JobConfig{}, err
	}
	caches, err := CachePlansFor(job, workspace, executor)
	if err != nil {
		return JobConfig{}, err
	}
	services, err := ServicePlans(job)
	if err != nil {
		return JobConfig{}, err
	}
	dependencies := make([]DependencyPlan, 0, len(job.Dependencies))
	for _, dep := range job.Dependencies {
		if dep.ArtifactsFile.Filename != "" {
			if dep.ID <= 0 || dep.Token == "" {
				return JobConfig{}, fmt.Errorf("invalid artifact dependency")
			}
			dependencies = append(dependencies, DependencyPlan{ID: dep.ID})
		}
	}
	return JobConfig{Workspace: workspace, Executor: executor, Image: image, Repository: repo.String(), SHA: job.GitInfo.Sha, JobToken: job.Token, GitStrategy: strategy, Checkout: checkout, GitLabOrigin: strings.TrimRight(base.String(), "/"), GitLabHost: base.Hostname(), SubmoduleStrategy: submoduleStrategy, SubmoduleDepth: submoduleDepth, SubmodulePaths: submodulePaths, SubmoduleForceHTTPS: vars.Bool("GIT_SUBMODULE_FORCE_HTTPS"), LFSSkipSmudge: vars.Bool("GIT_LFS_SKIP_SMUDGE"), Depth: job.GitInfo.Depth, Refspecs: job.GitInfo.Refspecs, Timeout: timeout, JobID: job.ID, Artifacts: artifacts, Caches: caches, Services: services, Dependencies: dependencies, Credentials: job.Credentials, Entrypoint: job.Image.Entrypoint, PullPolicies: pullPolicies}, nil
}

// AllowPrivilegedServices applies the administrator's explicit image allowlist
// to the requested services. The build container remains unprivileged.
func (job *JobConfig) AllowPrivilegedServices(patterns []string) {
	if job.Executor != "docker" {
		return
	}
	for i := range job.Services {
		for _, pattern := range patterns {
			matched, _ := path.Match(pattern, job.Services[i].Image)
			if matched {
				job.Services[i].Privileged = true
				break
			}
		}
	}
}

func Script(ctx context.Context, job *spec.Job, stage common.BuildStage) (string, error) {
	return ScriptWithStatus(ctx, job, stage, "")
}

func ScriptWithStatus(ctx context.Context, job *spec.Job, stage common.BuildStage, status string) (string, error) {
	return ScriptForExecutor(ctx, job, stage, status, "docker", "")
}

func ScriptForExecutor(ctx context.Context, job *spec.Job, stage common.BuildStage, status, executor, id string) (string, error) {
	// Do not attach the manager's RunnerConfig, credentials or host environment
	// to this build. The generated script runs under the isolated build identity.
	build := jobBuildFor(job, Workspace(executor, id), executor)
	if stage == common.BuildStageAfterScript && status != "" {
		build.Variables = append(slices.Clone(build.Variables), spec.Variable{Key: "CI_JOB_STATUS", Value: status, Raw: true})
	}
	var shell common.Shell = &shells.BashShell{Shell: "bash"}
	if executor == "windows" {
		shell = &shells.PowerShell{Shell: "pwsh", EOL: "\r\n"}
	}
	script, err := shell.GenerateScript(ctx, stage, common.ShellScriptInfo{Shell: shell.GetName(), Build: build})
	if err == common.ErrSkipBuildStage {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("could not generate job script")
	}
	return script, nil
}
