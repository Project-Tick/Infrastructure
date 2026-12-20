package manager_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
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
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/scheduler"
	"gitlab.projecttick.org/pt/infrastructure/foreman/migrations"
)

type fakeCoordinator struct {
	mu    sync.Mutex
	job   *spec.Job
	trace []byte
	final common.JobState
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
func (f *fakeCoordinator) Finish(_ *spec.Job, state common.JobState, _ spec.JobFailureReason, _ int, _ common.JobTraceOutput) common.UpdateJobResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.final = state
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

type fakeDispatcher struct{}

func (fakeDispatcher) Dispatch(context.Context, string, string) (int64, error)   { return 77, nil }
func (fakeDispatcher) FindRun(context.Context, string, time.Time) (int64, error) { return 77, nil }
func (fakeDispatcher) Run(context.Context, int64) (github.Run, error) {
	return github.Run{ID: 77, Status: "in_progress"}, nil
}
func (fakeDispatcher) Cancel(context.Context, int64) error { return nil }

type fakeOIDC struct{}

func (fakeOIDC) Verify(_ context.Context, raw string, id int64) (string, error) {
	if id != 77 {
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
	cfg.Runner.AllowedProjectIDs = []int64{9}
	cfg.Runner.AllowedLabels = []string{"ubuntu-24.04"}
	cfg.Runner.DefaultLabel = "ubuntu-24.04"
	cfg.HTTP.BaseURL = "http://127.0.0.1:8080"
	coord := &fakeCoordinator{job: &spec.Job{
		ID: 42, Token: "job-token", JobScopedRunnerToken: "manager-only",
		JobInfo:    spec.JobInfo{ProjectID: 9, PipelineID: 10, Name: "build"},
		GitInfo:    spec.GitInfo{RepoURL: "https://gitlab-ci-token:job-token@gitlab.example.test/pt/project.git", Sha: strings.Repeat("a", 40)},
		RunnerInfo: spec.RunnerInfo{Timeout: 120},
		Variables:  spec.Variables{{Key: "SECRET", Value: "secret-value", Masked: true}},
		Steps:      spec.Steps{{Name: spec.StepNameScript, Script: []string{"echo hello"}}},
	}}
	start := func() *manager.Manager {
		m, err := manager.New(pool, cfg, coord, fakeDispatcher{})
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
	server := httptest.NewServer(api.Router(pool, oauth.New(cfg, pool), executionAPI, cfg))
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
		Token string `json:"token"`
	}
	if err := json.Unmarshal(call("POST", "/auth", "oidc-jti", nil, nil, 200), &auth); err != nil || auth.Token == "" {
		t.Fatal("worker authentication failed")
	}
	call("POST", "/auth", "oidc-jti", nil, nil, 409)
	configBody := call("GET", "/config", auth.Token, nil, nil, 200)
	if bytes.Contains(configBody, []byte("manager-only")) || !bytes.Contains(configBody, []byte("job-token")) {
		t.Fatal("unexpected job configuration credentials")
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
	final := call("PATCH", "/trace", auth.Token, nil, map[string]string{"X-Foreman-Offset": "25", "X-Foreman-Final": "true"}, 200)
	if string(append(append(first, second...), final...)) != "before [MASKED] after" {
		t.Fatal("incorrect masked output")
	}
	call("POST", "/finish", auth.Token, []byte(`{"exit_code":0}`), nil, 202)
	deadline := time.Now().Add(35 * time.Second)
	for time.Now().Before(deadline) {
		row, err := q.GetExecution(ctx, rec.ID)
		if err != nil {
			t.Fatal(err)
		}
		if row.State == "succeeded" {
			if row.Payload != nil || row.WorkerTokenHash != nil {
				t.Fatal("terminal credentials retained")
			}
			coord.mu.Lock()
			defer coord.mu.Unlock()
			if coord.final != common.Success || string(coord.trace) != "before [MASKED] after" {
				t.Fatal("GitLab completion mismatch")
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("execution did not finish")
}
