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
	"errors"
	"fmt"
	"hash/crc32"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"
	"gitlab.com/gitlab-org/gitlab-runner/common"
	"gitlab.com/gitlab-org/gitlab-runner/common/spec"

	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/database"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/execution"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/github"
)

type executionWorker struct {
	river.WorkerDefaults[ExecutionArgs]
	manager *Manager
}

func (w *executionWorker) NextRetry(_ *river.Job[ExecutionArgs]) time.Time {
	return time.Now().Add(30 * time.Second)
}

func (w *executionWorker) Work(ctx context.Context, task *river.Job[ExecutionArgs]) error {
	m := w.manager
	lock, err := execution.Lock(ctx, m.pool, task.Args.ID)
	if err != nil {
		return err
	}
	defer lock.Rollback(context.WithoutCancel(ctx))
	rec, err := m.queries.GetExecution(ctx, task.Args.ID)
	if err != nil {
		return err
	}
	switch rec.State {
	case "succeeded", "failed", "canceled":
		return nil
	}
	job, err := m.cipher.Open(rec.ID, rec.Payload)
	if err != nil {
		return err
	}
	if rec.State == "received" {
		// The initial running update commits the coordinator's two-phase
		// job assignment. Do not dispatch before GitLab acknowledges it.
		result := m.coordinator.Update(job, common.Running, "", 0)
		if result.CancelRequested {
			return m.finish(ctx, rec, "canceled", "gitlab_canceled")
		}
		if result.State != common.UpdateSucceeded {
			return m.reconcileTerminal(ctx, rec, job, "GitLab did not acknowledge job")
		}
		if err := m.transition(ctx, rec, "acknowledged"); err != nil {
			return err
		}
		rec.State = "acknowledged"
	}
	if rec.State == "finishing" {
		state := common.Success
		finalState := "succeeded"
		var reason spec.JobFailureReason
		if !rec.ExitCode.Valid {
			return fmt.Errorf("missing execution result")
		}
		if rec.ExitCode.Int32 != 0 {
			state = common.Failed
			reason = common.ScriptFailure
			if rec.FailureReason == string(common.JobExecutionTimeout) {
				reason = common.JobExecutionTimeout
			}
			finalState = "failed"
		}
		result := m.coordinator.Finish(job, state, reason, int(rec.ExitCode.Int32), traceOutput(rec))
		if result.CancelRequested {
			return m.finish(ctx, rec, "canceled", "gitlab_canceled")
		}
		if result.State == common.UpdateAcceptedButNotCompleted {
			return river.JobSnooze(5 * time.Second)
		}
		if result.State != common.UpdateSucceeded {
			return m.reconcileTerminal(ctx, rec, job, "GitLab did not confirm final job status")
		}
		return m.finish(ctx, rec, finalState, string(reason))
	}
	if rec.FailureReason != "" || time.Now().After(rec.DeadlineAt.Time) {
		reason := rec.FailureReason
		if reason == "" {
			reason = "execution_timeout"
		}
		return m.fail(ctx, rec, job, reason)
	}
	switch rec.State {
	case "acknowledged":
		// Mark the dispatch attempt before the non-idempotent API call.
		// A process crash leaves a record that can be reconciled by run name.
		if err := m.transition(ctx, rec, "dispatching"); err != nil {
			return err
		}
		rec.State = "dispatching"
		runID, err := m.dispatcher.Dispatch(ctx, rec.ID, rec.RunnerLabel, rec.Executor)
		if err != nil {
			var apiErr *github.APIError
			if errors.As(err, &apiErr) && apiErr.Status >= 400 && apiErr.Status < 500 && apiErr.Status != 429 {
				return m.fail(ctx, rec, job, "github_dispatch_rejected")
			}
			return river.JobSnooze(10 * time.Second)
		}
		return m.recordRun(ctx, rec.ID, runID)
	case "dispatching":
		runID, err := m.dispatcher.FindRun(ctx, rec.ID, rec.UpdatedAt.Time.Add(-time.Minute))
		if err != nil {
			return err
		}
		if runID > 0 {
			return m.recordRun(ctx, rec.ID, runID)
		}
		if time.Since(rec.UpdatedAt.Time) > 2*time.Minute {
			return m.fail(ctx, rec, job, "github_dispatch_unconfirmed")
		}
		return river.JobSnooze(10 * time.Second)
	case "dispatched", "running":
		run, err := m.dispatcher.Run(ctx, rec.GithubRunID.Int64)
		if err != nil {
			return err
		}
		if run.Status == "completed" {
			// A successful GitHub workflow is not proof that GitLab's job
			// finished. The execution callback owns the final result.
			return m.fail(ctx, rec, job, "workflow_completed_without_finish")
		}
		result := m.coordinator.Update(job, common.Running, "", 0)
		if result.CancelRequested {
			if err := m.dispatcher.Cancel(ctx, rec.GithubRunID.Int64); err != nil {
				return err
			}
			return m.finish(ctx, rec, "canceled", "gitlab_canceled")
		}
		if result.State != common.UpdateSucceeded {
			return m.reconcileTerminal(ctx, rec, job, "GitLab heartbeat failed")
		}
		return river.JobSnooze(15 * time.Second)
	}
	return fmt.Errorf("unknown execution state")
}

func (m *Manager) transition(ctx context.Context, rec database.Execution, next string) error {
	count, err := m.queries.TransitionExecution(ctx, database.TransitionExecutionParams{ID: rec.ID, PreviousState: rec.State, NextState: next})
	if err != nil {
		return err
	}
	if count != 1 {
		return fmt.Errorf("execution state changed")
	}
	return nil
}

