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
	"strings"
	"testing"

	"gitlab.com/gitlab-org/gitlab-runner/common"
	"gitlab.com/gitlab-org/gitlab-runner/common/spec"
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
	if cfg.Services[0].Privileged || cfg.Services[1].Privileged {
		t.Fatal("privileged service enabled by default")
	}
	cfg.AllowPrivilegedServices([]string{"docker:*-dind"})
	if !cfg.Services[0].Privileged || cfg.Services[1].Privileged {
		t.Fatal("privileged service allowlist not honored")
	}
}
