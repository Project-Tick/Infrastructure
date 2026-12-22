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

package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"hash/crc32"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"gitlab.com/gitlab-org/gitlab-runner/common"
	"gitlab.com/gitlab-org/gitlab-runner/common/spec"

	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/config"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/database"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/execution"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/runner/upstream"
)

type OIDCVerifier interface {
	Verify(context.Context, string, int64) (string, error)
}
type TraceCoordinator interface {
	PatchTrace(*spec.Job, []byte, int) common.PatchTraceResult
}

type runnerRuntime struct {
	transfers                 TransferCoordinator
	cipher                    *execution.PayloadCipher
	coordinator               TraceCoordinator
	cacheDir, artifactDir     string
	maxTransfer, maxCache     int64
	privileged                bool
	servicesPrivileged        *bool
	allowedPrivilegedImages   []string
	allowedPrivilegedServices []string
}
type ExecutionAPI struct {
	pool      *pgxpool.Pool
	queries   *database.Queries
	verifier  OIDCVerifier
	gitlabURL string
	runners   map[string]runnerRuntime
}

func NewExecutionAPI(pool *pgxpool.Pool, cfg config.Config, verifier OIDCVerifier, coordinator TraceCoordinator) (*ExecutionAPI, error) {
	a := &ExecutionAPI{pool: pool, queries: database.New(pool), verifier: verifier, gitlabURL: cfg.GitLab.BaseURL, runners: make(map[string]runnerRuntime)}
	if err := a.AddRunner(cfg.Runner, coordinator); err != nil {
		return nil, err
	}
	return a, nil
}

func (a *ExecutionAPI) AddRunner(profile config.RunnerConfig, coordinator TraceCoordinator) error {
	cipher, err := execution.NewPayloadCipher(profile.PayloadKey)
	if err != nil {
		return err
	}
	transfer, _ := coordinator.(TransferCoordinator)
	maxTransfer := profile.MaxTransferBytes
	if maxTransfer == 0 {
		maxTransfer = 512 << 20
	}
	maxCache := profile.MaxCacheBytes
	if maxCache == 0 {
		maxCache = 4 << 30
	}
	a.runners[profile.SystemID] = runnerRuntime{cipher: cipher, coordinator: coordinator, transfers: transfer, cacheDir: profile.CacheDirectory, artifactDir: profile.ArtifactDirectory, maxTransfer: maxTransfer, maxCache: maxCache, privileged: profile.Privileged, servicesPrivileged: profile.ServicesPrivileged, allowedPrivilegedImages: profile.AllowedPrivilegedImages, allowedPrivilegedServices: profile.AllowedPrivilegedServices}
	return nil
}

func (a *ExecutionAPI) runtime(w http.ResponseWriter, rec database.Execution) (runnerRuntime, bool) {
	runtime, ok := a.runners[rec.RunnerSystemID]
	if !ok {
		http.Error(w, "Runner profile unavailable", http.StatusServiceUnavailable)
	}
	return runtime, ok
}

func (a *ExecutionAPI) Routes(r chi.Router) {
	r.Route("/api/v1/executions/{id}", func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Cache-Control", "no-store")
				next.ServeHTTP(w, r)
			})
		})
		r.Post("/auth", a.auth)
		r.Get("/config", a.config)
		r.Get("/script", a.script)
		r.Patch("/trace", a.trace)
		r.Post("/heartbeat", a.heartbeat)
		r.Post("/finish", a.finish)
		a.transferRoutes(r)
	})
}

func bearer(r *http.Request) string {
	scheme, value, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || len(value) > 16384 || strings.ContainsAny(value, " \t\r\n") {
		return ""
	}
	return value
}

func digest(value []byte) []byte { sum := sha256.Sum256(value); return sum[:] }