func (m *Manager) recordRun(ctx context.Context, id string, runID int64) error {
	count, err := m.queries.SetExecutionRun(ctx, database.SetExecutionRunParams{ID: id, GithubRunID: pgtype.Int8{Int64: runID, Valid: true}})
	if err != nil {
		return err
	}
	if count != 1 {
		return fmt.Errorf("execution state changed")
	}
	return river.JobSnooze(15 * time.Second)
}

func (m *Manager) finish(ctx context.Context, rec database.Execution, state, reason string) error {
	count, err := m.queries.FinishExecution(ctx, database.FinishExecutionParams{ID: rec.ID, PreviousState: rec.State, NextState: state, FailureReason: reason})
	if err != nil {
		return err
	}
	if count != 1 {
		return fmt.Errorf("execution state changed")
	}
	return nil
}

func (m *Manager) fail(ctx context.Context, rec database.Execution, job *spec.Job, reason string) error {
	if rec.FailureReason != reason {
		if _, err := m.queries.SetExecutionFailure(ctx, database.SetExecutionFailureParams{ID: rec.ID, FailureReason: reason}); err != nil {
			return err
		}
	}

	if rec.GithubRunID.Valid {
		run, err := m.dispatcher.Run(ctx, rec.GithubRunID.Int64)
		if err != nil {
			return err
		}
		if run.Status != "completed" {
			if err := m.dispatcher.Cancel(ctx, rec.GithubRunID.Int64); err != nil {
				return err
			}
		}
	}
	failureReason, exitCode := common.RunnerSystemFailure, 1
	message := fmt.Sprintf("\n\x1b[31;1mERROR: Job failed (system failure): %s\x1b[0m\n", strings.ReplaceAll(reason, "_", " "))
	if reason == "execution_timeout" {
		failureReason, exitCode = common.JobExecutionTimeout, 124
		message = "\n\x1b[31;1mERROR: Job failed: execution exceeded the job timeout\x1b[0m\n"
	}
	// A finalized trace with no last worker offset already contains this
	// manager-generated footer, so retries only repeat the status update.
	if !rec.TraceFinalized || rec.TraceLastOffset.Valid {
		pending, err := m.cipher.OpenTrace(rec.ID, rec.TracePending)
		if err != nil {
			return err
		}
		body, _ := execution.MaskChunk(pending, []byte(message), execution.MaskedValues(job), true)
		end := rec.TraceOffset + int64(len(body))
		patch := m.coordinator.PatchTrace(job, body, int(rec.TraceOffset))
		if patch.CancelRequested {
			return m.finish(ctx, rec, "canceled", "gitlab_canceled")
		}
		if (patch.State != common.PatchSucceeded && patch.State != common.PatchRangeMismatch) || int64(patch.SentOffset) != end {
			slog.Warn("Could not confirm the failure trace; sending final job status", "job", job.ID)
			rec.TraceFinalized = false
		} else {
			crc := int64(crc32.Update(uint32(rec.TraceCrc), crc32.IEEETable, body))
			count, err := m.queries.FinalizeFailedExecutionTrace(ctx, database.FinalizeFailedExecutionTraceParams{
				ID: rec.ID, FailureReason: reason, PreviousOffset: rec.TraceOffset, OutputOffset: end, Crc: crc,
			})
			if err != nil {
				return err
			}
			if count != 1 {
				return fmt.Errorf("execution trace changed")
			}
			rec.TraceOffset, rec.TraceCrc, rec.TraceFinalized = end, crc, true
		}
	}
	result := m.coordinator.Finish(job, common.Failed, failureReason, exitCode, traceOutput(rec))
	if result.CancelRequested {
		return m.finish(ctx, rec, "canceled", "gitlab_canceled")
	}
	if result.State == common.UpdateAcceptedButNotCompleted {
		return river.JobSnooze(5 * time.Second)
	}
	if result.State != common.UpdateSucceeded {
		return m.reconcileTerminal(ctx, rec, job, "GitLab did not confirm final job status")
	}
	return m.finish(ctx, rec, "failed", reason)
}

func traceOutput(rec database.Execution) common.JobTraceOutput {
	if !rec.TraceFinalized {
		return common.JobTraceOutput{}
	}
	return common.JobTraceOutput{Checksum: fmt.Sprintf("crc32:%08x", uint32(rec.TraceCrc)), Bytesize: int(rec.TraceOffset)}
}

func (m *Manager) reconcileTerminal(ctx context.Context, rec database.Execution, job *spec.Job, message string) error {
	status, err := m.coordinator.JobStatus(ctx, job)
	if err != nil {
		return fmt.Errorf("%s", message)
	}
	switch status {
	case "success":
		return m.finish(ctx, rec, "succeeded", "")
	case "failed":
		return m.finish(ctx, rec, "failed", "gitlab_job_failed")
	case "canceled":
		if rec.GithubRunID.Valid {
			run, err := m.dispatcher.Run(ctx, rec.GithubRunID.Int64)
			if err != nil {
				return err
			}
			if run.Status != "completed" {
				if err := m.dispatcher.Cancel(ctx, rec.GithubRunID.Int64); err != nil {
					return err
				}
			}
		}
		return m.finish(ctx, rec, "canceled", "gitlab_canceled")
	}
	return fmt.Errorf("%s", message)
}
