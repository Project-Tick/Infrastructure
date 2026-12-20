CREATE TABLE users (
    gitlab_id bigint PRIMARY KEY,
    username text NOT NULL,
    display_name text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE sessions (
    token_hash bytea PRIMARY KEY,
    gitlab_id bigint NOT NULL REFERENCES users (gitlab_id) ON DELETE CASCADE,
    expires_at timestamptz NOT NULL
);

CREATE INDEX sessions_expires_at_idx ON sessions (expires_at);
