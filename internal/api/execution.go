package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"hash/crc32"
	"io"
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

type ExecutionAPI struct {
	pool        *pgxpool.Pool
	queries     *database.Queries
	cipher      *execution.PayloadCipher
	verifier    OIDCVerifier
	coordinator TraceCoordinator
	gitlabURL   string
}

func NewExecutionAPI(pool *pgxpool.Pool, cfg config.Config, verifier OIDCVerifier, coordinator TraceCoordinator) (*ExecutionAPI, error) {
	cipher, err := execution.NewPayloadCipher(cfg.Runner.PayloadKey)
	if err != nil {
		return nil, err
	}
	return &ExecutionAPI{pool: pool, queries: database.New(pool), cipher: cipher, verifier: verifier, coordinator: coordinator, gitlabURL: cfg.GitLab.BaseURL}, nil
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
		ID: id, TokenHash: digest([]byte(token)), RunID: rec.GithubRunID,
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
	json.NewEncoder(w).Encode(map[string]string{"token": token})
}

func (a *ExecutionAPI) worker(w http.ResponseWriter, r *http.Request, allowFinishing bool) (database.Execution, bool) {
	token := bearer(r)
	if len(token) != 32 {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return database.Execution{}, false
	}
	rec, err := a.queries.GetWorkerExecution(r.Context(), database.GetWorkerExecutionParams{ID: chi.URLParam(r, "id"), WorkerTokenHash: digest([]byte(token))})
	if err != nil || (rec.State != "running" && !allowFinishing) {
		http.Error(w, "Unauthorized or execution ended", http.StatusUnauthorized)
		return database.Execution{}, false
	}
	return rec, true
}

func (a *ExecutionAPI) job(w http.ResponseWriter, rec database.Execution) (*spec.Job, bool) {
	job, err := a.cipher.Open(rec.ID, rec.Payload)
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
	cfg, err := upstream.ValidateJob(job, rec.RunnerLabel, a.gitlabURL)
	if err != nil {
		http.Error(w, "Unsupported job", http.StatusUnprocessableEntity)
		return
	}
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
	script, err := upstream.Script(r.Context(), job, stage)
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
	if offset > 64<<20 || int64(len(chunk)) > (64<<20)-offset {
		http.Error(w, "Trace limit exceeded", http.StatusRequestEntityTooLarge)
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
	pending, err := a.cipher.OpenTrace(rec.ID, rec.TracePending)
	if err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	masked, remainder := execution.MaskChunk(pending, chunk, execution.MaskedValues(job), final)
	end := rec.TraceOffset + int64(len(masked))
	if len(masked) > 0 {
		result := a.coordinator.PatchTrace(job, masked, int(rec.TraceOffset))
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
		Pending: a.cipher.SealTrace(rec.ID, remainder), LastOffset: pgtype.Int8{Int64: offset, Valid: true},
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
		ExitCode *int32 `json:"exit_code"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&input); err != nil || input.ExitCode == nil || *input.ExitCode < 0 || *input.ExitCode > 255 {
		http.Error(w, "Invalid exit code", http.StatusBadRequest)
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
	if rec.State == "finishing" && rec.ExitCode.Valid && rec.ExitCode.Int32 == *input.ExitCode {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if !rec.TraceFinalized || rec.State != "running" {
		http.Error(w, "Execution is not ready to finish", http.StatusConflict)
		return
	}
	n, err := a.queries.RequestExecutionFinish(ctx, database.RequestExecutionFinishParams{ID: rec.ID, ExitCode: pgtype.Int4{Int32: *input.ExitCode, Valid: true}})
	if err != nil || n != 1 {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}
