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

// Package upstream adapts the GitLab Runner v19.7.0 coordinator client.
package upstream

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"gitlab.com/gitlab-org/gitlab-runner/common"
	"gitlab.com/gitlab-org/gitlab-runner/common/spec"
	"gitlab.com/gitlab-org/gitlab-runner/executors"
	"gitlab.com/gitlab-org/gitlab-runner/network"
)

const Version = "19.7.0"

type Coordinator struct {
	client         *network.GitLabClient
	transferClient *network.GitLabClient
	config         common.RunnerConfig
	apiToken       string
	statusClient   *http.Client
}

func New(baseURL, token, systemID, apiToken string) *Coordinator {
	return NewForExecutor(baseURL, token, systemID, apiToken, "docker")
}

func NewForExecutor(baseURL, token, systemID, apiToken, executor string) *Coordinator {
	timeout := 75 * time.Second
	headerTimeout := 65 * time.Second
	transferTimeout := 10 * time.Minute
	runnerExecutor, shell := "shell", "bash"
	if executor == "docker" {
		runnerExecutor = "docker"
	}
	if executor == "windows" {
		shell = "pwsh"
	}
	return &Coordinator{
		transferClient: network.NewGitLabClient(network.WithHttpClientOptions(network.HttpClientOptions{Timeout: &transferTimeout, ResponseHeaderTimeout: &transferTimeout})),
		apiToken:       apiToken, statusClient: &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		client: network.NewGitLabClient(network.WithExecutorProviderFunc(func(string) common.ExecutorProvider {
			return executors.DefaultExecutorProvider{FeaturesUpdater: func(f *common.FeaturesInfo) {
				f.Variables = true
				f.Artifacts = true
				f.Cache = true
				f.FallbackCacheKeys = true
				f.UploadMultipleArtifacts = true
				f.UploadRawArtifacts = true
				f.ArtifactsExclude = true
				f.MultiBuildSteps = true
				f.Refspecs = true
				f.Masking = true
				f.RawVariables = true
				f.Image = executor == "docker"
				f.Services = executor == "docker"
				f.ServiceVariables = executor == "docker"
				f.ServiceMultipleAliases = executor == "docker"
				f.ImageExecutorOpts = executor == "docker"
				f.ServiceExecutorOpts = executor == "docker"
				f.ReturnExitCode = true
				f.JobInputs = true
				f.CancelGracefully = false
				f.TraceReset = false
			}}
		}), network.WithHttpClientOptions(network.HttpClientOptions{
			Timeout: &timeout, ResponseHeaderTimeout: &headerTimeout,
		})),
		config: common.RunnerConfig{
			Name: "Foreman " + executor, SystemID: systemID,
			RunnerCredentials: common.RunnerCredentials{
				URL: baseURL, Token: token,
			},
			RunnerSettings: common.RunnerSettings{
				Executor: runnerExecutor, Shell: shell, DebugTraceDisabled: true,
			},
		},
	}
}

// SetVersion identifies the manager and the upstream protocol version.
func SetVersion() {
	common.AppVersion.Name = "foreman"
	common.AppVersion.Version = Version
	common.AppVersion.Revision = "9436a8e29771"
}

func (c *Coordinator) Verify(ctx context.Context) (int64, error) {
	response, err := c.client.VerifyRunner(ctx, c.config, c.config.SystemID)
	if err != nil || response == nil || response.ID <= 0 {
		return 0, fmt.Errorf("GitLab runner verification failed")
	}
	c.config.ID = response.ID
	if response.Token != "" && response.Token != c.config.Token {
		return 0, fmt.Errorf("GitLab returned a different runner authentication token; update runner credentials")
	}
	return response.ID, nil
}

func (c *Coordinator) Request(ctx context.Context) (*spec.Job, error) {
	job, healthy := c.client.RequestJob(ctx, c.config, nil)
	if !healthy {
		return nil, fmt.Errorf("GitLab job request failed")
	}
	return job, nil
}

func (c *Coordinator) Update(job *spec.Job, state common.JobState, reason spec.JobFailureReason, exit int) common.UpdateJobResult {
	return c.client.UpdateJob(c.config, c.credentials(job), common.UpdateJobInfo{
		ID: job.ID, State: state, FailureReason: reason, ExitCode: exit,
	})
}

func (c *Coordinator) Finish(job *spec.Job, state common.JobState, reason spec.JobFailureReason, exit int, trace common.JobTraceOutput) common.UpdateJobResult {
	return c.client.UpdateJob(c.config, c.credentials(job), common.UpdateJobInfo{
		ID: job.ID, State: state, FailureReason: reason, ExitCode: exit, Output: trace,
	})
}

func (c *Coordinator) PatchTrace(job *spec.Job, body []byte, offset int) common.PatchTraceResult {
	return c.client.PatchTrace(c.config, c.credentials(job), body, offset, false)
}

func (c *Coordinator) credentials(job *spec.Job) *common.JobCredentials {
	return &common.JobCredentials{
		ID: job.ID, JobURL: job.JobURL(), Token: job.Token,
		URL: c.config.URL, JobScopedRunnerToken: job.JobScopedRunnerToken,
	}
}

// JobStatus reconciles ambiguous coordinator updates using the GitLab API.
func (c *Coordinator) JobStatus(ctx context.Context, job *spec.Job) (string, error) {
	if c.apiToken == "" {
		return "", fmt.Errorf("GitLab API token is not configured")
	}
	endpoint := fmt.Sprintf("%s/api/v4/projects/%d/jobs/%d", c.config.URL, job.JobInfo.ProjectID, job.ID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", fmt.Errorf("invalid GitLab status request")
	}
	req.Header.Set("PRIVATE-TOKEN", c.apiToken)
	resp, err := c.statusClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("GitLab job status unavailable")
	}
	defer resp.Body.Close()
	var result struct {
		Status string `json:"status"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result) != nil {
		return "", fmt.Errorf("GitLab job status unavailable")
	}
	return result.Status, nil
}
