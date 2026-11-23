# Changelog

All notable changes to this project are documented here.
The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/) as a
pre-1.0 project (breaking changes are allowed in minor releases and are
classified explicitly).

## [Unreleased]

### Added

- API keys authenticator (`auth/apikey`): `flk_<id>_<secret>` format, hash-only
  storage, constant-time comparison, revocation and TTL.
- WebSocket hub (`web/websocket`): rooms, broadcast, presence, slow-client drop.
- SSE resume (`web/sse`): ring buffer per stream, `Last-Event-ID` replay.
- Outbox v3: `Stats`, `ListDead`, `ReplayDead`, `PurgeDead`, sharding.
- CLI generators: `flecta gen module`, `gen client`, `gen migration`.
- OTel logs and metrics exporters (`otel.LogHandler`, `MeterProvider`,
  `RegisterMetrics`).
- Audit log (`audit`) with slog and broker sinks.
- Feature flags (`flags`) with config/env providers and runtime overrides.
- Release engineering: LICENSE (Apache-2.0), SECURITY.md, CHANGELOG.md, CI,
  `.golangci.yml`, `.gitignore`, `.gitattributes`, `.gitleaks.toml`.
- `.research/` hardening reports and benchmark baselines are local artifacts and
  are not part of the repository.

### Changed

- Hardening (WP1–WP12): see `SECURITY_AUDIT.md` and `HARDENING-REPORT.md`.
- `web.Server` default `max_header_bytes` reduced; CSP/HSTS/reporting hardened.
- `auth`: cookie mode fail-closed with CSRF and Origin/Referer checks.
- `httpc`: absolute URLs/allowlist, SSRF protection by default.
- `broker/kafka`: plaintext requires explicit `allow_plaintext`.
- `grpc`: plaintext/anonymous servers require explicit opt-in.

### Fixed

- Stray build artifacts (`webapp.exe`, `cover`) removed from the repository root.
- Missing `go.sum` for `config/yaml` and `config/toml` (off-workspace builds).

### Breaking changes

Pre-1.0. Each breaking change is documented here with a migration note when the
corresponding work package lands (WP1, WP3, WP4, WP7). Until then this section
is intentionally empty.

## [0.0.0] - 2026-11-23

Initial pre-hardening snapshot: core (`flecta`, `di`, `config`, `events`, `log`,
`lifecycle`), web, auth (JWT/session/OIDC/GitHub/DPoP/Redis store), database
drivers and query builder, cache, brokers, gRPC, OpenTelemetry, resilience,
stream, discovery, audit, flags.
