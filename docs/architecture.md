# Foreman 3.0 architecture

## Scope

Foreman extends GitLab, which remains the source of truth for pipelines, project management, repositories and reports. GitHub Actions hosted runners execute CI jobs. CLA management is the second major feature.

## Technology

Go modular monolith, Chi REST API and OpenAPI, PostgreSQL with pgx/sqlc, and River for durable jobs. Vue, TypeScript, Vite, GitLab Pajamas, GitLab UI and SVGs produce assets embedded into the binary. The native distribution uses RPM, systemd, Caddy and SELinux. No Redis is required. The Vue frontend currently uses the upstream-supported Vue compatibility build.

## Runner engine

Pin official upstream GitLab Runner Go packages behind adapters, including common job definitions, network coordination, shell generation, trace masking and archive/cache helpers. Investigate transitive dependencies and independent shell generation before claiming compatibility. GitLab evaluates `.gitlab-ci.yml`, rules, needs, extends, include, stages and job dependencies.

Coordinator operations: verify runner, request job, update job, PATCH trace, upload/download artifacts through the GitLab v4 runner API.

## Execution

For each GitLab job, persist execution state, dispatch one GitHub Actions workflow through a GitHub App, authenticate the hosted worker with GitHub OIDC, download job configuration and generated scripts, run shell/container commands, stream logs, transfer reports and finish the GitLab job. No custom executor binary, persistent GitHub repository secret or matrix. The `FOREMAN_RUNNER` variable selects an allowlisted host runner and defaults to an administrator-configured label. GitLab tags select one of four registrations: foreman (Docker), foreman-shell (Linux Bash), foreman-win32 (Windows PowerShell), and foreman-osx (macOS Bash). Each registration has its own stable identity and concurrency queue. GitLab `image:` selects the Linux build container independently; shell profiles reject images and services.

Linux x86-64 and arm64, Windows and macOS are target platforms. Reconcile running jobs after restart using persistent execution state and the GitHub API.

Trace protocol uses byte offsets, 64 KiB chunks, two-second submission, 15-second heartbeat, exponential retry, final flush and mandatory secret masking. Show command output in both GitHub Actions and GitLab.

Artifact support targets build artifacts, dependencies, JUnit, coverage, code quality, dotenv, SAST, DAST, dependency scanning, container scanning, secret detection, CycloneDX. GitLab processes reports. The pinned official Runner helper handles artifact archive/dependency operations and cache archiving. A central per-project/protected-ref cache store supports fallback keys and configured limits. Ubuntu VM jobs support containers and per-job Docker-network services, including image and service platform/user overrides. Job inputs are evaluated using the upstream interpreter before encryption and persistence; `run` jobs use the pinned official Step Runner compatibility CLI within the build isolation boundary. Native Git clone, SHA-256 repositories, and constrained extra Git flags are supported. Unsupported capabilities are rejected explicitly before dispatch, where exposed by the coordinator; see the README for the current executor compatibility inventory.

## Identity and security

Users use GitLab OAuth. Foreman uses GitHub App installation tokens and GitLab Runner authentication tokens. Workers use GitHub OIDC plus job-scoped, short-lived execution tokens. Validate issuer, audience, repository ID, workflow, ref, run ID, attempt and validity. Keep coordinator tokens and management credentials on the server and out of workflow inputs. Isolate worker credentials from untrusted job scripts and mask secrets. Apply project, runner and concurrency allowlists and quotas.

## CLA

Support ICLA and CCLA, versioned agreements, project/group policies, GitLab account signatures, commit authors, merge request external status checks, authorized exceptions, export, audit and old signature migration. Canonical agreement repository: `https://gitlab.projecttick.org/pt/legal`.

## API and UI

Planned application sections: Overview, Projects, Runners, Executions, CLA, Webhooks, Audit events, Monitoring and Settings. Responsive UI, accessibility, internationalization, light and dark themes.

Planned REST resources:

- `/api/v1/projects`, `/api/v1/runners`, `/api/v1/executions`
- `/api/v1/executions/{id}/{auth,config,script,trace,heartbeat,artifacts,dependencies,finish}`
- `/api/v1/cla/{agreements,signatures}`, `/api/v1/webhooks/{gitlab,github}`, `/api/v1/audit/events`
- `/-/health`, `/-/readiness`, `/-/metrics`

The currently implemented HTTP surface is documented in `openapi.yaml`.

## Deployment

Application binary `/opt/foreman/bin/foreman`, configuration `/etc/foreman/config.yaml`, state `/var/lib/foreman`, temporary artifacts `/var/lib/foreman/artifacts`, journald, port 8080 on loopback, licenses under `/opt/foreman/licenses`. Omnibus packages embed PostgreSQL and the Chef-compatible Cinc Client. The `foreman-ctl` command configures native systemd services. An existing PostgreSQL URL may be supplied.

## Milestones

0. Archive previous code and back up the old database/CLA state.
1. Foundation: implemented Go, migrations, PostgreSQL, OAuth, Pajamas, River, and an administrator execution dashboard.
2. Runner integration: the official Runner v19.7.0 packages (commit `9436a8e29771a01adc66d3c73ce1d4781aa3e036`) provide verification, polling, status and trace. Job assignment and River queue insertion are transactional.
3. GitHub: initial App dispatch, run ID recovery, OIDC authorization, runner selection and upstream Bash and PowerShell generation for isolated build identities are implemented.
4. CI compatibility: persistent masked traces, timeout/cancellation, services, official helper artifact/report transfers, cache and dependency handling are implemented for Linux VMs. Pages publication is delegated to GitLab. Wider platform and feature compatibility and live account integration remain pending.
5. CLA management: versioned canonical-document import, ICLA/CCLA signature records, explicit agreement confirmation, administrator export and audit are implemented. Project/group MR policies, verified account lookup, Ultimate external checks and CE commit-status fallback are implemented. Historical-record migration remains pending.
6. Native EL10 RPM packaging, systemd/Caddy deployment and protected-branch package updater are implemented. SELinux enforcing verification and real GitLab/GitHub self-CI remain pending.

Open engineering questions: upstream dependency graph, shell generator independence, script isolation, secret masking, crash recovery, timeout synchronization, artifact formats, Windows/macOS shells, distributed cache and Foreman licensing.
