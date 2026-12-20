package upstream

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"gitlab.com/gitlab-org/gitlab-runner/common"
	"gitlab.com/gitlab-org/gitlab-runner/common/spec"
	"gitlab.com/gitlab-org/gitlab-runner/shells"
)

var variableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
var imageName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/@:-]{0,511}$`)
var commitSHA = regexp.MustCompile(`^([a-fA-F0-9]{40}|[a-fA-F0-9]{64})$`)

type JobConfig struct {
	Image       string   `json:"image"`
	Repository  string   `json:"repository"`
	SHA         string   `json:"sha"`
	JobToken    string   `json:"job_token"`
	GitStrategy string   `json:"git_strategy"`
	Depth       int      `json:"depth"`
	Refspecs    []string `json:"refspecs"`
	Timeout     int      `json:"timeout"`
}

// ValidateJob limits the first execution implementation to ordinary Linux
// shell jobs in an isolated container. Unsupported features are rejected
// before dispatch so the workflow cannot silently skip their semantics.
func ValidateJob(job *spec.Job, label, gitlabURL string) (JobConfig, error) {
	if !strings.HasPrefix(label, "ubuntu-") || label == "ubuntu-slim" {
		return JobConfig{}, fmt.Errorf("unsupported_platform")
	}
	if job.Inputs.Len() > 0 || len(job.Run) > 0 || len(job.Services) > 0 || len(job.Cache) > 0 || len(job.Artifacts) > 0 || len(job.Dependencies) > 0 || len(job.Secrets) > 0 || len(job.Hooks) > 0 {
		return JobConfig{}, fmt.Errorf("unsupported_job_features")
	}
	if len(job.Image.Command) > 0 || len(job.Image.Entrypoint) > 0 || len(job.Image.PullPolicies) > 0 || job.UnsupportedOptions() != nil {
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
	if vars.Value("GIT_CHECKOUT") == "false" || vars.Value("GIT_FETCH_EXTRA_FLAGS") != "" || vars.Value("GIT_CLONE_EXTRA_FLAGS") != "" {
		return JobConfig{}, fmt.Errorf("unsupported_git_options")
	}
	if strategy := vars.Value("GIT_SUBMODULE_STRATEGY"); strategy != "" && strategy != "none" {
		return JobConfig{}, fmt.Errorf("unsupported_submodules")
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
	if image == "" {
		image = "ubuntu:24.04"
	}
	if !imageName.MatchString(image) {
		return JobConfig{}, fmt.Errorf("invalid_image")
	}
	repo, err := url.Parse(job.GitInfo.RepoURL)
	base, baseErr := url.Parse(gitlabURL)
	if err != nil || baseErr != nil || repo.Scheme != base.Scheme || !strings.EqualFold(repo.Host, base.Host) || repo.RawQuery != "" || repo.Fragment != "" || !commitSHA.MatchString(job.GitInfo.Sha) {
		return JobConfig{}, fmt.Errorf("invalid_job_repository")
	}
	repo.User = nil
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
	return JobConfig{Image: image, Repository: repo.String(), SHA: job.GitInfo.Sha, JobToken: job.Token, GitStrategy: strategy, Depth: job.GitInfo.Depth, Refspecs: job.GitInfo.Refspecs, Timeout: timeout}, nil
}

func Script(ctx context.Context, job *spec.Job, stage common.BuildStage) (string, error) {
	// Do not attach the manager's RunnerConfig, credentials or host environment
	// to this build. The generated Bash runs only in the build container.
	build := &common.Build{
		Job:     *job,
		RootDir: "/", BuildDir: "/workspace", CacheDir: "/cache",
		Runner: &common.RunnerConfig{RunnerSettings: common.RunnerSettings{Executor: "docker", Shell: "bash", DebugTraceDisabled: true}},
	}
	shell := &shells.BashShell{Shell: "bash"}
	script, err := shell.GenerateScript(ctx, stage, common.ShellScriptInfo{Shell: "bash", Build: build})
	if err == common.ErrSkipBuildStage {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("could not generate job script")
	}
	return script, nil
}
