# Foreman 3.0

GitLab integration and CI/CD automation for GitLab projects and groups. This is a new Go implementation of Foreman, with an embedded Vue and Pajamas interface.

Foreman 3 includes GitLab OAuth, PostgreSQL-backed sessions, River scheduling, the upstream GitLab Runner 19.7 coordinator, GitHub App workflow dispatch, OIDC worker authorization, Bash and PowerShell generation and live masked traces. The Linux VM executor supports container images, services, cache, artifact transfers and GitLab Pages artifacts with the official Runner helper. Versioned CLA documents, signatures, merge-request checks, exports and audit records are implemented. The native Omnibus packaging project includes Cinc-based configuration and PostgreSQL management. Linux shell, macOS and Windows execution paths are implemented; hosted-platform integration testing and complete Runner parity remain in development. See [architecture](docs/architecture.md).

## Local development

Requires Go 1.27.5, Node.js (Vite 8 compatible), npm, and PostgreSQL.

1. Copy `config.example.yaml` to `config.yaml` and configure a dedicated PostgreSQL database.
2. Run `make build`.
3. Run `bin/foreman -config config.yaml migrate` and then `bin/foreman -config config.yaml serve`.
4. Open http://127.0.0.1:8080. For an isolated local dashboard without OAuth, start with `bin/foreman -config config.yaml -local-preview serve` and use Open local preview. The mode requires loopback HTTP and disabled external integrations.

To log in, register a confidential GitLab OAuth application with the `read_user` and `read_api` scopes. Set its redirect URI to the configured HTTP base URL followed by `/auth/gitlab/callback` and fill in the two OAuth fields. Add your GitLab user ID to `gitlab.admin_user_ids` for Foreman dashboard administration. This is a Foreman permission and requires no GitLab administrator role.

Regenerate SQL queries with sqlc v1.31.1 using `make generate`. Run `go test ./...` for protocol and masking tests. The durable execution integration test uses an isolated PostgreSQL database via `FOREMAN_TEST_DATABASE_URL`.

## CI security and compliance

The Foreman pipeline runs GitLab Secret Detection, SAST (including Advanced SAST on Ultimate), and SBOM-based Dependency Scanning on branches and merge requests using the `foreman` Docker runner. The build exports `go.graph` for accurate Go dependency analysis, and the dependency scanner also discovers the npm and Omnibus lockfiles. GitLab receives security and CycloneDX reports for vulnerability and license management. Self-managed GitLab administrators must enable package metadata synchronization for the Go, npm, and RubyGems ecosystems. Configure compliance frameworks and merge request approval policies in GitLab to enforce security and license requirements. Scanner jobs retain their upstream failure policies.

## Production

The GitLab project is `pt/infrastructure/foreman`. The production hostname is `builds.projecttick.org`; repository SSH is available at `ssh.gitlab.projecttick.org`.

Configuration lives at `/etc/foreman/config.yaml`. Restrict it to root and the Foreman service group (mode 0640). The example includes credential slots for integrations. GitHub installation access tokens are obtained dynamically with the GitHub App private key. Set `gitlab.admin_user_ids` to the numeric GitLab user IDs that may see runner and execution data.

The initial deployment uses the statically linked Go executable with the native systemd service in `packaging/systemd/foreman.service`. Build the frontend and the Linux binary, install it at `/opt/foreman/bin/foreman`, and create `/etc/foreman/config.yaml` from the example with a dedicated PostgreSQL database. The service runs database migrations before starting. A system account named `foreman` owns `/var/lib/foreman` and reads the root-owned configuration (mode 0640).

The Omnibus package is an optional build while its full package validation is pending. Build on the target distribution and architecture with `packaging/omnibus/build.sh`. It installs under `/opt/foreman` and provides `foreman-ctl reconfigure`, `start`, `stop`, `restart`, `status`, `tail` and `backup`. Cinc Client converges configuration and native systemd units. A fresh package installation creates its own PostgreSQL cluster on a private Unix socket. Set `database.url` before reconfigure to use an existing PostgreSQL service. The direct installation supports binary updates through `foreman-update-binary.timer`. Configure `update.enabled: true`, `update.mode: binary`, the target project ID, protected branch and `update.job: build`. The updater retrieves only the Linux executable from the successful push pipeline for the current protected branch head. It runs the fetch under the service account, installs the executable atomically, restarts systemd, checks readiness and restores the previous executable if activation fails. The optional `update.baseline_sha` skips a revision already deployed manually. Package-based updates use `update.mode: rpm`, `update.job: package` and the Omnibus updater. Database migrations are forward-only.

Set `http.base_url` to the public HTTPS origin and configure Caddy to reverse proxy to 127.0.0.1:8080. The OAuth callback is the public origin followed by `/auth/gitlab/callback`.

## Runner configuration

Create runners in your GitLab project's or group's runner settings. Instance administrator privileges are unnecessary. Set `gitlab.base_url` to the GitLab instance origin (for example GitLab.com, GNOME GitLab or KDE Invent). Each enabled profile needs its own runner authentication token, stable system ID, allowed hosted runner labels and concurrency limit. Disable untagged jobs in GitLab runner settings.

