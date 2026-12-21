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

package manager

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"gitlab.com/gitlab-org/gitlab-runner/common"
	"gitlab.com/gitlab-org/gitlab-runner/common/spec"

	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/config"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/database"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/execution"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/github"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/runner/upstream"
)

type Coordinator interface {
	Verify(context.Context) (int64, error)
	Request(context.Context) (*spec.Job, error)
	Update(*spec.Job, common.JobState, spec.JobFailureReason, int) common.UpdateJobResult
	Finish(*spec.Job, common.JobState, spec.JobFailureReason, int, common.JobTraceOutput) common.UpdateJobResult
	PatchTrace(*spec.Job, []byte, int) common.PatchTraceResult
	JobStatus(context.Context, *spec.Job) (string, error)
}

type Dispatcher interface {
	Dispatch(context.Context, string, string, string) (int64, error)
	FindRun(context.Context, string, time.Time) (int64, error)
	Run(context.Context, int64) (github.Run, error)
	Cancel(context.Context, int64) error
}

type Manager struct {
	pool        *pgxpool.Pool
	queries     *database.Queries
	coordinator Coordinator
	dispatcher  Dispatcher
	cipher      *execution.PayloadCipher
	cfg         config.Config
	queue       *river.Client[pgx.Tx]
	queueName   string
}

type ExecutionArgs struct {
	ID string `json:"execution_id"`
}

func (ExecutionArgs) Kind() string { return "foreman_execution" }

func (ExecutionArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{UniqueOpts: river.UniqueOpts{ByArgs: true}}
}

func New(pool *pgxpool.Pool, cfg config.Config, coordinator Coordinator, dispatcher Dispatcher) (*Manager, error) {
	if err := cfg.ValidateRunner(); err != nil {
		return nil, err
	}
	cipher, err := execution.NewPayloadCipher(cfg.Runner.PayloadKey)
	if err != nil {
		return nil, err
	}
	queueName := fmt.Sprintf("runner_%x", sha256.Sum256([]byte(cfg.Runner.SystemID)))[:31]
	m := &Manager{queueName: queueName, pool: pool, queries: database.New(pool), coordinator: coordinator, dispatcher: dispatcher, cipher: cipher, cfg: cfg}
	workers := river.NewWorkers()
	river.AddWorker(workers, &executionWorker{manager: m})
	m.queue, err = river.NewClient(riverpgxv5.New(pool), &river.Config{
		Workers: workers, Queues: map[string]river.QueueConfig{queueName: {MaxWorkers: cfg.Runner.MaxConcurrent}},
		JobTimeout: 3 * time.Minute,
	})
	if err != nil {
		return nil, err
	}
	return m, nil
}

func (m *Manager) Verify(ctx context.Context) error {
	id, err := m.coordinator.Verify(ctx)
	if err != nil {
		return err
	}
	return m.queries.UpsertRunnerManager(ctx, database.UpsertRunnerManagerParams{SystemID: m.cfg.Runner.SystemID, GitlabRunnerID: id, Executor: m.cfg.Runner.Kind(), Tag: m.cfg.Runner.RequiredTag()})
}

func (m *Manager) Start(ctx context.Context) error {
	if err := m.Verify(ctx); err != nil {
		return err
	}
	if err := m.queue.Start(ctx); err != nil {
		return err
	}
	return nil
}

func (m *Manager) Stop(ctx context.Context) error { return m.queue.Stop(ctx) }

