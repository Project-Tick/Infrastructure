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
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/docker/cli/cli/config/types"
	"gitlab.com/gitlab-org/gitlab-runner/common"
	"gitlab.com/gitlab-org/gitlab-runner/common/spec"
	"gitlab.com/gitlab-org/gitlab-runner/shells"
)

var variableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
var imageName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/@:-]{0,511}$`)
var commitSHA = regexp.MustCompile(`^([a-fA-F0-9]{40}|[a-fA-F0-9]{64})$`)
var dockerUser = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*(?::[A-Za-z0-9_][A-Za-z0-9_.-]*)?$`)
var dockerPlatform = regexp.MustCompile(`^(?:linux/)?(?:amd64|x86_64|arm64|aarch64|386|i386|arm|ppc64|ppc64le|s390x|riscv64|mips64|mips64le|loong64)(?:/[a-z0-9][a-z0-9_.-]*)?$`)

type JobConfig struct {
	Workspace                string                      `json:"workspace"`
	Executor                 string                      `json:"executor"`
	Entrypoint               []string                    `json:"entrypoint"`
	PullPolicies             []string                    `json:"pull_policies"`
	Image                    string                      `json:"image"`
	ImagePlatform            string                      `json:"image_platform"`
	Privileged               bool                        `json:"privileged"`
	ImageUser                string                      `json:"image_user"`
	Repository               string                      `json:"repository"`
	ObjectFormat             string                      `json:"object_format"`
	SHA                      string                      `json:"sha"`
	JobToken                 string                      `json:"job_token"`
	GitStrategy              string                      `json:"git_strategy"`
	NativeClone              bool                        `json:"native_clone"`
	CloneFlags               []string                    `json:"clone_flags"`
	Checkout                 bool                        `json:"checkout"`
	GitLabOrigin             string                      `json:"gitlab_origin"`
	GitLabHost               string                      `json:"gitlab_host"`
	SubmoduleStrategy        string                      `json:"submodule_strategy"`
	SubmoduleDepth           int                         `json:"submodule_depth"`
	SubmodulePaths           []string                    `json:"submodule_paths"`
	SubmoduleForceHTTPS      bool                        `json:"submodule_force_https"`
	SubmoduleFlags           []string                    `json:"submodule_flags"`
	FetchFlags               []string                    `json:"fetch_flags"`
	LFSSkipSmudge            bool                        `json:"lfs_skip_smudge"`
	LFSPullFlags             []string                    `json:"lfs_pull_flags"`
	Depth                    int                         `json:"depth"`
	Refspecs                 []string                    `json:"refspecs"`
	Timeout                  int                         `json:"timeout"`
	ScriptTimeout            int                         `json:"script_timeout"`
	AfterScriptTimeout       int                         `json:"after_script_timeout"`
	AfterTimeoutExplicit     bool                        `json:"after_timeout_explicit"`
	AfterScriptIgnoreErrors  bool                        `json:"after_script_ignore_errors"`
	DebugServices            bool                        `json:"debug_services"`
	UseStepRunner            bool                        `json:"use_step_runner"`
	JobID                    int64                       `json:"job_id"`
	Artifacts                []ArtifactPlan              `json:"artifacts"`
	ArtifactDirectDownload   bool                        `json:"artifact_direct_download"`
	ArtifactDownloadAttempts int                         `json:"artifact_download_attempts"`
	Dependencies             []DependencyPlan            `json:"dependencies"`
	Caches                   []CachePlan                 `json:"caches"`
	Services                 []ServicePlan               `json:"services"`
	DockerAuth               map[string]types.AuthConfig `json:"docker_auth,omitempty"`
	CacheRequestTimeout      int                         `json:"cache_request_timeout"`
	Credentials              []spec.Credentials          `json:"credentials"`
}

// Resolve job inputs once before validating and persisting the job, so
// scripts, images, cache keys and artifacts use the same configuration.
func ExpandJobInputs(job *spec.Job) error {
	if job.Inputs.Len() == 0 {
		return nil
	}
	if err := spec.ExpandInputs(&job.Inputs, job); err != nil {
		return fmt.Errorf("job_input_interpolation_failed")
	}
	job.Inputs = spec.Inputs{}
	return nil
}

