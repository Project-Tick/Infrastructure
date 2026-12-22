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

package manager_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"hash/crc32"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"gitlab.com/gitlab-org/gitlab-runner/common"
	"gitlab.com/gitlab-org/gitlab-runner/common/spec"

	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/api"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/auth/oauth"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/config"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/database"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/github"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/runner/manager"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/runner/upstream"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/scheduler"
	"gitlab.projecttick.org/pt/infrastructure/foreman/migrations"
)

type fakeCoordinator struct {
	mu     sync.Mutex
	job    *spec.Job
	trace  []byte
	final  common.JobState
	reason spec.JobFailureReason
	output common.JobTraceOutput
}

func (f *fakeCoordinator) UploadArtifact(job *spec.Job, plan upstream.ArtifactPlan, name, file string) (common.UploadState, error) {
	if job.ID != 42 || plan.Type != "archive" || name != "pages.zip" {
		return common.UploadFailed, io.ErrUnexpectedEOF
	}
	body, err := os.ReadFile(file)
	if err != nil || string(body) != "zip-test" {
		return common.UploadFailed, io.ErrUnexpectedEOF
	}
	return common.UploadSucceeded, nil
}
func (f *fakeCoordinator) DownloadArtifact(dep spec.Dependency, dest io.WriteCloser, _ *bool) common.DownloadState {
	if dep.ID != 41 || dep.Token != "dependency-token" {
		return common.DownloadForbidden
	}
	if _, err := dest.Write([]byte("dependency-zip")); err != nil {
		return common.DownloadFailed
	}
	return common.DownloadSucceeded
}
func (f *fakeCoordinator) JobStatus(context.Context, *spec.Job) (string, error) {
	return "running", nil
}

func (f *fakeCoordinator) Verify(context.Context) (int64, error) { return 7, nil }
func (f *fakeCoordinator) Request(context.Context) (*spec.Job, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	job := f.job
	f.job = nil
	return job, nil
}
func (f *fakeCoordinator) Update(*spec.Job, common.JobState, spec.JobFailureReason, int) common.UpdateJobResult {
	return common.UpdateJobResult{State: common.UpdateSucceeded}
}
func (f *fakeCoordinator) Finish(_ *spec.Job, state common.JobState, reason spec.JobFailureReason, _ int, output common.JobTraceOutput) common.UpdateJobResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.final = state
	f.reason = reason
	f.output = output
	return common.UpdateJobResult{State: common.UpdateSucceeded}
}
func (f *fakeCoordinator) PatchTrace(_ *spec.Job, body []byte, offset int) common.PatchTraceResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	if offset != len(f.trace) {
		return common.PatchTraceResult{State: common.PatchRangeMismatch, SentOffset: len(f.trace)}
	}
	f.trace = append(f.trace, body...)
	return common.PatchTraceResult{State: common.PatchSucceeded, SentOffset: len(f.trace)}
}

type fakeDispatcher struct{ nextRun atomic.Int64 }

func (f *fakeDispatcher) Dispatch(context.Context, string, string, string) (int64, error) {
	return f.nextRun.Add(1), nil
}
func (f *fakeDispatcher) FindRun(context.Context, string, time.Time) (int64, error) {
	return f.nextRun.Load(), nil
}
func (*fakeDispatcher) Run(_ context.Context, id int64) (github.Run, error) {
	return github.Run{ID: id, Status: "in_progress"}, nil
}
func (*fakeDispatcher) Cancel(context.Context, int64) error { return nil }

type fakeOIDC struct{}

func (fakeOIDC) Verify(_ context.Context, raw string, id int64) (string, error) {
	if id != 77 && id != 78 && id != 79 {
		panic("incorrect workflow run binding")
	}
	return raw, nil
}

