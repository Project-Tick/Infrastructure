# Changelog

## 3.0.0 - in development

- Rebuilt the foundation as a Go modular monolith with an embedded Vue/Pajamas frontend.
- Added PostgreSQL migrations and GitLab OAuth identity/session management.
- Added structured YAML configuration and native service configuration.
- Added upstream GitLab Runner 19.7 coordinator verification, job polling and state updates.
- Added PostgreSQL-encrypted execution records, River-backed recovery and GitHub App workflow dispatch.
- Added GitHub OIDC authentication, job-scoped worker credentials, upstream Bash generation, isolated Linux container execution and masked live traces.
- Added administrator-only execution and runner dashboards with light and dark themes.
- Added canonical GitLab CLA document import, versioned ICLA/CCLA signatures, a signing view, administrator export, and audit events.
- Added persistent loopback-only local UI preview login.
- Added official Runner helper artifact/report uploads, dependency extraction, scoped shared caches, Linux services and image pull policies.
- Added GitLab MR CLA policies with Ultimate external checks and CE commit-status fallback.
- Added the Foreman build, RPM and Pages pipeline and protected-branch RPM updater.
- Added independent Docker, Linux shell, Windows and macOS runner profiles, scoped GitLab runner registration, OAuth-verified CLA authors, and an Omnibus packaging project with Cinc and systemd management.
- Fixed Git safe-directory handling for host-owned checkouts in the Docker executor, including Go VCS stamping and Git-based archive operations.
- Accelerated job slot filling, independent recovery, image preparation, service startup and cache restoration, and added upstream archive compression controls.
- Added normal and recursive submodule checkout, scoped Git authentication, checkout and LFS controls, and opt-in privileged Docker services.
- Added native systemd binary updates from successful protected-branch pipelines with readiness verification and rollback.
- Fixed Docker executor cache uploads by transferring ownership of private helper archives to the hosted worker before upload.
- Fixed Docker jobs using non-root images by preparing writable checkout and temporary directories for the image user.
- Fixed live trace fragmentation by buffering incomplete lines and UTF-8 characters while preserving secret masking and bounded long-line streaming.
- Added GitLab-compatible timed log sections for all executors, explicit job outcomes, cache and artifact transfer messages, and recorded system failure and timeout traces before coordinator finalization.
- Enabled GitLab Secret Detection, Advanced SAST, and SBOM-based dependency and license scanning in Foreman's branch and merge request pipelines.
- Added typed job inputs, GitLab Functions through the verified Step Runner compatibility CLI, Docker platform and user options, service health-check ports and debug logs, SHA-256 repositories, native Git clone and safe extra Git flags, and configurable after-script error handling.
- Added Git LFS pull filters, separate script and after-script timeouts with GitLab timeout failure classification, and GitHub Actions workflow run URLs in job traces.
- Improved trace resilience with log truncation, final status delivery after trace failures, and direct artifact dependency downloads with upstream retry settings and enforced download size limits.
- Added opt-in privileged Docker build and service containers with per-profile image allowlists and a service privilege override.
- Added static Docker registry authentication through DOCKER_AUTH_CONFIG and upstream CACHE_REQUEST_TIMEOUT settings.
