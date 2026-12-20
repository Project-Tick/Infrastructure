CREATE TABLE runner_managers (
    system_id text PRIMARY KEY,
    gitlab_runner_id bigint NOT NULL,
    verified_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE executions (
    id text PRIMARY KEY,
    gitlab_job_id bigint NOT NULL UNIQUE,
    gitlab_project_id bigint NOT NULL,
    gitlab_pipeline_id bigint NOT NULL,
    runner_system_id text NOT NULL REFERENCES runner_managers (system_id),
    job_name text NOT NULL,
    runner_label text NOT NULL,
    state text NOT NULL DEFAULT 'received' CHECK (state IN (
        'received', 'acknowledged', 'dispatching', 'dispatched', 'running',
        'finishing', 'succeeded', 'failed', 'canceled'
    )),
    payload bytea,
    failure_reason text NOT NULL DEFAULT '',
    github_run_id bigint UNIQUE,
    trace_offset bigint NOT NULL DEFAULT 0,
    deadline_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CHECK (trace_offset >= 0),
    CHECK (state IN ('succeeded', 'failed', 'canceled') OR payload IS NOT NULL)
);

CREATE INDEX executions_active_idx ON executions (runner_system_id, deadline_at)
WHERE state NOT IN ('succeeded', 'failed', 'canceled');