| GitLab runner tag | Executor | Example hosted label |
| --- | --- | --- |
| `foreman` | Linux Docker | `ubuntu-24.04` |
| `foreman-shell` | Linux Bash | `ubuntu-latest` |
| `foreman-win32` | Windows PowerShell | `windows-latest` |
| `foreman-osx` | macOS Bash | `macos-latest` |

Example job configuration for a native Windows build:

```yaml
build-windows:
  tags: [foreman-win32]
  variables:
    FOREMAN_RUNNER: windows-latest
  script:
    - cmake -S . -B build
    - cmake --build build
```

Set `FOREMAN_RUNNER` in a job to override the default label within the selected profile's platform and allowlist. Shell profiles reject `image` and Docker services. Use a separate runner registration per profile. An empty project allowlist delegates scope to GitLab's registration; a nonempty list restricts it further. Use the `runners` examples in config.example.yaml and keep the base64-encoded 32-byte payload encryption key stable.

For a trusted group runner that requires full Docker privileges, use its group runner authentication token and set the following in its Docker profile. GitLab's group registration determines which projects can schedule jobs. Empty privileged image lists allow every build and service image.

```yaml
allowed_project_ids: []
privileged: true
allowed_privileged_images: []
services_privileged: true
allowed_privileged_services: []
```

Create a GitHub App installed on the repository associated with the software project, with Actions read/write permissions. Configure the App ID, installation ID, private key path, repository name and numeric ID, workflow ref and OIDC audience. Install `.github/workflows/execute.yml` in that repository. The public Foreman URL and audience are provided by the server during workflow dispatch. GitHub installation and GitLab runner tokens stay on Foreman. Enable profiles only after setup, and run `foreman-ctl verify-runner`.