func (m *Manager) Run(ctx context.Context) {
	delay := time.Second
	for ctx.Err() == nil {
		accepted, err := m.pollOnce(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.Warn("GitLab job polling failed", "runner", m.cfg.Runner.SystemID, "error", err)
			delay = min(max(delay*2, time.Second), 30*time.Second)
		} else if accepted {
			// Fill available concurrency slots without waiting an entire
			// poll interval after every accepted job.
			delay = 0
		} else {
			delay = 3 * time.Second
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (m *Manager) PollOnce(ctx context.Context) error {
	_, err := m.pollOnce(ctx)
	return err
}

func (m *Manager) pollOnce(ctx context.Context) (bool, error) {
	// Recover durable executions before the coordinator's long poll.
	// Committing these queue inserts separately avoids holding River job
	// locks while an otherwise unrelated request waits for a GitLab job.
	ids, err := m.queries.ListActiveExecutionIDs(ctx, m.cfg.Runner.SystemID)
	if err != nil {
		return false, err
	}
	for _, id := range ids {
		if _, err := m.queue.Insert(ctx, ExecutionArgs{ID: id}, &river.InsertOpts{Queue: m.queueName, UniqueOpts: river.UniqueOpts{ByArgs: true}}); err != nil {
			return false, err
		}
	}

	tx, err := m.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	// Serialize requests across processes using the same database. An
	// execution consumes a concurrency slot as soon as it is persisted.
	var locked bool
	if err := tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock(hashtextextended($1,31003002))", m.cfg.Runner.SystemID).Scan(&locked); err != nil {
		return false, err
	}
	if !locked {
		return false, nil
	}
	q := m.queries.WithTx(tx)
	active, err := q.CountActiveExecutions(ctx, m.cfg.Runner.SystemID)
	if err != nil {
		return false, err
	}
	if active >= int64(m.cfg.Runner.MaxConcurrent) {
		return false, tx.Commit(ctx)
	}
	job, err := m.coordinator.Request(ctx)
	if err != nil {
		return false, err
	}
	if job == nil {
		return false, tx.Commit(ctx)
	}
	if job.ID <= 0 || job.Token == "" {
		return false, fmt.Errorf("invalid GitLab job response")
	}

	id := execution.NewID()
	label, reason := m.cfg.Runner.DefaultLabel, ""
	if err := upstream.PrepareJob(job); err != nil {
		reason = err.Error()
	} else {
		label, reason = m.selectRunner(job, id)
	}
	payload, err := m.cipher.Seal(id, job)
	if err != nil {
		return false, err
	}
	timeout := time.Duration(job.RunnerInfo.Timeout) * time.Second
	if timeout <= 0 {
		timeout = time.Hour
	}
	timeout = min(timeout, 6*time.Hour)
	// Persist a returned job even when shutdown interrupted the long poll.
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	record, err := q.CreateExecution(saveCtx, database.CreateExecutionParams{
		ID: id, GitlabJobID: job.ID, GitlabProjectID: job.JobInfo.ProjectID,
		GitlabPipelineID: job.JobInfo.PipelineID, RunnerSystemID: m.cfg.Runner.SystemID,
		JobName: job.JobInfo.Name, RunnerLabel: label, Payload: payload, FailureReason: reason,
		Executor: m.cfg.Runner.Kind(), DeadlineAt: pgtype.Timestamptz{Time: time.Now().Add(timeout), Valid: true},
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, tx.Commit(saveCtx)
	}
	if err != nil {
		return false, err
	}
	if _, err := m.queue.InsertTx(saveCtx, tx, ExecutionArgs{ID: record.ID}, &river.InsertOpts{Queue: m.queueName, UniqueOpts: river.UniqueOpts{ByArgs: true}}); err != nil {
		return false, err
	}
	return true, tx.Commit(saveCtx)
}

func (m *Manager) selectRunner(job *spec.Job, id string) (string, string) {
	label := m.cfg.Runner.DefaultLabel
	for i := len(job.Variables) - 1; i >= 0; i-- {
		v := job.Variables[i]
		if v.Key != "FOREMAN_RUNNER" {
			continue
		}
		if v.File {
			return label, "runner_label_file_variable"
		}
		if v.Value != "" {
			label = v.Value
		}
		break
	}
	if len(m.cfg.Runner.AllowedProjectIDs) > 0 && !slices.Contains(m.cfg.Runner.AllowedProjectIDs, job.JobInfo.ProjectID) {
		return m.cfg.Runner.DefaultLabel, "project_not_allowed"
	}
	// Older coordinators omit tag_list. The registration remains the source of tag matching.
	if job.JobInfo.TagList != nil && !slices.Contains(job.JobInfo.TagList, m.cfg.Runner.RequiredTag()) {
		return m.cfg.Runner.DefaultLabel, "runner_tag_mismatch"
	}
	if !slices.Contains(m.cfg.Runner.AllowedLabels, label) || !m.cfg.Runner.SupportsLabel(label) {
		return m.cfg.Runner.DefaultLabel, "runner_label_not_allowed"
	}
	if _, err := upstream.ValidateForExecutor(job, label, m.cfg.GitLab.BaseURL, m.cfg.Runner.Kind(), id); err != nil {
		return label, err.Error()
	}
	return label, ""
}
