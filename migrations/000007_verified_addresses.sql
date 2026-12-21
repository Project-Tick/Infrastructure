CREATE TABLE verified_gitlab_emails (
    gitlab_id bigint NOT NULL REFERENCES users (gitlab_id) ON DELETE CASCADE,
    email_hash bytea NOT NULL,
    PRIMARY KEY (gitlab_id, email_hash)
);
CREATE INDEX verified_gitlab_emails_hash_idx ON verified_gitlab_emails (email_hash);