// Use GitLab's official compatibility mode for run: jobs. The worker
// installs the matching upstream step-runner binary inside the build's
// isolation boundary, while GitLab owns the job definition.
func PrepareJob(job *spec.Job) error {
	if err := ExpandJobInputs(job); err != nil {
		return err
	}
	if len(job.Run) > 0 {
		if err := job.ValidateStepsJobRequest(false); err != nil {
			return fmt.Errorf("invalid_run_steps")
		}
	}
	return nil
}

func dockerOptions(image spec.Image, vars spec.Variables) (platform, user string, err error) {
	if image.UnsupportedOptions() != nil || image.ExecutorOptions.Kubernetes.User != "" {
		return "", "", fmt.Errorf("unsupported_image_options")
	}
	options := image.ExecutorOptions.Docker.Expand(vars)
	platform, user = options.Platform, string(options.User)
	if platform != "" && !dockerPlatform.MatchString(platform) {
		return "", "", fmt.Errorf("invalid_image_platform")
	}
	if platform != "" {
		architecture, variant, hasVariant := strings.Cut(strings.TrimPrefix(platform, "linux/"), "/")
		switch architecture {
		case "x86_64":
			architecture = "amd64"
		case "aarch64":
			architecture = "arm64"
		case "i386":
			architecture = "386"
		}
		platform = "linux/" + architecture
		if hasVariant {
			platform += "/" + variant
		}
	}
	if user != "" && !dockerUser.MatchString(user) {
		return "", "", fmt.Errorf("invalid_image_user")
	}
	return platform, user, nil
}

// Source preparation runs in the trusted controller. Accept fetch and
// checkout options which cannot read arbitrary host paths or inject commands.
func safeGitFlags(raw string, defaults, switches, numeric []string) ([]string, error) {
	if raw == "" {
		return defaults, nil
	}
	if raw == "none" {
		return []string{}, nil
	}
	flags := strings.Fields(raw)
	for i := 0; i < len(flags); i++ {
		flag := flags[i]
		if slices.Contains(switches, flag) {
			continue
		}
		name, value, hasValue := strings.Cut(flag, "=")
		if !slices.Contains(numeric, name) {
			return nil, fmt.Errorf("unsupported_git_option")
		}
		if !hasValue && i+1 < len(flags) {
			i++
			value = flags[i]
		}
		if number, err := strconv.Atoi(value); err != nil || number < 1 {
			return nil, fmt.Errorf("invalid_git_option_value")
		}
	}
	return flags, nil
}

// Git LFS pull accepts repository-relative include/exclude patterns. Other
// options and alternate remotes must not reach the controller's Git client.
func safeLFSPullFlags(raw string) ([]string, error) {
	if raw == "" || raw == "none" {
		return []string{}, nil
	}
	flags := strings.Fields(raw)
	for i := 0; i < len(flags); i++ {
		name, value, hasValue := strings.Cut(flags[i], "=")
		if name != "--include" && name != "--exclude" && name != "-I" && name != "-X" {
			return nil, fmt.Errorf("unsupported_lfs_pull_option")
		}
		if !hasValue {
			if i+1 >= len(flags) || strings.HasPrefix(flags[i+1], "-") {
				return nil, fmt.Errorf("invalid_lfs_pull_option")
			}
			i++
			value = flags[i]
		}
		if strings.ContainsAny(value, "\x00\r\n") {
			return nil, fmt.Errorf("invalid_lfs_pull_option")
		}
	}
	return flags, nil
}

