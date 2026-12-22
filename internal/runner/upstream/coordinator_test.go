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
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"gitlab.com/gitlab-org/gitlab-runner/common"
	"gitlab.com/gitlab-org/gitlab-runner/common/spec"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/execution"
)

func TestCoordinatorProtocol(t *testing.T) {
	SetVersion()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v4/runners/verify":
			var request common.VerifyRunnerRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Token != "glrt-test" || request.SystemID != "s_test" {
				t.Error("invalid verify request")
			}
			w.Write([]byte(`{"id":7,"token":"glrt-test"}`))
		case "/api/v4/jobs/request":
			var request common.JobRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Token != "glrt-test" || request.SystemID != "s_test" {
				t.Error("invalid job request")
			}
			if !request.Info.Features.JobInputs || !request.Info.Features.ImageExecutorOpts || !request.Info.Features.ServiceExecutorOpts || !request.Info.Features.MultiBuildSteps {
				t.Error("supported execution options were not advertised")
			}
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"id":42,"token":"job-token","job_scoped_runner_token":"scoped-token","job_info":{"project_id":9,"name":"build"},"git_info":{"repo_url":"https://gitlab.example.test/project.git","sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},"runner_info":{"timeout":120},"inputs":[],"steps":[]}`))
		case "/api/v4/jobs/42":
			var body common.UpdateJobRequest
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Token != "job-token" || body.State != common.Running {
				t.Error("invalid job update")
			}
			w.WriteHeader(http.StatusOK)
		case "/api/v4/jobs/42/trace":
			if r.Header.Get("Content-Range") != "0-2" {
				t.Error("invalid trace range")
			}
			w.WriteHeader(http.StatusAccepted)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := New(server.URL, "glrt-test", "s_test", "")
	id, err := client.Verify(context.Background())
	if err != nil || id != 7 {
		t.Fatalf("verify failed: %v", err)
	}
	job, err := client.Request(context.Background())
	if err != nil || job == nil || job.ID != 42 || job.JobScopedRunnerToken != "scoped-token" {
		t.Fatalf("job request failed: %v", err)
	}
	if result := client.Update(job, common.Running, "", 0); result.State != common.UpdateSucceeded {
		t.Fatal("update failed")
	}
	if result := client.PatchTrace(job, []byte("log"), 0); result.State != common.PatchSucceeded || result.SentOffset != 3 {
		t.Fatal("trace failed")
	}
}

func TestGenerateBashScript(t *testing.T) {
	job := &spec.Job{ID: 42, Token: "job-token", JobScopedRunnerToken: "manager-only", Steps: spec.Steps{{Name: spec.StepNameScript, Script: []string{"echo hello"}}},
		Variables: spec.Variables{{Key: "CI_DEBUG_TRACE", Value: "true"}, {Key: "TEST_VARIABLE", Value: "hello"}}}
	script, err := Script(context.Background(), job, common.StepToBuildStage(job.Steps[0]))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(script, "echo hello") || !strings.Contains(script, "TEST_VARIABLE") {
		t.Fatal("missing generated commands or variables")
	}
	if strings.Contains(script, "manager-only") || strings.Contains(script, "set -o xtrace") {
		t.Fatal("unsafe generated script")
	}
}

func TestExecutorPlatforms(t *testing.T) {
	job := &spec.Job{
		ID: 42, Token: "job-token", JobScopedRunnerToken: "manager-only",
		GitInfo: spec.GitInfo{RepoURL: "https://gitlab.example.org/group/project.git", Sha: strings.Repeat("a", 40)},
		Steps:   spec.Steps{{Name: spec.StepNameScript, Script: []string{"echo hello"}}},
	}
	for _, tc := range []struct {
		executor, label, workspace string
	}{
		{"docker", "ubuntu-24.04", "/workspace"},
		{"shell", "ubuntu-24.04", "/tmp/foreman-job-execution/workspace"},
		{"macos", "macos-latest", "/tmp/foreman-job-execution/workspace"},
		{"windows", "windows-latest", "C:/foreman-job-execution/workspace"},
	} {
		t.Run(tc.executor, func(t *testing.T) {
			cfg, err := ValidateForExecutor(job, tc.label, "https://gitlab.example.org", tc.executor, "execution")
			if err != nil || cfg.Workspace != tc.workspace {
				t.Fatalf("job validation: %v, workspace %q", err, cfg.Workspace)
			}
			script, err := ScriptForExecutor(context.Background(), job, common.StepToBuildStage(job.Steps[0]), "", tc.executor, "execution")
			if err != nil || !strings.Contains(script, "echo hello") || strings.Contains(script, "manager-only") {
				t.Fatalf("invalid generated script: %v", err)
			}
			if tc.executor != "docker" {
				withImage := *job
				withImage.Image.Name = "fedora:43"
				if _, err := ValidateForExecutor(&withImage, tc.label, "https://gitlab.example.org", tc.executor, "execution"); err == nil {
					t.Fatal("shell executor accepted a container image")
				}
			}
			if _, err := ValidateForExecutor(job, "self-hosted", "https://gitlab.example.org", tc.executor, "execution"); err == nil {
				t.Fatal("executor accepted incompatible label")
			}
		})
	}
}

func TestSubmodulesCompressionAndPrivilegedServices(t *testing.T) {
	job := &spec.Job{
		ID: 42, Token: "job-token",
		GitInfo: spec.GitInfo{RepoURL: "https://gitlab.example.org/group/project.git", Sha: strings.Repeat("a", 40), Depth: 20},
		Variables: spec.Variables{
			{Key: "GIT_SUBMODULE_STRATEGY", Value: "recursive"},
			{Key: "GIT_SUBMODULE_DEPTH", Value: "1"},
			{Key: "GIT_SUBMODULE_FORCE_HTTPS", Value: "true"},
			{Key: "GIT_SUBMODULE_PATHS", Value: "libs"},
			{Key: "CACHE_COMPRESSION_FORMAT", Value: "zipzstd"},
			{Key: "CACHE_COMPRESSION_LEVEL", Value: "fast"},
			{Key: "CACHE_REQUEST_TIMEOUT", Value: "25"},
			{Key: "DOCKER_AUTH_CONFIG", Value: `{"auths":{"registry.example.org":{"auth":"dXNlcjpwYXNz"}},"credsStore":"untrusted"}`},
			{Key: "ARTIFACT_COMPRESSION_LEVEL", Value: "fastest"},
		},
		Cache:     spec.Caches{{Key: "test", Paths: spec.ArtifactPaths{"cache"}}},
		Artifacts: spec.Artifacts{{Paths: spec.ArtifactPaths{"public"}}},
		Services:  spec.Services{{Name: "docker:27-dind"}, {Name: "postgres:16"}},
	}
	cfg, err := ValidateForExecutor(job, "ubuntu-latest", "https://gitlab.example.org", "docker", "execution")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SubmoduleStrategy != "recursive" || cfg.SubmoduleDepth != 1 || !cfg.SubmoduleForceHTTPS || len(cfg.SubmodulePaths) != 1 || cfg.SubmodulePaths[0] != "libs" || cfg.GitLabOrigin != "https://gitlab.example.org" || !cfg.Checkout {
		t.Fatalf("invalid source configuration: %#v", cfg)
	}
	if cfg.Caches[0].CompressionFormat != "zipzstd" || cfg.Caches[0].CompressionLevel != "fast" || cfg.Artifacts[0].CompressionLevel != "fastest" {
		t.Fatal("compression options missing")
	}
	if cfg.CacheRequestTimeout != 25 || cfg.DockerAuth["registry.example.org"].Auth != "dXNlcjpwYXNz" {
		t.Fatal("cache timeout or static Docker auth missing")
	}
	if cfg.Privileged || cfg.Services[0].Privileged || cfg.Services[1].Privileged {
		t.Fatal("privileged service enabled by default")
	}
	cfg.ApplyDockerPrivileges(false, nil, nil, []string{"docker:*-dind"})
	if !cfg.Services[0].Privileged || cfg.Services[1].Privileged {
		t.Fatal("privileged service allowlist not honored")
	}
	cfg.ApplyDockerPrivileges(true, nil, nil, nil)
	if !cfg.Privileged || !cfg.Services[0].Privileged || !cfg.Services[1].Privileged {
		t.Fatal("full privileged Docker mode not applied")
	}
	disabled := false
	cfg.ApplyDockerPrivileges(true, &disabled, []string{"registry.example.org/**"}, nil)
	if cfg.Privileged || cfg.Services[0].Privileged || cfg.Services[1].Privileged {
		t.Fatal("privileged image or service restriction not honored")
	}
}

func TestJobInputsAndDockerOptions(t *testing.T) {
	var job spec.Job
	input := `{
		"id": 42, "token": "job-token",
		"git_info": {"repo_url": "https://gitlab.example.org/group/project.git", "sha": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "repo_object_format": "sha256"},
		"inputs": [{"key":"tag","value":{"type":"string","content":"trixie-slim"}}, {"key":"uid","value":{"type":"number","content":1001}}],
		"image": {"name": "debian:${{ job.inputs.tag }}", "executor_opts":{"docker":{"platform":"linux/arm64/v8","user":"${{ job.inputs.uid }}:1001"}}},
		"steps": [{"name":"script", "script":["echo ${{ job.inputs.tag }}"]}],
		"cache": [{"key":"cache-${{ job.inputs.tag }}","paths":["cache"]}],
		"artifacts": [{"name":"build-${{ job.inputs.tag }}","paths":["public"]}],
		"services": [{"name":"redis:7-alpine","executor_opts":{"docker":{"platform":"arm64/v8","user":"999"}},"variables":[{"key":"HEALTHCHECK_TCP_PORT","value":"6379"}]}],
		"variables": [{"key":"GIT_FETCH_EXTRA_FLAGS","value":"--prune --tags --jobs 4"},{"key":"GIT_SUBMODULE_UPDATE_FLAGS","value":"--remote --jobs=2"},{"key":"GIT_LFS_PULL_FLAGS","value":"--include=assets/** --exclude generated/**"},{"key":"AFTER_SCRIPT_IGNORE_ERRORS","value":"false"},{"key":"RUNNER_SCRIPT_TIMEOUT","value":"30s"},{"key":"RUNNER_AFTER_SCRIPT_TIMEOUT","value":"1m"}]
	}`
	if err := json.Unmarshal([]byte(input), &job); err != nil {
		t.Fatal(err)
	}
	if err := ExpandJobInputs(&job); err != nil {
		t.Fatal(err)
	}
	if job.Inputs.Len() != 0 || job.Cache[0].Key != "cache-trixie-slim" {
		t.Fatal("job inputs were not resolved before persistence")
	}
	cfg, err := ValidateForExecutor(&job, "ubuntu-24.04-arm", "https://gitlab.example.org", "docker", "execution")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Image != "debian:trixie-slim" || cfg.ImagePlatform != "linux/arm64/v8" || cfg.ImageUser != "1001:1001" || cfg.ObjectFormat != "sha256" || cfg.AfterScriptIgnoreErrors {
		t.Fatalf("invalid job configuration: %#v", cfg)
	}
	if cfg.Services[0].Platform != "linux/arm64/v8" || cfg.Services[0].User != "999" || cfg.Services[0].HealthPort != 6379 || cfg.Artifacts[0].Name != "build-trixie-slim" {
		t.Fatal("service or artifact options were lost")
	}
	if !slices.Equal(cfg.FetchFlags, []string{"--prune", "--tags", "--jobs", "4"}) || !slices.Equal(cfg.SubmoduleFlags, []string{"--remote", "--jobs=2"}) {
		t.Fatal("Git options were lost")
	}
	if !slices.Equal(cfg.LFSPullFlags, []string{"--include=assets/**", "--exclude", "generated/**"}) {
		t.Fatal("Git LFS options were lost")
	}
	if cfg.ScriptTimeout != 30 || cfg.AfterScriptTimeout != 60 || !cfg.AfterTimeoutExplicit {
		t.Fatal("Stage timeouts were lost")
	}
	script, err := Script(context.Background(), &job, common.StepToBuildStage(job.Steps[0]))
	if err != nil || !strings.Contains(script, "echo trixie-slim") {
		t.Fatalf("job script does not contain the resolved input: %v", err)
	}
	job.Variables = spec.Variables{{Key: "GIT_STRATEGY", Value: "clone"}, {Key: "FF_USE_GIT_NATIVE_CLONE", Value: "true"}, {Key: "GIT_CLONE_EXTRA_FLAGS", Value: "--no-tags --depth 2"}, {Key: "CI_DEBUG_SERVICES", Value: "true"}}
	cfg, err = ValidateJob(&job, "ubuntu-latest", "https://gitlab.example.org")
	if err != nil || !cfg.NativeClone || !cfg.DebugServices || !cfg.AfterScriptIgnoreErrors || !slices.Equal(cfg.CloneFlags, []string{"--no-tags", "--depth", "2"}) {
		t.Fatalf("native clone and service debugging options were lost: %v", err)
	}
	for _, flag := range []string{"--upload-pack=/bin/sh", "--jobs --tags", "--reference /etc", "origin", "--config=core.hooksPath=/tmp"} {
		job.Variables = spec.Variables{{Key: "GIT_FETCH_EXTRA_FLAGS", Value: flag}}
		if _, err := ValidateJob(&job, "ubuntu-latest", "https://gitlab.example.org"); err == nil {
			t.Fatalf("unsafe Git fetch option accepted: %q", flag)
		}
	}
	for _, flags := range []string{"--include --exclude", "https://other.example.org", "--unknown", "--exclude"} {
		job.Variables = spec.Variables{{Key: "GIT_LFS_PULL_FLAGS", Value: flags}}
		if _, err := ValidateJob(&job, "ubuntu-latest", "https://gitlab.example.org"); err == nil {
			t.Fatalf("invalid Git LFS option accepted: %q", flags)
		}
	}
}

func TestRunStepsPreparationAndPersistence(t *testing.T) {
	for _, tc := range []struct{ executor, label, command string }{
		{"docker", "ubuntu-latest", "/foreman/step-runner ci"},
		{"shell", "ubuntu-latest", "/tmp/foreman-job-execution/scripts/step-runner ci"},
		{"macos", "macos-latest", "/tmp/foreman-job-execution/scripts/step-runner ci"},
		{"windows", "windows-latest", "C:/foreman-job-execution/scripts/step-runner.exe"},
	} {
		t.Run(tc.executor, func(t *testing.T) {
			job := &spec.Job{ID: 42, Token: "job-token", GitInfo: spec.GitInfo{RepoURL: "https://gitlab.example.org/project.git", Sha: strings.Repeat("a", 40)}}
			encoded, err := json.Marshal(`[{"name":"hello","script":"echo hello"}]`)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(encoded, &job.Run); err != nil {
				t.Fatal(err)
			}
			if err := PrepareJob(job); err != nil {
				t.Fatal(err)
			}
			cipher, err := execution.NewPayloadCipher("AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
			if err != nil {
				t.Fatal(err)
			}
			payload, err := cipher.Seal("execution", job)
			if err != nil {
				t.Fatal(err)
			}
			job, err = cipher.Open("execution", payload)
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := ValidateForExecutor(job, tc.label, "https://gitlab.example.org", tc.executor, "execution")
			if err != nil || !cfg.UseStepRunner || !strings.Contains(job.Variables.Value("STEPS"), "echo hello") {
				t.Fatalf("run job was not prepared for execution: %v", err)
			}
			script, err := ScriptForExecutor(context.Background(), job, common.StepToBuildStage(job.Steps[0]), "", tc.executor, "execution")
			if err != nil || !strings.Contains(script, tc.command) {
				t.Fatalf("step runner command missing: %v", err)
			}
		})
	}
}