func TestDurableExecutionLifecycle(t *testing.T) {
	dsn := os.Getenv("FOREMAN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set FOREMAN_TEST_DATABASE_URL to an isolated PostgreSQL database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := migrations.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := scheduler.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var cfg config.Config
	cfg.GitLab.BaseURL = "https://gitlab.example.test"
	cfg.GitLab.RunnerToken = "glrt-test"
	cfg.Runner.SystemID = "s_test"
	cfg.Runner.PayloadKey = base64.StdEncoding.EncodeToString(make([]byte, 32))
	cfg.Runner.MaxConcurrent = 1
	cfg.Runner.CacheDirectory = t.TempDir()
	cfg.Runner.ArtifactDirectory = t.TempDir()
	cfg.Runner.MaxTransferBytes = 1 << 20
	cfg.Runner.MaxCacheBytes = 2 << 20
	cfg.Runner.Privileged = true
	// An empty project allowlist uses the GitLab group registration scope.
	cfg.Runner.AllowedProjectIDs = nil
	cfg.Runner.AllowedLabels = []string{"ubuntu-24.04"}
	cfg.Runner.DefaultLabel = "ubuntu-24.04"
	cfg.HTTP.BaseURL = "http://127.0.0.1:8080"
	coord := &fakeCoordinator{job: &spec.Job{
		ID: 42, Token: "job-token", JobScopedRunnerToken: "manager-only",
		JobInfo:      spec.JobInfo{ProjectID: 9, PipelineID: 10, Name: "build"},
		GitInfo:      spec.GitInfo{RepoURL: "https://gitlab-ci-token:job-token@gitlab.example.test/pt/project.git", Sha: strings.Repeat("a", 40)},
		RunnerInfo:   spec.RunnerInfo{Timeout: 120},
		Artifacts:    spec.Artifacts{{Paths: spec.ArtifactPaths{"public"}, Name: "pages", Type: "archive", Format: spec.ArtifactFormatZip}},
		Cache:        spec.Caches{{Key: "self-cache", Paths: spec.ArtifactPaths{"public"}, Policy: spec.CachePolicyPullPush}},
		Dependencies: spec.Dependencies{{ID: 41, Token: "dependency-token", ArtifactsFile: spec.DependencyArtifactsFile{Filename: "artifacts.zip"}}},
		Services:     spec.Services{{Name: "postgres:16-alpine", Alias: "postgres"}},

		Variables: spec.Variables{{Key: "SECRET", Value: "secret-value", Masked: true}},
		Steps:     spec.Steps{{Name: spec.StepNameScript, Script: []string{"echo ${{ job.inputs.greeting }}"}}},
	}}
	if err := json.Unmarshal([]byte(`[{"key":"greeting","value":{"type":"string","content":"hello"}}]`), &coord.job.Inputs); err != nil {
		t.Fatal(err)
	}
	dispatcher := &fakeDispatcher{}
	dispatcher.nextRun.Store(76)
	start := func() *manager.Manager {
		m, err := manager.New(pool, cfg, coord, dispatcher)
		if err != nil {
			t.Fatal(err)
		}
		if err := m.Start(ctx); err != nil {
			t.Fatal(err)
		}
		return m
	}
	m := start()
	stop := func(m *manager.Manager) {
		stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := m.Stop(stopCtx); err != nil {
			t.Error(err)
		}
	}
	defer func() { stop(m) }()
	if err := m.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	q := database.New(pool)
	waitFor := func(state string) database.Execution {
		t.Helper()
		deadline := time.Now().Add(35 * time.Second)
		for time.Now().Before(deadline) {
			rows, err := q.ListActiveExecutions(ctx, cfg.Runner.SystemID)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) > 0 && rows[0].State == state {
				return rows[0]
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("execution did not reach %s", state)
		return database.Execution{}
	}
	rec := waitFor("dispatched")
	if rec.GithubRunID.Int64 != 77 || bytes.Contains(rec.Payload, []byte("manager-only")) {
		t.Fatal("invalid persisted execution")
	}
	// Simulate manager restart after dispatch. The same River job must resume.
	stop(m)
	m = start()

	executionAPI, err := api.NewExecutionAPI(pool, cfg, fakeOIDC{}, coord)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(api.Router(pool, oauth.New(cfg, pool), executionAPI, cfg, nil))
	defer server.Close()
	call := func(method, path, token string, body []byte, headers map[string]string, want int) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, server.URL+"/api/v1/executions/"+rec.ID+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		result, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != want {
			t.Fatalf("%s %s: status %d (want %d): %s", method, path, resp.StatusCode, want, result)
		}
		return result
	}
	var auth struct {
		Token       string `json:"token"`
		HelperToken string `json:"helper_token"`
	}
	if err := json.Unmarshal(call("POST", "/auth", "oidc-jti", nil, nil, 200), &auth); err != nil || auth.Token == "" {
		t.Fatal("worker authentication failed")
	}
	call("POST", "/auth", "oidc-jti", nil, nil, 409)
	if auth.HelperToken == "" || auth.HelperToken == auth.Token {
		t.Fatal("missing scoped helper token")
	}
	call("GET", "/config", auth.HelperToken, nil, nil, 401)
	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	part, err := writer.CreateFormFile("file", "pages.zip")
	if err != nil {
		t.Fatal(err)
	}
	part.Write([]byte("zip-test"))
	writer.Close()
	artifactPath := "/artifacts/0/api/v4/jobs/42/artifacts?artifact_format=zip&artifact_type=archive"
	headers := map[string]string{"Content-Type": writer.FormDataContentType()}
	call("POST", artifactPath, auth.HelperToken, form.Bytes(), headers, 201)
	call("POST", artifactPath, auth.HelperToken, form.Bytes(), headers, 201)
	if got := call("GET", "/dependencies/api/v4/jobs/41/artifacts", auth.HelperToken, nil, nil, 200); string(got) != "dependency-zip" {
		t.Fatal("dependency mismatch")
	}
	call("GET", "/dependencies/api/v4/jobs/99/artifacts", auth.HelperToken, nil, nil, 404)
	call("PUT", "/cache/0/0", auth.HelperToken, []byte("cache-test"), nil, 200)
	if got := call("GET", "/cache/0/0", auth.HelperToken, nil, nil, 200); string(got) != "cache-test" {
		t.Fatal("cache mismatch")
	}
	configBody := call("GET", "/config", auth.Token, nil, nil, 200)
	if bytes.Contains(configBody, []byte("manager-only")) || !bytes.Contains(configBody, []byte("job-token")) {
		t.Fatal("unexpected job configuration credentials")
	}
	var jobConfig upstream.JobConfig
	if err := json.Unmarshal(configBody, &jobConfig); err != nil {
		t.Fatal(err)
	}
	if !jobConfig.Privileged || len(jobConfig.Services) != 1 || !jobConfig.Services[0].Privileged {
		t.Fatal("group runner privilege settings did not reach the worker")
	}
	script := call("GET", "/script", auth.Token, nil, nil, 200)
	if !bytes.Contains(script, []byte("echo hello")) || bytes.Contains(script, []byte("manager-only")) {
		t.Fatal("invalid script response")
	}
	first := call("PATCH", "/trace", auth.Token, []byte("before secret-"), map[string]string{"X-Foreman-Offset": "0"}, 200)
	duplicate := call("PATCH", "/trace", auth.Token, []byte("before secret-"), map[string]string{"X-Foreman-Offset": "0"}, 200)
	if !bytes.Equal(first, duplicate) {
		t.Fatal("trace retry returned different output")
	}
	second := call("PATCH", "/trace", auth.Token, []byte("value after"), map[string]string{"X-Foreman-Offset": "14"}, 200)
	footer := "\n\x1b[32;1mJob succeeded\x1b[0m\n"
	finalHeaders := map[string]string{"X-Foreman-Offset": "25", "X-Foreman-Final": "true"}
	final := call("PATCH", "/trace", auth.Token, []byte(footer), finalHeaders, 200)
	duplicateFinal := call("PATCH", "/trace", auth.Token, []byte(footer), finalHeaders, 200)
	wantTrace := "before [MASKED] after" + footer
	if !bytes.Equal(final, duplicateFinal) || string(append(append(first, second...), final...)) != wantTrace {
		t.Fatal("incorrect masked output")
	}
	call("POST", "/finish", auth.Token, []byte(`{"exit_code":0}`), nil, 202)
	deadline := time.Now().Add(35 * time.Second)
	completed := false
	for time.Now().Before(deadline) {
		row, err := q.GetExecution(ctx, rec.ID)
		if err != nil {
			t.Fatal(err)
		}
		if row.State == "succeeded" {
			if row.Payload != nil || row.WorkerTokenHash != nil || row.HelperTokenHash != nil {
				t.Fatal("terminal credentials retained")
			}
			coord.mu.Lock()
			matched := coord.final == common.Success && string(coord.trace) == wantTrace
			coord.mu.Unlock()
			if !matched {
				t.Fatal("GitLab completion mismatch")
			}
			completed = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !completed {
		t.Fatal("execution did not finish")
	}

	// A rejected runner label never launches a workflow, but must still
	// publish a terminal trace and its checksum to GitLab.
	coord.mu.Lock()
	coord.trace = nil
	coord.final = ""
	coord.job = &spec.Job{
		ID: 43, Token: "job-token",
		JobInfo:   spec.JobInfo{ProjectID: 9, PipelineID: 10, Name: "unsupported runner"},
		Variables: spec.Variables{{Key: "FOREMAN_RUNNER", Value: "unsupported-runner"}},
	}
	coord.mu.Unlock()
	if err := m.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(15 * time.Second)
	completed = false
	for time.Now().Before(deadline) {
		rows, err := q.ListExecutionSummaries(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, summary := range rows {
			if summary.GitlabJobID != 43 || summary.State != "failed" {
				continue
			}
			row, err := q.GetExecution(ctx, summary.ID)
			if err != nil {
				t.Fatal(err)
			}
			coord.mu.Lock()
			matched := coord.final == common.Failed && strings.Contains(string(coord.trace), "Job failed (system failure): runner label not allowed") && row.TraceFinalized && row.TraceOffset == int64(len(coord.trace)) && row.TraceCrc == int64(crc32.ChecksumIEEE(coord.trace))
			coord.mu.Unlock()
			if !matched {
				t.Fatal("GitLab system failure trace mismatch")
			}
			completed = true
			break
		}
		if completed {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !completed {
		t.Fatal("rejected execution did not finish")
	}

	coord.mu.Lock()
	coord.trace = nil
	coord.final = ""
	coord.reason = ""
	coord.job = &spec.Job{
		ID: 44, Token: "job-token", JobInfo: spec.JobInfo{ProjectID: 9, PipelineID: 10, Name: "stage timeout"},
		GitInfo:    spec.GitInfo{RepoURL: "https://gitlab.example.test/pt/project.git", Sha: strings.Repeat("a", 40)},
		RunnerInfo: spec.RunnerInfo{Timeout: 120}, Steps: spec.Steps{{Name: spec.StepNameScript, Script: []string{"sleep 60"}}},
	}
	coord.mu.Unlock()
	if err := m.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	rec = waitFor("dispatched")
	if err := json.Unmarshal(call("POST", "/auth", "oidc-jti-timeout", nil, nil, 200), &auth); err != nil {
		t.Fatal(err)
	}
	call("PATCH", "/trace", auth.Token, []byte("Job failed: script timeout\n"), map[string]string{"X-Foreman-Offset": "0", "X-Foreman-Final": "true"}, 200)
	call("POST", "/finish", auth.Token, []byte(`{"exit_code":0,"failure_reason":"job_execution_timeout"}`), nil, 400)
	result := []byte(`{"exit_code":124,"failure_reason":"job_execution_timeout"}`)
	call("POST", "/finish", auth.Token, result, nil, 202)
	call("POST", "/finish", auth.Token, result, nil, 202)
	completed = false
	deadline = time.Now().Add(35 * time.Second)
	for time.Now().Before(deadline) {
		row, err := q.GetExecution(ctx, rec.ID)
		if err != nil {
			t.Fatal(err)
		}
		if row.State == "failed" {
			coord.mu.Lock()
			matched := coord.final == common.Failed && coord.reason == common.JobExecutionTimeout && row.FailureReason == string(common.JobExecutionTimeout)
			coord.mu.Unlock()
			if !matched {
				t.Fatal("GitLab did not receive the stage timeout failure reason")
			}
			completed = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	if !completed {
		t.Fatal("timed-out execution did not finish")
	}

	coord.mu.Lock()
	coord.trace = nil
	coord.final = ""
	coord.reason = ""
	coord.job = &spec.Job{
		ID: 45, Token: "job-token", JobInfo: spec.JobInfo{ProjectID: 9, PipelineID: 10, Name: "incomplete trace"},
		GitInfo:    spec.GitInfo{RepoURL: "https://gitlab.example.test/pt/project.git", Sha: strings.Repeat("a", 40)},
		RunnerInfo: spec.RunnerInfo{Timeout: 120}, Steps: spec.Steps{{Name: spec.StepNameScript, Script: []string{"true"}}},
	}
	coord.mu.Unlock()
	if err := m.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	rec = waitFor("dispatched")
	if err := json.Unmarshal(call("POST", "/auth", "oidc-jti-incomplete", nil, nil, 200), &auth); err != nil {
		t.Fatal(err)
	}
	call("POST", "/finish", auth.Token, []byte(`{"exit_code":0}`), nil, 409)
	result = []byte(`{"exit_code":0,"trace_incomplete":true}`)
	call("POST", "/finish", auth.Token, result, nil, 202)
	deadline = time.Now().Add(35 * time.Second)
	for time.Now().Before(deadline) {
		row, err := q.GetExecution(ctx, rec.ID)
		if err != nil {
			t.Fatal(err)
		}
		if row.State == "succeeded" {
			coord.mu.Lock()
			matched := coord.final == common.Success && !row.TraceFinalized && coord.output.Checksum == "" && coord.output.Bytesize == 0
			coord.mu.Unlock()
			if !matched {
				t.Fatal("incomplete trace prevented correct final status")
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("execution with incomplete trace did not finish")
}
