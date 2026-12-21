# Foreman 3.0

Foreman is a Go modular monolith integrating GitLab CI and merge requests with GitHub Actions and CLA management. The architectural contract is in docs/architecture.md.

- Preserve the human-owned `.pt/` tree. Do not read or modify it.
- Use Chi, pgx, sqlc, and River for the backend. Use Vue, TypeScript, Vite, and Pajamas for the embedded frontend.
- Use GitLab's coordinator and its official Runner packages. GitLab owns pipeline interpretation.
- Keep runner authentication tokens and management credentials on the server. Workers authenticate using GitHub OIDC and receive scoped execution credentials.
- Use native Omnibus/systemd deployment with Caddy and PostgreSQL.
- Never commit credentials. Production secrets belong in `/etc/foreman/config.yaml`.
- Update documentation when changing behavior. Do not deploy or push until authorized.
