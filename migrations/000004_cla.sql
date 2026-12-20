CREATE TABLE cla_agreements (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    kind text NOT NULL CHECK (kind IN ('icla', 'ccla')),
    version text NOT NULL,
    text_body text NOT NULL,
    text_sha256 text NOT NULL CHECK (length(text_sha256) = 64),
    source_url text NOT NULL,
    active boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (kind, version, text_sha256)
);

CREATE UNIQUE INDEX cla_agreements_active_kind_idx ON cla_agreements (kind) WHERE active;

CREATE TABLE cla_signatures (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    agreement_id bigint NOT NULL REFERENCES cla_agreements (id) ON DELETE RESTRICT,
    gitlab_user_id bigint NOT NULL REFERENCES users (gitlab_id) ON DELETE RESTRICT,
    signer_username text NOT NULL,
    organization text NOT NULL DEFAULT '',
    authority_confirmed boolean NOT NULL DEFAULT false,
    signed_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (agreement_id, gitlab_user_id, organization)
);

CREATE TABLE audit_events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    actor_gitlab_id bigint REFERENCES users (gitlab_id) ON DELETE RESTRICT,
    event_type text NOT NULL,
    subject text NOT NULL,
    details jsonb NOT NULL DEFAULT '{}',
    created_at timestamptz NOT NULL DEFAULT now()
);
