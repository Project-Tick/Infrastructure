# Foreman 3.0

GitLab integration and CI/CD automation for Project Tick. This is a new Go implementation of Foreman, with an embedded Vue and Pajamas interface.

Foreman 3 includes GitLab OAuth, PostgreSQL-backed sessions, River scheduling, the upstream GitLab Runner 19.7 coordinator, GitHub App workflow dispatch, OIDC worker authorization, Bash generation and live masked traces. The initial execution path supports ordinary Linux container jobs. Versioned CLA documents, individual and corporate signatures, exports and audit records are also implemented. Artifacts, dependencies, services, cache, Windows/macOS execution, merge request CLA enforcement and RPM packaging remain in development. See [architecture](docs/architecture.md).

## Local development

Requires Go 1.27.5, Node.js (Vite 8 compatible), npm, and PostgreSQL.

1. Copy `config.example.yaml` to `config.yaml` and configure a dedicated PostgreSQL database.
2. Run `make build`.
3. Run `bin/foreman -config config.yaml migrate` and then `bin/foreman -config config.yaml serve`.
4. Open http://127.0.0.1:8080.

To log in, register a confidential GitLab OAuth application with the `read_user` scope. Set its redirect URI to the configured HTTP base URL followed by `/auth/gitlab/callback` and fill in the two OAuth fields.

Regenerate SQL queries with sqlc v1.31.1 using `make generate`. Run `go test ./...` for protocol and masking tests. The durable execution integration test uses an isolated PostgreSQL database via `FOREMAN_TEST_DATABASE_URL`.

## Production

The GitLab project is `pt/infrastructure/foreman`. The production hostname is `builds.projecttick.org`; repository SSH is available at `ssh.gitlab.projecttick.org`.

Configuration lives at `/etc/foreman/config.yaml`. Restrict it to root and the Foreman service group (mode 0640). The example includes credential slots for integrations. GitHub installation access tokens are obtained dynamically with the GitHub App private key. Set `gitlab.admin_user_ids` to the numeric GitLab user IDs that may see runner and execution data.

The native systemd unit runs migrations and starts the single binary on port 8080. See `packaging/systemd/foreman.service` and `packaging/Caddyfile`. RPM packaging and automatic update activation are pending.

Production OAuth redirect URI: `https://builds.projecttick.org/auth/gitlab/callback`.

## Runner configuration

- Create a GitLab runner and insert its authentication token in `gitlab.runner_token`. `bin/foreman -config config.yaml verify-runner` verifies it. Keep the manager system ID and base64-encoded 32-byte payload encryption key stable.
- Create a GitHub App installed on the repository associated with the software project, granting Actions read/write permissions. Set the App ID, installation ID, repository name, numeric repository ID and private key path. Install `workflows/execute.yml` at `.github/workflows/execute.yml` in that repository.
- Set the GitHub workflow ref and OIDC audience. The supplied workflow's Foreman URL and audience are `https://builds.projecttick.org`. Use a trusted workflow ref and limit repository write access.
- Set the allowed GitLab project IDs and hosted runner labels, default label and concurrency limit. The initial container executor supports Ubuntu VM runners. The single-CPU `ubuntu-slim` environment does not provide Docker-in-Docker, so it is not yet executable.
- Set `runner.enabled: true` once the integrations are configured and the workflow is installed. Polling is disabled by default. GitHub installation tokens and runner authentication tokens stay on Foreman. Worker tokens are bound to a single execution and expire at its deadline.
- Use a GitLab API token that can read the configured jobs to reconcile ambiguous status updates after network failures. GitHub Actions execution must concern development, testing, deployment, or publication of the software project associated with the workflow repository, in accordance with the [GitHub Actions terms](https://docs.github.com/en/site-policy/github-terms/github-terms-for-additional-products-and-features).

The initial executor rejects unsupported job inputs, native steps, services, cache, artifacts, dependencies, external secrets, hooks and unsupported image/source options before dispatch. It does not claim full Runner compatibility.

## CLA

Configure the canonical legal repository (`https://gitlab.projecttick.org/pt/legal`) and each actual agreement's kind, version, ref and file path under `cla.agreements`. Run `bin/foreman -config config.yaml sync-cla` to import the documents. A changed document digest creates a new active agreement and preserves the historical signature records.

Signed-in GitLab users can review the agreement and affirm their signature in the CLA view. Corporate signatures include the organization and the signer's explicit authority confirmation. Administrator signature export uses `/api/v1/cla/signatures/export?after_id=0` with cursor pagination. Audit events are available at `/api/v1/audit/events`. Merge request compliance and project/group policy enforcement will be integrated after verified commit-author identity resolution.

## Licensing

The Foreman 3 license decision is pending. Foreman 2's license and implementation are preserved in its archive.
