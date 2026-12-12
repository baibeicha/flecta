# Changelog

All notable changes to this project are documented here.
The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/) as a
pre-1.0 project (breaking changes are allowed in minor releases and are
classified explicitly).

## [Unreleased]

## [0.2.0-b.2] - 2026-12-12

### Added

- `auth/apikey`: `Key.TenantID`, `Section.Pepper` (`config.Secret`) for optional
  HMAC-SHA256 key hashing (`hmac256:<hex>`) with legacy SHA-256 fallback,
  `IssueRequest` and `Authenticator.IssueForTenant`, and `tenant_id` in
  `Principal.Extra`.
- `inbox`: `CreateTableSQL(table)`, `Inbox.EnsureTable(ctx)`, and
  `Inbox.Handled(ctx, key)`.
- `resilience`: `Breaker.Reset()` and `Breaker.CancelProbe()`.
- `flecta/trectacore`: bumped to `github.com/baibeicha/trectacore v0.3.0-b.1`
  and `github.com/baibeicha/flecta v0.2.0-b.2`; uses `presets.DefaultRegistry()`
  and `presets.DefaultInboundRegistry()`; added `WithInboundRegistry` and
  `WithInboundRegistryHook`.

### Changed

- Toolchain and dependencies: Go `1.27.5` across all modules and `go.work`;
  updated `golang.org/x/net` to `v0.64.0` (`grpc`, `otel`, `trectacore`,
  `examples/microservices`).

## [0.2.0-b.1] - 2026-12-12

### Added

- `auth/apikey`: `Authenticator.Header()`, `Authenticator.Verify(ctx, raw)`, and
  dual key format support (`flk_<id>_<secret>` and `flk__<id>.<secret>`).
- `auth/oidc/client`: RFC 8693 `TokenExchange` fields (`RequestedTokenType`,
  `ActorToken`, `ActorTokenType`).
- `audit`: `Event` policy/verdict fields (`TenantID`, `PolicyHash`, `RuleID`,
  `Verdict`) and corresponding `NewSlogSink` attributes.
- `cache`: `ForgetFlight(key)` and singleflight `DoContext` with context
  cancellation and panic-safe cleanup/propagation.
- `web/ratelimit/redis`: `Limiter.MiddlewareAfterAuth()` for `key_by=subject`
  ordering after `MWAuth`, and `Subject() string` support on `web.Principal`.
- `broker/nats`: `TLSSection` (`Section.TLS`) and auth options (`CredsFile`,
  `Token`, `User`, `Password`).

### Added (pre-release)

- API keys authenticator (`auth/apikey`): `flk_<id>_<secret>` format, hash-only
  storage, constant-time comparison, revocation and TTL.
- HA revocation: `auth/storeredis.Revoker` (Redis denylist with TTL) for
  `auth.WithRevoker`; DPoP replay entries are capped (10k) and jti is limited
  to 128 bytes.
- `httpc`: `allow_absolute_urls` + `allowed_hosts` allowlist; absolute URLs are
  rejected by default (`ErrAbsoluteURL`).
- GitHub OAuth: server-side one-time `StateStore` (`MemoryStateStore`,
  `WithStateStore`); the cookie carries only an opaque id, state+PKCE verifier
  stay server-side and are deleted on any callback path.
- `web`: opt-in Content-Security-Policy (`http.csp`,
  `SecurityHeadersWithCSP`), `/metrics` guard (`allow_cidr`/`token`),
  `Router.StaticE` with directory validation, rejection of `..` path segments
  (400), audit metadata redaction.
- Fuzz targets for router patterns, filenames, trusted hosts, JWT verify, SQL
  identifiers, OIDC claims, CORS origins and httpc URL resolution (with a
  seed corpus under `testdata/fuzz`).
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

### Changed

- `web.Server` default `max_header_bytes` reduced; CSP/HSTS/reporting hardened.
- `auth`: cookie mode fail-closed with CSRF and Origin/Referer checks: enabling
  `cookie.enabled` without `csrf` is now a startup error unless
  `allow_cookie_without_csrf: true` is set explicitly. Unsafe cookie requests
  must also pass an Origin/Referer check (same host or `trusted_origins`).
- `auth/oidc`: with `store.type=redis` and `dpop=true`, a shared
  `dpop.UseReplayStore(...)` is required unless
  `allow_in_memory_replay: true` is set; otherwise startup fails closed.
- `httpc`: absolute URLs/allowlist, SSRF protection by default.
- `broker/kafka`: plaintext requires explicit `allow_plaintext: true`; without
  TLS and without this flag the broker refuses to start (C-01).
- `grpc`: plaintext/anonymous servers require explicit opt-in.

### Fixed

- Dependencies: `golang.org/x/crypto` 0.56.0, `github.com/go-jose/go-jose/v4`
  4.1.6 and `golang.org/x/net` 0.62.0 (CVE-2026-56854/56855/78661/78662 and
  go-jose CVE-2026-116587); `govulncheck` and Trivy HIGH findings are clean.
- Stray build artifacts (`webapp.exe`, `cover`) removed from the repository root.
- Missing `go.sum` for `config/yaml` and `config/toml` (off-workspace builds).

### Breaking changes

Pre-1.0.

- **auth (behavior change):** `cookie.enabled=true` with `csrf=false` now
  fails at startup instead of logging a warning. Migration: set `csrf: true`
  (recommended) or, only for trusted non-browser clients, set
  `allow_cookie_without_csrf: true`. If TLS terminates at a proxy, add the
  public origin to `trusted_origins` so the Origin/Referer check accepts it.
- **auth (behavior change):** DPoP + Redis session store now requires a
  shared replay store (`dpop.UseReplayStore`, e.g.
  `storeredis.NewReplayCache`). Migration: register the replay cache or set
  `allow_in_memory_replay: true` for a single instance. Redis users should also
  pass `storeredis.NewRevoker(client)` to `auth.WithRevoker` so logout/refresh
  rotation is visible across replicas (a startup warning is logged otherwise).
- **broker/kafka (behavior change):** plaintext is no longer implicit. Set
  `tls` (preferred) or `allow_plaintext: true` explicitly; `New`/`Enable` fail
  otherwise.
- **httpc (breaking):** absolute URLs are rejected unless
  `allow_absolute_urls: true` and the host is listed in `allowed_hosts`.
  Migration: for API aggregation, set both; same-host absolute URLs keep
  credentials, foreign hosts get only `User-Agent`/`X-Request-ID`.
- **web (behavior change):** `max_header_bytes` default is 64 KiB (was
  1 MiB); `Router.Static` now panics when the directory is missing (use
  `StaticE` to handle the error); paths containing `..` are rejected with 400.

## [0.0.0] - 2026-11-23

Initial pre-hardening snapshot: core (`flecta`, `di`, `config`, `events`, `log`,
`lifecycle`), web, auth (JWT/session/OIDC/GitHub/DPoP/Redis store), database
drivers and query builder, cache, brokers, gRPC, OpenTelemetry, resilience,
stream, discovery, audit, flags.