func (a *ExecutionAPI) auth(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := chi.URLParam(r, "id")
	raw := bearer(r)
	if raw == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	rec, err := a.queries.GetExecution(ctx, id)
	if err != nil || !rec.GithubRunID.Valid || (rec.State != "dispatched" && rec.State != "running") {
		http.Error(w, "Execution is not available", http.StatusConflict)
		return
	}
	jti, err := a.verifier.Verify(ctx, raw, rec.GithubRunID.Int64)
	if err != nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	lock, err := execution.Lock(ctx, a.pool, id)
	if err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	defer lock.Rollback(context.WithoutCancel(ctx))
	token := execution.NewID()
	helperToken := execution.NewID()
	q := a.queries.WithTx(lock)
	n, err := q.RecordOIDCNonce(ctx, database.RecordOIDCNonceParams{JtiHash: digest([]byte(jti)), ExecutionID: id})
	if err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	if n != 1 {
		http.Error(w, "OIDC token already used", http.StatusConflict)
		return
	}
	n, err = q.AuthorizeExecutionWorker(ctx, database.AuthorizeExecutionWorkerParams{
		ID: id, TokenHash: digest([]byte(token)), HelperHash: digest([]byte(helperToken)), RunID: rec.GithubRunID,
		ExpiresAt: rec.DeadlineAt, JtiHash: digest([]byte(jti)),
	})
	if err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	if n != 1 {
		http.Error(w, "Execution authorization rejected", http.StatusConflict)
		return
	}
	if err := lock.Commit(ctx); err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"token": token, "helper_token": helperToken})
}

func (a *ExecutionAPI) worker(w http.ResponseWriter, r *http.Request, allowFinishing bool) (database.Execution, bool) {
	token := bearer(r)
	if len(token) != 32 {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return database.Execution{}, false
	}
	rec, err := a.queries.GetWorkerExecution(r.Context(), database.GetWorkerExecutionParams{ID: chi.URLParam(r, "id"), WorkerTokenHash: digest([]byte(token))})
	if err != nil || (rec.State == "running" && rec.FailureReason != "") || (rec.State != "running" && !allowFinishing) {
		http.Error(w, "Unauthorized or execution ended", http.StatusUnauthorized)
		return database.Execution{}, false
	}
	return rec, true
}

func (a *ExecutionAPI) job(w http.ResponseWriter, rec database.Execution) (*spec.Job, bool) {
	runtime, ok := a.runtime(w, rec)
	if !ok {
		return nil, false
	}
	job, err := runtime.cipher.Open(rec.ID, rec.Payload)
	if err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return nil, false
	}
	return job, true
}

func (a *ExecutionAPI) config(w http.ResponseWriter, r *http.Request) {
	rec, ok := a.worker(w, r, false)
	if !ok {
		return
	}
	job, ok := a.job(w, rec)
	if !ok {
		return
	}
	cfg, err := upstream.ValidateForExecutor(job, rec.RunnerLabel, a.gitlabURL, rec.Executor, rec.ID)
	if err != nil {
		http.Error(w, "Unsupported job", http.StatusUnprocessableEntity)
		return
	}
	runtime, ok := a.runtime(w, rec)
	if !ok {
		return
	}
	cfg.ApplyDockerPrivileges(runtime.privileged, runtime.servicesPrivileged, runtime.allowedPrivilegedImages, runtime.allowedPrivilegedServices)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(cfg)
}