func stageTimeout(raw string, fallback time.Duration, jobTimeout int) (seconds int, explicit bool) {
	duration, err := time.ParseDuration(raw)
	if err != nil || duration <= 0 {
		duration = fallback
	} else {
		explicit = true
	}
	duration = min(duration, time.Duration(jobTimeout)*time.Second)
	// The worker timers operate in whole seconds. Round positive durations
	// up so a fractional second never disables an explicitly requested limit.
	return int((duration + time.Second - 1) / time.Second), explicit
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
	if job.Inputs.Len() > 0 {
		return JobConfig{}, fmt.Errorf("unresolved_job_inputs")
	}
	if len(job.Secrets) > 0 {
		return JobConfig{}, fmt.Errorf("unsupported_external_secrets")
	}
	if len(job.Hooks) > 0 {
		return JobConfig{}, fmt.Errorf("unsupported_source_hooks")
	}
	if len(job.Run) > 0 && (len(job.Steps) != 1 || job.Steps[0].Name != spec.StepNameScript || !slices.Equal(job.Steps[0].Script, spec.StepScript{"step-runner ci"}) || job.Variables.Value("STEPS") == "") {
		return JobConfig{}, fmt.Errorf("unprepared_run_steps")
	}
	if job.SuspendOptions.SuspendOnSuccess || job.SuspendOptions.SuspendOnFailure || job.SuspendOptions.RuntimeEnvironmentKey != "" {
		return JobConfig{}, fmt.Errorf("unsupported_runtime_environment_suspension")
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
	fetchFlags, err := safeGitFlags(vars.Value("GIT_FETCH_EXTRA_FLAGS"), []string{"--prune", "--quiet"},
		[]string{"--prune", "--no-prune", "--prune-tags", "--no-prune-tags", "--quiet", "-q", "--verbose", "-v", "--progress", "--no-progress", "--tags", "--no-tags", "--force", "-f", "--no-force", "--atomic", "--no-recurse-submodules", "--unshallow"},
		[]string{"--depth", "--deepen", "--jobs", "-j"})
	if err != nil {
		return JobConfig{}, err
	}
	lfsFlags, err := safeLFSPullFlags(vars.Value("GIT_LFS_PULL_FLAGS"))
	if err != nil {
		return JobConfig{}, err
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
	submoduleFlags, err := safeGitFlags(vars.Value("GIT_SUBMODULE_UPDATE_FLAGS"), []string{},
		[]string{"--remote", "--force", "-f", "--checkout", "--recursive", "--recommend-shallow", "--no-recommend-shallow", "--single-branch", "--no-single-branch", "--quiet", "-q", "--progress", "--no-fetch"},
		[]string{"--depth", "--jobs", "-j"})
	if err != nil {
		return JobConfig{}, err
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
	nativeClone := strategy == "clone" && vars.Bool("FF_USE_GIT_NATIVE_CLONE")
	cloneFlags := []string{}
	if nativeClone {
		cloneFlags, err = safeGitFlags(vars.Value("GIT_CLONE_EXTRA_FLAGS"), []string{},
			[]string{"--no-tags", "--quiet", "-q", "--verbose", "-v", "--progress", "--no-progress"},
			[]string{"--depth", "--jobs", "-j"})
		if err != nil {
			return JobConfig{}, err
		}
	}
	image := vars.ExpandValue(job.Image.Name)
	if executor == "docker" && image == "" {
		image = "ubuntu:24.04"
	}
	if executor == "docker" && !imageName.MatchString(image) {
		return JobConfig{}, fmt.Errorf("invalid_image")
	}
	platform, user, err := dockerOptions(job.Image, jobBuildFor(job, workspace, executor).GetAllVariables())
	if err != nil {
		return JobConfig{}, err
	}
	if executor != "docker" && (platform != "" || user != "") {
		return JobConfig{}, fmt.Errorf("shell_executor_does_not_accept_images_or_services")
	}
	repo, err := url.Parse(job.GitInfo.RepoURL)
	base, baseErr := url.Parse(gitlabURL)
	if err != nil || baseErr != nil || repo.Scheme != base.Scheme || !strings.EqualFold(repo.Host, base.Host) || repo.RawQuery != "" || repo.Fragment != "" || !commitSHA.MatchString(job.GitInfo.Sha) {
		return JobConfig{}, fmt.Errorf("invalid_job_repository")
	}
	repo.User = nil
	objectFormat := job.GitInfo.RepoObjectFormat
	if objectFormat == "" {
		objectFormat = "sha1"
		if len(job.GitInfo.Sha) == 64 {
			objectFormat = "sha256"
		}
	}
	if (objectFormat != "sha1" || len(job.GitInfo.Sha) != 40) && (objectFormat != "sha256" || len(job.GitInfo.Sha) != 64) {
		return JobConfig{}, fmt.Errorf("unsupported_git_object_format")
	}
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
	scriptTimeout, _ := stageTimeout(vars.Value("RUNNER_SCRIPT_TIMEOUT"), 0, timeout)
	afterTimeout, afterTimeoutExplicit := stageTimeout(vars.Value("RUNNER_AFTER_SCRIPT_TIMEOUT"), common.AfterScriptTimeout, timeout)
	afterScriptIgnoreErrors := true
	if value := vars.Value("AFTER_SCRIPT_IGNORE_ERRORS"); value != "" {
		parsed, err := strconv.ParseBool(value)
		if err == nil {
			afterScriptIgnoreErrors = parsed
		}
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
	var dockerAuth map[string]types.AuthConfig
	if raw := vars.Value("DOCKER_AUTH_CONFIG"); executor == "docker" && raw != "" {
		// Only static auth entries are passed to Docker. Job-provided credential
		// helpers and stores must never execute on the trusted workflow host.
		var config struct {
			Auths map[string]types.AuthConfig `json:"auths"`
		}
		if err := json.Unmarshal([]byte(raw), &config); err != nil {
			return JobConfig{}, fmt.Errorf("invalid_docker_auth_config")
		}
		dockerAuth = config.Auths
	}
	settings := jobBuildFor(job, workspace, executor).Settings()
	return JobConfig{
		ArtifactDirectDownload: settings.ArtifactDirectDownload, ArtifactDownloadAttempts: settings.ArtifactDownloadAttempts,
		DockerAuth: dockerAuth, CacheRequestTimeout: cacheTimeoutMinutes(settings),
		Workspace: workspace, Executor: executor, Image: image, ImagePlatform: platform, ImageUser: user,
		Repository: repo.String(), ObjectFormat: objectFormat, SHA: job.GitInfo.Sha, JobToken: job.Token,
		GitStrategy: strategy, NativeClone: nativeClone, CloneFlags: cloneFlags, Checkout: checkout,
		GitLabOrigin: strings.TrimRight(base.String(), "/"), GitLabHost: base.Hostname(),
		SubmoduleStrategy: submoduleStrategy, SubmoduleDepth: submoduleDepth, SubmodulePaths: submodulePaths,
		SubmoduleForceHTTPS: vars.Bool("GIT_SUBMODULE_FORCE_HTTPS"), SubmoduleFlags: submoduleFlags, FetchFlags: fetchFlags,
		LFSSkipSmudge: vars.Bool("GIT_LFS_SKIP_SMUDGE"), LFSPullFlags: lfsFlags, Depth: job.GitInfo.Depth, Refspecs: job.GitInfo.Refspecs,
		Timeout: timeout, ScriptTimeout: scriptTimeout, AfterScriptTimeout: afterTimeout, AfterTimeoutExplicit: afterTimeoutExplicit,
		AfterScriptIgnoreErrors: afterScriptIgnoreErrors, DebugServices: vars.Bool("CI_DEBUG_SERVICES"), UseStepRunner: len(job.Run) > 0, JobID: job.ID, Artifacts: artifacts, Caches: caches, Services: services,
		Dependencies: dependencies, Credentials: job.Credentials, Entrypoint: job.Image.Entrypoint, PullPolicies: pullPolicies,
	}, nil
}

// ApplyDockerPrivileges resolves runner-owned settings for the build and services.
// Existing service allowlists remain an opt-in when services_privileged is unset.
func (job *JobConfig) ApplyDockerPrivileges(privileged bool, servicesPrivileged *bool, images, services []string) {
	if job.Executor != "docker" {
		return
	}
	job.Privileged = privileged && matchesPrivilegedImage(job.Image, images)
	enableServices := privileged || len(services) > 0
	if servicesPrivileged != nil {
		enableServices = *servicesPrivileged
	}
	for i := range job.Services {
		job.Services[i].Privileged = enableServices && matchesPrivilegedImage(job.Services[i].Image, services)
	}
}

func matchesPrivilegedImage(image string, patterns []string) bool {
	if len(patterns) == 0 {
		return true
	}
	for _, pattern := range patterns {
		if matched, _ := doublestar.Match(pattern, image); matched {
			return true
		}
	}
	return false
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
	if len(job.Run) > 0 {
		if len(build.Steps) != 1 {
			return "", fmt.Errorf("unprepared_run_steps")
		}
		// Invoke the worker-installed binary by absolute path. A job cannot
		// accidentally select another version through an overridden PATH.
		command := "/foreman/step-runner ci"
		if executor == "windows" {
			command = "& '" + path.Join(path.Dir(Workspace(executor, id)), "scripts", "step-runner.exe") + "' ci"
		} else if executor != "docker" {
			command = path.Join(path.Dir(Workspace(executor, id)), "scripts", "step-runner") + " ci"
		}
		build.Steps = slices.Clone(build.Steps)
		build.Steps[0].Script = spec.StepScript{command}
	}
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
