ALTER TABLE executions
    ADD COLUMN worker_token_hash bytea,
    ADD COLUMN worker_token_expires_at timestamptz,
    ADD COLUMN oidc_jti_hash bytea,
    ADD COLUMN trace_raw_offset bigint NOT NULL DEFAULT 0 CHECK (trace_raw_offset >= 0),
    ADD COLUMN trace_pending bytea,
    ADD COLUMN trace_last_offset bigint,
    ADD COLUMN trace_last_hash bytea,
    ADD COLUMN trace_last_output bytea,
    ADD COLUMN trace_finalized boolean NOT NULL DEFAULT false,
    ADD COLUMN trace_crc bigint NOT NULL DEFAULT 0,
    ADD COLUMN exit_code integer;

CREATE TABLE execution_oidc_nonces (
    jti_hash bytea PRIMARY KEY,
    execution_id text NOT NULL REFERENCES executions (id) ON DELETE CASCADE
);
