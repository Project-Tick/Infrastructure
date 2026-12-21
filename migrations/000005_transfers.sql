ALTER TABLE executions ADD COLUMN helper_token_hash bytea;

CREATE TABLE execution_artifacts (
    execution_id text NOT NULL REFERENCES executions (id) ON DELETE CASCADE,
    artifact_index integer NOT NULL,
    sha256 text NOT NULL,
    uploaded_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (execution_id, artifact_index)
);
