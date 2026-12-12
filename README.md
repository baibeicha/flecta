# flecta

[Русский](README.ru.md)

**flecta** is a modular framework for web applications and microservices in Go 1.27.5:
a reflection-based DI container, decentralized configuration under the `flecta.*` namespace,
a typed in-process event bus, an HTTP layer with a custom trie router,
and driver submodules for external integrations (auth, SQL/NoSQL, cache,
message brokers, gRPC, OpenTelemetry, outbox).

`main` declares the application as a set of components; flecta builds the dependency graph,
loads configuration, starts servers, and calls `Init`/`Shutdown` in topological order.
The core design is documented in [DESIGN.md](DESIGN.md) (§1–§26).

## Contents

- [What is flecta](#what-is-flecta)
- [Principles](#principles)
- [Modules](#modules)
  - [Core and web](#core-and-web)
  - [Data, integrations, transport](#data-integrations-transport)
  - [Drivers and adapters: standalone Go modules](#drivers-and-adapters-standalone-go-modules)
- [Quick start](#quick-start)
  - [1. Generate a project](#1-generate-a-project)
  - [2. Run](#2-run)
  - [3. The same main written manually](#3-the-same-main-written-manually)
- [Features](#features)
- [Documentation](#documentation)
- [Versioning and compatibility](#versioning-and-compatibility)
- [Security defaults](#security-defaults)

## What is flecta

An application is a graph of components and their lifecycle:

```go
type App struct{} // component

func NewApp() *App { return &App{} }

// Routes implements web.Routable — the server calls it on startup.
func (App) Routes(r *web.Router) {
	r.GET("/hello", func(context.Context) (map[string]string, error) {
		return map[string]string{"message": "hello"}, nil
	})
}

func main() {
	web.Enable()                          // flecta.http section + server
	app := flecta.New(flecta.Of(NewApp))  // definitions; instances are created in Build
	if err := lifecycle.Run(app); err != nil {
		slog.Error("application stopped with error", "err", err)
	}
}
```

A handler is an ordinary Go function; flecta inspects its signature, binds path/query/body
into the argument struct, serializes the result to JSON, and runs the request through the
middleware chain (`recover`, `request-id`, `access-log`, `scope`, `body-limit`, `auth`,
CORS, rate limit, metrics, tracing — based on enabled modules).

Everything the application needs comes from DI: constructors declare dependencies as parameters,
`Auto` components use struct field tags, and config sections are injected by type:

```go
type Server struct {
	HTTP    *HTTPSection `inject:""`
	Repo    Repo         `inject:"primary"`
	Handler Handler      `inject:"optional"`
	All     []Handler    `inject:""`
	Addr    string       `value:"${flecta.http.addr:localhost:8080}"`
	Debug   bool         `value:"${DEBUG:false}"`
}
```

Build phases (DESIGN §7): `Collect` → `Validate` → `Config` → `Construct` → `Attach` →
`Init` → `Run` → `Close`. Any failure before `Init` aborts the build, and `Close` is
invoked for components that have already started.

## Principles

1. **Zero-dep core.** The root `go.mod` contains no `require` directives — only
   `module` and `go 1.27.5`. Core packages (`flecta`, `flecta/di`, `flecta/events`,
   `flecta/config`, `flecta/log`, `flecta/web`, `flecta/db`, `flecta/cache`,
   `flecta/broker`, `flecta/httpc`, `flecta/stream`, `flecta/resilience`,
   `flecta/outbox`, `flecta/inbox`, `flecta/discovery`, `flecta/lifecycle`)
   build on the standard library and `encoding/json/v2`. External dependencies live in
   submodules.
2. **Driver modules.** Each external integration is a standalone Go module with its own
   `go.mod` (`config/yaml`, `db/sqlite`, `cache/redis`, `broker/kafka`, etc.).
   Integration is an import plus an idempotent `Enable()` call that registers the
   config section and components via `flecta.Use`.
3. **DI-first.** Components are declared by constructor (`flecta.Of`) or type
   (`flecta.Auto[T]`), with type-based resolution and automatic single-implementor
   interface binding. Supports `Scoped()` (per-request/tenant), `Decorate`,
   `Mock`, named and slice dependencies, and `Init(ctx)`/`Shutdown(ctx)`.
4. **Go 1.27.5.** Uses generics and generic methods (`flecta.Of`, `db.Query[T]`,
   `stream.Stream[T].Filter`), `iter.Seq` iterators, `encoding/json/v2`
   (`RejectUnknownMembers`, `Deterministic`), and `testing/synctest` in tests.
   Enforced in `go.mod` and verified by `flecta doctor`.

## Modules

Import path: `github.com/baibeicha/flecta/...`. Full dependency and status table:
[docs/modules.md](docs/modules.md).

### Core and web

| package (import path) | purpose |
| --- | --- |
| `flecta` | facade: `Run`/`Use`/`New`/`Of`/`Auto`/`Value`/`Config`/`Mock`/`Decorate`, section registration, `WriteExample`/`DumpConfig` |
| `flecta/di` | graph engine: `Key`, `Container`, `Resolve[T]`, `Validate`, `Graph`, scopes, decorators, `file:line` diagnostics |
| `flecta/config` | sections and `default`/`validate` tags, `${path:default}` placeholders, `Secret`, `Props`, codecs, `encoding/json/v2` |
| `flecta/events` | event bus: sync/async, priorities, middleware, `Emitter`, `Publisher[E]` |
| `flecta/log` | `slog` wrapper: output template, colors, per-module levels, `request_id`, file rotation |
| `flecta/lifecycle` | runner: `Run`, `Start`/`Wait`/`Stop`, `Ready`, `Health`, build and stop timeouts |
| `flecta/web` | HTTP layer: trie router, 4 handler forms, binding, middleware, gates, upload, `Raw`, `flecta.http` server |
| `flecta/web/health` | `/healthz` and `/readyz`, check `Registry` |
| `flecta/web/cors` | CORS: preflight, wildcard domains, `Vary: Origin`, credentials |
| `flecta/web/ratelimit` | token bucket by IP or subject, `Retry-After`, JSON 429 |
| `flecta/web/ratelimit/redis` | distributed Redis rate limit (standalone Go module) |
| `flecta/web/metrics` | counter/gauge/histogram registry, Prometheus text 0.0.4, `/metrics`, db/cache/httpc/broker observers |
| `flecta/web/openapi` | OpenAPI 3.1 from route table, `security` schemes, dependency-free YAML |
| `flecta/web/openapi/clientgen` | typed client generation on top of `httpc` |
| `flecta/web/sse` | Server-Sent Events: `Stream`, `Send`/`SendJSON`/`Comment`, heartbeat |
| `flecta/web/websocket` | WebSocket handlers and `Conn` (`coder/websocket` wrapper, standalone Go module) |

### Data, integrations, transport

| package (import path) | purpose |
| --- | --- |
| `flecta/db` | `database/sql` pool, `Query[T]`/`QueryOne[T]`/`QueryUsing[T]`/`QueryIter[T]`, `db:"col"` struct mapping, `Named`, `Tx` + savepoints, multi-DB `Manager`, `Observer` |
| `flecta/db/migrate` | SQL migrations from `embed.FS`: checksums, `flecta_schema_migrations`, advisory lock / `BEGIN IMMEDIATE` |
| `flecta/db/drivertest` | SQL driver contract test suite |
| `flecta/db/qb` | fluent SQL builder (`Select`/`Insert`/`Update`/`Delete`) with dialect placeholders |
| `flecta/db/qb/repo` | typed repository `ByID`/`All`/`Insert`/`Update`/`Delete` and keyset/offset pagination |
| `flecta/cache` | versioned `Cache`, `Key`/`HashKey`/`VersionedKey`, `GetOrLoad` with singleflight, `Observer` |
| `flecta/cache/cached` | caching repository decorator and `cached.Query[T]` for arbitrary SELECT queries |
| `flecta/broker` | `Broker`/`Message`/`SubOptions`, retry and DLQ, in-memory driver `broker.NewMemory()`, `PublishJSON`/`SubscribeJSON` |
| `flecta/broker/events` | bridge between `flecta/events` bus and broker (`ToBroker`/`FromBroker`) |
| `flecta/outbox` | transactional outbox over `db` and `broker.Publisher`: `Add(ctx, tx, ...)`, `Migrate`, `RunOnce`/`Start`/`Stop` |
| `flecta/inbox` | idempotent inbound message processing keyed in DB |
| `flecta/httpc` | typed HTTP client: named clients, `Get`/`Post`/`Do`, retries, `X-Request-ID`, `Observer` |
| `flecta/resilience` | `Policy`: retry/backoff, timeout, circuit breaker, bulkhead, `Permanent(err)` |
| `flecta/stream` | lazy fluent pipelines on `iter.Seq`: `Filter`/`Map`/`MapErr`/`Distinct`/`Sorted`/`Limit`, collectors |
| `flecta/discovery` | address resolvers (DNS SRV, static), round-robin/weighted picker, caching `Manager` |
| `flecta/auth` | JWT (8 algorithms) and stateful sessions, scoped `Authorization`, gates, `/auth/*`, password encoders |
| `flecta/auth/jwt` | minimal HS/RS/ES JWT |
| `flecta/auth/password` | PBKDF2-SHA256, bcrypt, argon2id |
| `flecta/auth/storeredis` | Redis session store and DPoP replay cache |
| `flecta/auth/oidc` | OAuth2/OIDC: resource server, code flow + PKCE, back/front-channel logout, DPoP |
| `flecta/auth/oidc/client` | client credentials, device grant, token exchange |
| `flecta/auth/oidc/dpop` | DPoP proof/verify (RFC 9449) |
| `flecta/auth/oidc/github` | GitHub OAuth2 login |
| `flecta/grpc` | gRPC server with `Routable` auto-registration, TLS/mTLS, interceptors, client `Manager` |
| `flecta/otel` | OpenTelemetry: OTLP/HTTP exporter, no-op without endpoint, auto-instrument DB/cache/HTTP client |
| `flecta/goatui` | [GoatUI](https://github.com/baibeicha/goatui) TUI integration: `App`/`WindowManager` modes, `Bridge`, opt-in `InspectorModule` |

### Drivers and adapters: standalone Go modules

| package (import path) | purpose |
| --- | --- |
| `flecta/config/yaml` | YAML decoder (`gopkg.in/yaml.v3`), `.yaml`/`.yml` extensions |
| `flecta/config/toml` | TOML decoder (`pelletier/go-toml/v2`) |
| `flecta/config/vault` | HashiCorp Vault KV v1/v2 secrets, stdlib only |
| `flecta/config/consul` | Consul KV configuration source |
| `flecta/db/sqlite` | SQLite (`modernc.org/sqlite`, cgo-free) |
| `flecta/db/postgres` | PostgreSQL (`jackc/pgx/v5/stdlib`) |
| `flecta/db/mysql` | MySQL (`go-sql-driver/mysql`) |
| `flecta/db/mongo` | MongoDB (`mongo-driver/v2`), typed `Collection[T]` |
| `flecta/cache/memory` | in-memory LRU + TTL, in-process versions |
| `flecta/cache/redis` | Redis cache, shared versions via `INCR` |
| `flecta/broker/kafka` | Apache Kafka (`franz-go`): consumer groups, `<topic>.retry`, `<topic>.dlq` |
| `flecta/broker/nats` | NATS JetStream: durable per group, `NakWithDelay`, deduplication |
| `flecta/broker/rabbitmq` | RabbitMQ (`amqp091`): topic exchange, DLX, delayed retry |
| `flecta/trectacore` | adapter submodule (`github.com/baibeicha/flecta/trectacore`) |

CLI and examples: `cmd/flecta` (`new`, `doctor`, `version`), `auth/examples/webapp`,
`db/sqlite/examples/todo`, `examples/scopes`.

## Quick start

Requires Go 1.27.5+ (`go version`). Run from the repository root.

### 1. Generate a project

```sh
go run ./cmd/flecta new demo --local .
```

`--local .` adds a `replace` directive pointing to the local flecta checkout in the new
project's `go.mod`. Without `--local`, `go.mod` requires `github.com/baibeicha/flecta`
(set by `DefaultFlectaVersion` in [internal/cli/new.go](internal/cli/new.go)).

The CLI creates `go.mod`, `main.go`, `config.yaml`, `Dockerfile`, `Makefile`, `README.md`,
and `.gitignore`, printing:

```text
created project in demo

  go.mod
  main.go
  config.yaml
  Dockerfile
  README.md
  .gitignore
  Makefile

next:
  cd demo
  go run .
```

The generated `main.go` is a minimal working application: web + health + lifecycle.

### 2. Run

```sh
cd demo
go run .
```

```sh
curl http://localhost:8080/hello    # {"message":"hello from demo"}
curl http://localhost:8080/healthz  # {"status":"ok"}
curl http://localhost:8080/readyz   # {"status":"ok"}
```

Stop with `Ctrl+C`: `lifecycle` catches `SIGINT`/`SIGTERM` and shuts down the server with a timeout.

### 3. The same main written manually

This is the exact file generated by `flecta new` (template in
[internal/cli/templates.go](internal/cli/templates.go)); it compiles as written:

```go
// Command demo — flecta service.
package main

import (
	"context"
	"log/slog"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/lifecycle"
	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/flecta/web/health"
)

// App is the application root: routes are defined in Routes.
type App struct{}

// NewApp constructs the application.
func NewApp() *App { return &App{} }

// Routes implements web.Routable: called by the server on startup.
func (App) Routes(r *web.Router) {
	r.GET("/hello", func(context.Context) (map[string]string, error) {
		return map[string]string{"message": "hello from demo"}, nil
	})
}

func main() {
	web.Enable()
	health.Enable()

	app := flecta.New(flecta.Of(NewApp))
	if err := lifecycle.Run(app); err != nil {
		slog.Error("application stopped with error", "err", err)
	}
}
```

Build and stop timeouts are configured via runner options, as shown in
[auth/examples/webapp/main.go](auth/examples/webapp/main.go):

```go
if err := lifecycle.Run(app,
	lifecycle.WithBuildTimeout(20*time.Second),
	lifecycle.WithStopTimeout(10*time.Second),
); err != nil {
	slog.Error("application stopped with error", "err", err)
}
```

Complete examples:

- [auth/examples/webapp/main.go](auth/examples/webapp/main.go) — web + auth + health +
  CORS + rate limit + SSE + upload + OpenAPI + metrics;
- [db/sqlite/examples/todo/main.go](db/sqlite/examples/todo/main.go) — SQLite,
  migrations, generic queries, and registered `RowMapper` (without DI).

Step-by-step walkthrough: [docs/quickstart.md](docs/quickstart.md).

## Features

| feature | capabilities | activation |
| --- | --- | --- |
| **web** | custom trie router (`{id}`, `{path...}`, 405 with `Allow`, HEAD→GET), 4 handler forms, `path`/`query`/`header`/`cookie`/`body`/`file` binding, `web.Error` + mapper, `HasRole`/`HasScope` gates, graceful shutdown, pprof | `web.Enable()` |
| **auth** | HS/RS/ES JWT and stateful sessions, `/auth/login`, `/auth/logout`, `/auth/refresh`, `/auth/me`, scoped `auth.From(ctx)`, `Match("/admin/**").HasRole("admin")` rules, bcrypt/argon2id/pbkdf2 | `auth.Enable(auth.WithAuthenticator(fn), auth.WithRules(...))` |
| **db** | generic queries, `db:"col"` struct mapping, `Named`, `Tx`/savepoints, multiple connections, `Observer`, embedded migrations with checksums | `db.Enable()` + `sqlite.Enable()` / `postgres.Enable()` / `mysql.Enable()`; `migrate.Enable(fs, "migrations")` |
| **cache** | TTL, `GetOrLoad` with singleflight, versioned tag invalidation (`Bump`) without key scans, metrics | `memory.Enable()` or `redis.Enable()` (`cache/memory`, `cache/redis`) |
| **broker** | unified `Broker` + retry/DLQ, in-memory for tests and monoliths, Kafka/NATS/RabbitMQ drivers | `flecta.Of(broker.NewMemory)` or `kafka.Enable()` / `nats.Enable()` / `rabbitmq.Enable()` |
| **grpc** | server with `Routable`, health/reflection, `recover → request-id → access-log → metrics → auth` interceptors, TLS/mTLS, client pool with retry | `grpc.Enable()` (optional `grpc.WithVerifier(auth.Verify)`) |
| **otel** | OTLP/HTTP tracing, `ParentBased` sampler, `db.query`/`cache.<op>`/`http.client` spans, no-op when endpoint is empty | `otel.Enable()` |
| **stream** | lazy `iter.Seq` pipelines: `Filter`/`Map`/`MapErr`/`Distinct`/`Sorted`/`Limit`, `GroupingByWith`, `Summing`, parallel mode | import `github.com/baibeicha/flecta/stream` |

## Documentation

- [docs/quickstart.md](docs/quickstart.md) — installation, scaffold, config, DI, routes,
  DB and migrations, cache, outbox, gRPC, observability, Docker.
- [docs/modules.md](docs/modules.md) — module table, driver conventions (`Register`/dialect/`Section`/`Enable`), module versioning.
- [docs/observability.md](docs/observability.md) — `flecta_*` metrics, request-id,
  OTel, health/ready, pprof, logs.
- [DESIGN.md](DESIGN.md) — core design and version history §1–§26.

## Versioning and compatibility

- **Versioned modules (`v0.2.0-b.2`).** The root module (`github.com/baibeicha/flecta`)
  and standalone submodules — `auth`, `auth/oidc`, `auth/storeredis`,
  `cache/{cached,memory,redis}`, `config/{yaml,toml,vault,consul}`,
  `db/{sqlite,postgres,mysql,mongo,qb}`, `broker/{kafka,nats,rabbitmq}`, `grpc`,
  `otel`, `web/websocket`, `web/ratelimit/redis`, `goatui`, and
  `github.com/baibeicha/flecta/trectacore` — are published as versioned Go modules
  (`v0.2.0-b.2` for the root module and core submodules) and can be added directly
  with `go get` without `replace` directives.
- **`go.work` is for repository development only**; downstream applications do not need it.
- **Go version compatibility.** All modules require `go 1.27.5`. Use of generics,
  generic methods, and `encoding/json/v2` means older toolchains cannot build this code.
- **Checks.** `go vet` and `go test -race` across every module in `go.work` are run by
  [scripts/test.ps1](scripts/test.ps1).

## Security defaults

- Cookie authentication requires CSRF protection and `Origin`/`Referer` checks;
  HA setups support token revocation via Redis `Revoker`.
- `kafka`, `grpc`, `redis`, and `httpc` operate fail-closed: plaintext transport and
  absolute URLs require explicit configuration.
- `/metrics` is protected by CIDR or bearer token; CSP is configured via `http.csp`.