func (a *ExecutionAPI) script(w http.ResponseWriter, r *http.Request) {
	rec, ok := a.worker(w, r, false)
	if !ok {
		return
	}
	job, ok := a.job(w, rec)
	if !ok {
		return
	}
	stage := common.StepToBuildStage(spec.Step{Name: spec.StepNameScript})
	switch r.URL.Query().Get("stage") {
	case "", "script":
	case "after_script":
		stage = common.BuildStageAfterScript
	default:
		http.Error(w, "Invalid script stage", http.StatusBadRequest)
		return
	}
	status := r.URL.Query().Get("status")
	if status != "" && (stage != common.BuildStageAfterScript || (status != "success" && status != "failed")) {
		http.Error(w, "Invalid job status", http.StatusBadRequest)
		return
	}
	script, err := upstream.ScriptForExecutor(r.Context(), job, stage, status, rec.Executor, rec.ID)
	if err != nil {
		http.Error(w, "Script unavailable", http.StatusUnprocessableEntity)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	io.WriteString(w, script)
}

func (a *ExecutionAPI) trace(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	// Authenticate before taking a database advisory lock.
	if _, ok := a.worker(w, r, false); !ok {
		return
	}
	offset, err := strconv.ParseInt(r.Header.Get("X-Foreman-Offset"), 10, 64)
	final := r.Header.Get("X-Foreman-Final") == "true"
	chunk, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil || offset < 0 || readErr != nil || (len(chunk) == 0 && !final) {
		http.Error(w, "Invalid trace chunk", http.StatusBadRequest)
		return
	}
	if offset > math.MaxInt64-int64(len(chunk)) {
		http.Error(w, "Invalid trace offset", http.StatusBadRequest)
		return
	}
	lock, err := execution.Lock(ctx, a.pool, chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	defer lock.Rollback(context.WithoutCancel(ctx))
	rec, ok := a.worker(w, r, false)
	if !ok {
		return
	}
	marker := byte(0)
	if final {
		marker = 1
	}
	hash := digest(append([]byte{marker}, chunk...))
	if rec.TraceLastOffset.Valid && rec.TraceLastOffset.Int64 == offset && subtle.ConstantTimeCompare(rec.TraceLastHash, hash) == 1 {
		traceResponse(w, rec.TraceRawOffset, rec.TraceLastOutput)
		return
	}
	if offset != rec.TraceRawOffset || rec.TraceFinalized {
		w.Header().Set("X-Foreman-Offset", strconv.FormatInt(rec.TraceRawOffset, 10))
		http.Error(w, "Trace offset conflict", http.StatusConflict)
		return
	}
	job, ok := a.job(w, rec)
	if !ok {
		return
	}
	runtime, ok := a.runtime(w, rec)
	if !ok {
		return
	}
	pending, err := runtime.cipher.OpenTrace(rec.ID, rec.TracePending)
	if err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	masked, remainder := execution.MaskChunk(pending, chunk, execution.MaskedValues(job), final)
	masked = execution.LimitTrace(masked, rec.TraceOffset, execution.TraceOutputLimit, final)
	end := rec.TraceOffset + int64(len(masked))
	if len(masked) > 0 {
		result := runtime.coordinator.PatchTrace(job, masked, int(rec.TraceOffset))
		// A retry after a database failure can encounter the same already
		// acknowledged range. Accept only the exact expected end offset.
		if result.CancelRequested {
			http.Error(w, "Execution canceled", http.StatusConflict)
			return
		}
		if (result.State != common.PatchSucceeded && result.State != common.PatchRangeMismatch) || int64(result.SentOffset) != end {
			http.Error(w, "GitLab trace unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	rawEnd := offset + int64(len(chunk))
	n, err := a.queries.UpdateExecutionTrace(ctx, database.UpdateExecutionTraceParams{
		ID: rec.ID, PreviousRawOffset: rec.TraceRawOffset, RawOffset: rawEnd, OutputOffset: end,
		Pending: runtime.cipher.SealTrace(rec.ID, remainder), LastOffset: pgtype.Int8{Int64: offset, Valid: true},
		LastHash: hash, LastOutput: masked, Finalized: final, Crc: int64(crc32.Update(uint32(rec.TraceCrc), crc32.IEEETable, masked)),
	})
	if err != nil || n != 1 {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	traceResponse(w, rawEnd, masked)
}

func traceResponse(w http.ResponseWriter, offset int64, body []byte) {
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Foreman-Offset", strconv.FormatInt(offset, 10))
	w.Write(body)
}

func (a *ExecutionAPI) heartbeat(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.worker(w, r, false); ok {
		w.WriteHeader(http.StatusNoContent)
	}
}

func (a *ExecutionAPI) finish(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if _, ok := a.worker(w, r, true); !ok {
		return
	}
	var input struct {
		ExitCode        *int32 `json:"exit_code"`
		FailureReason   string `json:"failure_reason"`
		TraceIncomplete bool   `json:"trace_incomplete"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&input); err != nil || input.ExitCode == nil || *input.ExitCode < 0 || *input.ExitCode > 255 {
		http.Error(w, "Invalid exit code", http.StatusBadRequest)
		return
	}
	if input.FailureReason != "" && (input.FailureReason != string(common.JobExecutionTimeout) || *input.ExitCode == 0) {
		http.Error(w, "Invalid failure reason", http.StatusBadRequest)
		return
	}
	lock, err := execution.Lock(ctx, a.pool, chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	defer lock.Rollback(context.WithoutCancel(ctx))
	rec, ok := a.worker(w, r, true)
	if !ok {
		return
	}
	if rec.State == "finishing" && rec.ExitCode.Valid && rec.ExitCode.Int32 == *input.ExitCode && rec.FailureReason == input.FailureReason && (rec.TraceFinalized || input.TraceIncomplete) {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if (!rec.TraceFinalized && !input.TraceIncomplete) || rec.State != "running" {
		http.Error(w, "Execution is not ready to finish", http.StatusConflict)
		return
	}
	n, err := a.queries.RequestExecutionFinish(ctx, database.RequestExecutionFinishParams{ID: rec.ID, ExitCode: pgtype.Int4{Int32: *input.ExitCode, Valid: true}, FailureReason: input.FailureReason, TraceIncomplete: input.TraceIncomplete})
	if err != nil || n != 1 {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}
