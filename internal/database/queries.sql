-- name: UpsertUser :exec
INSERT INTO users (gitlab_id, username, display_name)
VALUES ($1, $2, $3)
ON CONFLICT (gitlab_id) DO UPDATE SET
    username = EXCLUDED.username,
    display_name = EXCLUDED.display_name,
    updated_at = now();

-- name: CreateSession :exec
INSERT INTO sessions (token_hash, gitlab_id, expires_at)
VALUES ($1, $2, $3);

-- name: GetSessionUser :one
SELECT users.gitlab_id, users.username, users.display_name
FROM sessions JOIN users USING (gitlab_id)
WHERE token_hash = $1 AND expires_at > now();

-- name: DeleteSession :exec
DELETE FROM sessions WHERE token_hash = $1;

-- name: DeleteExpiredSessions :exec
DELETE FROM sessions WHERE expires_at <= now();

-- name: UpsertRunnerManager :exec
INSERT INTO runner_managers (system_id, gitlab_runner_id, executor, tag)
VALUES ($1, $2, $3, $4)
ON CONFLICT (system_id) DO UPDATE SET
    gitlab_runner_id = EXCLUDED.gitlab_runner_id, verified_at = now(), executor = EXCLUDED.executor, tag = EXCLUDED.tag;

-- name: CreateExecution :one
INSERT INTO executions (
    id, gitlab_job_id, gitlab_project_id, gitlab_pipeline_id, runner_system_id,
    job_name, runner_label, payload, failure_reason, deadline_at, executor
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
ON CONFLICT (gitlab_job_id) DO NOTHING
RETURNING *;

-- name: GetExecution :one
SELECT * FROM executions WHERE id = $1;

-- name: ListActiveExecutions :many
SELECT * FROM executions
WHERE runner_system_id = $1 AND state NOT IN ('succeeded', 'failed', 'canceled')
ORDER BY created_at;

-- name: ListActiveExecutionIDs :many
SELECT id FROM executions
WHERE runner_system_id = $1 AND state NOT IN ('succeeded', 'failed', 'canceled');

-- name: CountActiveExecutions :one
SELECT count(*) FROM executions
WHERE runner_system_id = $1 AND state NOT IN ('succeeded', 'failed', 'canceled');

-- name: TransitionExecution :execrows
UPDATE executions SET state = sqlc.arg(next_state), updated_at = now()
WHERE id = sqlc.arg(id) AND state = sqlc.arg(previous_state);

-- name: SetExecutionRun :execrows
UPDATE executions SET github_run_id = $2, state = 'dispatched', updated_at = now()
WHERE id = $1 AND state = 'dispatching';

-- name: FinishExecution :execrows
UPDATE executions
SET state = sqlc.arg(next_state), failure_reason = sqlc.arg(failure_reason),
    payload = NULL, worker_token_hash = NULL, helper_token_hash = NULL, worker_token_expires_at = NULL,
    trace_pending = NULL, trace_last_output = NULL, updated_at = now()
WHERE id = sqlc.arg(id) AND state = sqlc.arg(previous_state);

-- name: SetExecutionFailure :execrows
UPDATE executions SET failure_reason = $2, updated_at = now()
WHERE id = $1 AND state NOT IN ('succeeded', 'failed', 'canceled');

-- name: ListExecutionSummaries :many
SELECT id, gitlab_job_id, gitlab_project_id, gitlab_pipeline_id, job_name,
       runner_label, state, github_run_id, failure_reason, created_at, updated_at, executor
FROM executions
ORDER BY created_at DESC LIMIT 100;

-- name: AuthorizeExecutionWorker :execrows
UPDATE executions SET state = 'running', worker_token_hash = sqlc.arg(token_hash),
    worker_token_expires_at = sqlc.arg(expires_at), helper_token_hash = sqlc.arg(helper_hash), oidc_jti_hash = sqlc.arg(jti_hash),
    updated_at = now()
WHERE id = sqlc.arg(id) AND github_run_id = sqlc.arg(run_id)
  AND state IN ('dispatched', 'running') AND deadline_at > now()
  AND oidc_jti_hash IS DISTINCT FROM sqlc.arg(jti_hash);

-- name: GetWorkerExecution :one
SELECT * FROM executions
WHERE id = $1 AND state IN ('running', 'finishing')
  AND worker_token_hash = $2 AND worker_token_expires_at > now();

-- name: UpdateExecutionTrace :execrows
UPDATE executions SET trace_raw_offset = sqlc.arg(raw_offset),
    trace_offset = sqlc.arg(output_offset), trace_pending = sqlc.arg(pending),
    trace_last_offset = sqlc.arg(last_offset), trace_last_hash = sqlc.arg(last_hash),
    trace_last_output = sqlc.arg(last_output),
    trace_finalized = sqlc.arg(finalized), trace_crc = sqlc.arg(crc),
    updated_at = now()
WHERE id = sqlc.arg(id) AND state = 'running' AND trace_raw_offset = sqlc.arg(previous_raw_offset);

-- name: FinalizeFailedExecutionTrace :execrows
UPDATE executions SET trace_offset = sqlc.arg(output_offset), trace_crc = sqlc.arg(crc),
    trace_pending = NULL, trace_last_offset = NULL, trace_last_hash = NULL,
    trace_last_output = NULL, trace_finalized = TRUE, updated_at = now()
WHERE id = sqlc.arg(id) AND state NOT IN ('succeeded', 'failed', 'canceled')
  AND failure_reason = sqlc.arg(failure_reason) AND trace_offset = sqlc.arg(previous_offset);

-- name: RequestExecutionFinish :execrows
UPDATE executions SET state = 'finishing', exit_code = $2, failure_reason = $3, updated_at = now()
WHERE id = $1 AND state = 'running' AND (trace_finalized OR sqlc.arg(trace_incomplete)::boolean) AND failure_reason = '';

-- name: RecordOIDCNonce :execrows
INSERT INTO execution_oidc_nonces (jti_hash, execution_id)
VALUES ($1, $2) ON CONFLICT DO NOTHING;

-- name: OverviewCounts :one
SELECT
    (SELECT count(*) FROM runner_managers) AS runners,
    (SELECT count(*) FROM executions WHERE state NOT IN ('succeeded', 'failed', 'canceled')) AS active_executions,
    (SELECT count(*) FROM executions) AS total_executions;

-- name: ListRunnerManagers :many
SELECT * FROM runner_managers ORDER BY verified_at DESC;

-- name: UpsertCLAAgreement :one
INSERT INTO cla_agreements (kind, version, text_body, text_sha256, source_url)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (kind, version, text_sha256) DO UPDATE SET source_url = EXCLUDED.source_url
RETURNING id;

-- name: DeactivateCLAAgreements :exec
UPDATE cla_agreements SET active = false WHERE kind = $1 AND id <> $2 AND active;

-- name: ActivateCLAAgreement :exec
UPDATE cla_agreements SET active = true WHERE id = $1;

-- name: ListCLAAgreements :many
SELECT * FROM cla_agreements WHERE active ORDER BY kind;

-- name: GetCLAAgreementForSignature :one
SELECT * FROM cla_agreements WHERE id = $1 AND active FOR SHARE;

-- name: CreateCLASignature :one
INSERT INTO cla_signatures (agreement_id, gitlab_user_id, signer_username, organization, authority_confirmed)
VALUES ($1,$2,$3,$4,$5)
ON CONFLICT (agreement_id, gitlab_user_id, organization) DO NOTHING
RETURNING *;

-- name: GetCLASignature :one
SELECT * FROM cla_signatures WHERE agreement_id = $1 AND gitlab_user_id = $2 AND organization = $3;

-- name: ListUserCLASignatures :many
SELECT s.id, s.agreement_id, a.kind, a.version, a.text_sha256, a.active,
       s.gitlab_user_id, s.signer_username, s.organization, s.signed_at
FROM cla_signatures s JOIN cla_agreements a ON a.id = s.agreement_id
WHERE s.gitlab_user_id = $1 ORDER BY s.signed_at DESC;

-- name: ListAllCLASignatures :many
SELECT s.id, s.agreement_id, a.kind, a.version, a.text_sha256, a.active,
       s.gitlab_user_id, s.signer_username, s.organization, s.signed_at
FROM cla_signatures s JOIN cla_agreements a ON a.id = s.agreement_id
WHERE s.id > $1 ORDER BY s.id LIMIT 1000;

-- name: CreateAuditEvent :exec
INSERT INTO audit_events (actor_gitlab_id, event_type, subject, details)
VALUES ($1, $2, $3, $4);

-- name: ListAuditEvents :many
SELECT * FROM audit_events ORDER BY id DESC LIMIT 100;

-- name: GetHelperExecution :one
SELECT * FROM executions
WHERE id = $1 AND state = 'running' AND helper_token_hash = $2 AND worker_token_expires_at > now();

-- name: GetArtifactReceipt :one
SELECT sha256 FROM execution_artifacts WHERE execution_id = $1 AND artifact_index = $2;

-- name: RecordArtifactReceipt :exec
INSERT INTO execution_artifacts(execution_id, artifact_index, sha256)
VALUES ($1,$2,$3) ON CONFLICT DO NOTHING;

-- name: HasActiveICLA :one
SELECT EXISTS(
    SELECT 1 FROM cla_signatures s JOIN cla_agreements a ON a.id=s.agreement_id
    WHERE s.gitlab_user_id=$1 AND a.kind='icla' AND a.active
);

-- name: HasActiveCCLA :one
SELECT EXISTS(
    SELECT 1 FROM cla_signatures s JOIN cla_agreements a ON a.id=s.agreement_id
    WHERE s.organization=$1 AND s.authority_confirmed AND a.kind='ccla' AND a.active
);

-- name: DeleteVerifiedEmails :exec
DELETE FROM verified_gitlab_emails WHERE gitlab_id = $1;

-- name: AddVerifiedEmail :exec
INSERT INTO verified_gitlab_emails (gitlab_id, email_hash) VALUES ($1, $2);

-- name: ResolveVerifiedEmail :one
SELECT count(*) AS matches, COALESCE(min(gitlab_id), 0)::bigint AS gitlab_id
FROM verified_gitlab_emails WHERE email_hash = $1;

-- name: ListObservedProjectIDs :many
SELECT DISTINCT gitlab_project_id FROM executions;