Use a GitLab API token scoped to the target project or group for job reconciliation. GitHub Actions use must comply with the [GitHub Actions terms](https://docs.github.com/en/site-policy/github-terms/github-terms-for-additional-products-and-features).

The execution workflow uses the pinned official GitLab Runner helper v19.7.0 for archive formats and dependency extraction. Artifact and report uploads are forwarded to GitLab with the coordinator's job token. Live traces preserve complete lines and UTF-8 characters across transfer boundaries, mask secrets before forwarding output, and stream unusually long lines in bounded segments. All executor workflows emit GitLab-compatible timed sections and job outcomes. Each job trace includes a direct GitHub Actions workflow run URL. Foreman also reports orchestration failures and execution deadlines directly to the coordinator. The central cache uses project- and protected-ref-scoped keys, fallback keys and configured storage limits. Linux services share a dedicated Docker network, aliases and the job workspace. The build image pull overlaps cache/dependency restoration, and service health checks run concurrently. Docker jobs use the configured image user and prepare writable checkout and temporary directories before execution. Cache compression supports zip, zipzstd and tarzstd plus compression levels. Docker profiles support `privileged: true` for build and service containers, `allowed_privileged_images` and `allowed_privileged_services` image patterns, and an optional `services_privileged` override. Existing service-only allowlists remain supported. Privileged mode is disabled by default. Use a trusted project or group runner because privileged containers can gain access to the hosted VM and its job-control credentials. The host Docker socket is not mounted. GitLab evaluates Pages jobs and publishes their uploaded public-directory artifacts.

### GitLab CI/CD compatibility

GitLab evaluates pipeline-level keywords, including `workflow`, `rules`, `include`, `extends`, `stages`, `needs`, `parallel`, `trigger`, `retry`, `allow_failure`, `environment`, `resource_group`, and pipeline inputs. Foreman executes the job returned by the coordinator.

| Executor feature | Current support |
| --- | --- |
| `script`, `before_script`, `after_script`, variables | Bash and PowerShell through upstream shell generation. Includes file variables, `AFTER_SCRIPT_IGNORE_ERRORS`, `RUNNER_SCRIPT_TIMEOUT`, and `RUNNER_AFTER_SCRIPT_TIMEOUT`. Docker stage timeouts use the build image's `timeout` utility; images without it require that utility for explicit stage timeouts. |
| Job `inputs` | Upstream typed interpolation for scripts, images, services, cache and artifacts before job persistence. Interpolation of sensitive inputs is unsupported upstream. |
| `run` | GitLab Functions through the official Step Runner v0.46.0 compatibility CLI, installed with pinned checksums. Native gRPC execution is pending. The compatibility CLI exposes only the upstream-supported environment and job-variable prefixes to expressions. |
| `image:docker`, `services:docker` | Platform and user overrides, entrypoints, service commands, aliases and pull policies. Non-native image architectures require emulation on the selected hosted runner. Shell profiles reject container options. |
| Service health and debug logs | `HEALTHCHECK_TCP_PORT`, exposed TCP ports, and `CI_DEBUG_SERVICES`. |
| `artifacts`, `cache`, `dependencies`, `pages` | Official helper archives, report uploads, dependency downloads (including `ARTIFACT_DIRECT_DOWNLOAD` and `ARTIFACT_DOWNLOAD_ATTEMPTS`), cache policies, request timeouts and fallback keys. Cache storage is always isolated by project and protected-ref status. |
| Git checkout | SHA-1 and SHA-256 repositories, fetch/clone/empty/none strategies, checkout suppression, shallow history, LFS smudge and pull include/exclude flags, normal/recursive submodules, submodule paths and HTTPS rewrites. |
| Native clone | `FF_USE_GIT_NATIVE_CLONE` with Git 2.49+; older Git uses init/fetch. |
| Git extra flags | Supported fetch, clone and submodule flags cover tags, pruning, verbosity, depth and parallelism, plus remote submodule checkout. Host paths, arbitrary remotes, transport executables and Git configuration injection are rejected. |
| Trace resilience | Output is truncated at 64 MiB with a warning and final job footer. The worker can report the final job result even when trace delivery fails. |
| Remaining executor features | See the compatibility inventory below. |

Remaining compatibility work, checked against the [GitLab YAML reference](https://docs.gitlab.com/ci/yaml/), [runner variables](https://docs.gitlab.com/ci/runners/configure_runners/) and [advanced runner configuration](https://docs.gitlab.com/runner/configuration/advanced-configuration/):

- Private registry credential helpers. Static `DOCKER_AUTH_CONFIG` entries and coordinator credentials are supported.
- External `secrets` providers (Vault, AWS, Azure, Google Cloud and GitLab Secrets Manager), source `hooks:pre_get_sources_script`, native step gRPC execution, and runtime environment suspension.
- Graceful cancellation including canceled-job `after_script`, interactive web terminals and `CI_DEBUG_TRACE` with safe masking.
- Custom `GIT_CLONE_PATH`, arbitrary Git flags, persistent worktree and cleanup semantics. Fresh hosted workspaces cannot reuse previous checkouts.
- `GET_SOURCES_ATTEMPTS`, `RESTORE_CACHE_ATTEMPTS`, `EXECUTOR_JOB_SECTION_ATTEMPTS`, transfer progress intervals, provider-backed distributed caching and parallel artifact/cache transfers.
- Kubernetes and non-Linux Docker executor options are outside the configured executor set. Hosted runner capacity and runtime limits also apply.

The single-CPU ubuntu-slim runner is unsupported. Windows and macOS paths require hosted-runner validation before production use.

## Foreman self-CI

The canonical GitLab project is ID 49. Its `.gitlab-ci.yml` runs the build and integration tests using a PostgreSQL service, caches Go/npm dependencies, uploads a Linux binary and dependency notices, runs a Pages publication job on main, and provides a manual EL10 Omnibus package job. Optional manual Linux shell, Windows and macOS jobs test the native runner registrations and artifact/cache paths. Initial runner scope is the Foreman project only. For package-based automatic updates, after installing the Omnibus RPM and configuring the protected-branch updater, run `foreman-ctl enable-updates /path/to/installed-foreman.rpm` to preserve the rollback package and enable its timer. The included workflow must be installed in the GitHub repository associated with Foreman.

## CLA

Configure the canonical legal repository (`https://gitlab.projecttick.org/pt/legal`) and each actual agreement's kind, version, ref and file path under `cla.agreements`. Run `bin/foreman -config config.yaml sync-cla` to import the documents. A changed document digest creates a new active agreement and preserves the historical signature records.

Signed-in GitLab users can review the agreement and affirm their signature in the CLA view. Corporate signatures include the organization and the signer's explicit authority confirmation. Administrator signature export uses `/api/v1/cla/signatures/export?after_id=0` with cursor pagination. Audit events are available at `/api/v1/audit/events`. Configure project or group CLA policies and a project/group API token with the GitLab webhook secret. The standard merge-request webhook at `/api/v1/webhooks/gitlab` enqueues checks. Commit authors and co-authors are matched against confirmed addresses recorded during GitLab OAuth sign-in. An optional instance administrator token can resolve additional addresses. Corporate membership and bypasses are explicitly administrator configured. Ultimate installations can use the `Foreman CLA` external status check; Community Edition uses a source-project commit status where authorized. If a group token cannot update a contributor fork, Foreman publishes an informational merge-request note in the target project.

## Licensing

    Copyright (C) 2026 Project Tick.
    All Rights Reserved.

	Unless explicitly acquired and licensed from Licensor under another
	license, the contents of this file are subject to the Reciprocal Public
	License ("RPL") Version 1.5, or subsequent versions as allowed by the RPL,
	and You may not copy or use this file in either source code or executable
	form, except in compliance with the terms and conditions of the RPL.

	All software distributed under the RPL is provided strictly on an "AS
	IS" basis, WITHOUT WARRANTY OF ANY KIND, EITHER EXPRESS OR IMPLIED, AND
	LICENSOR HEREBY DISCLAIMS ALL SUCH WARRANTIES, INCLUDING WITHOUT
	LIMITATION, ANY WARRANTIES OF MERCHANTABILITY, FITNESS FOR A PARTICULAR
	PURPOSE, QUIET ENJOYMENT, OR NON-INFRINGEMENT. See the RPL for specific
	language governing rights and limitations under the RPL.
