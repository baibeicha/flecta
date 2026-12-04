# Flecta Documentation

Language: English | [Русский](README.ru.md)

## Guides

- [Quickstart](quickstart.md)
- [Modules](modules.md)
- [Observability](observability.md)

## Package Reference

### Core & Application Lifecycle
- [flecta](en/packages/flecta.md) - Root application container, options, and module wiring
- [di](en/packages/di.md) - Dependency injection container, scopes, and dependency graph
- [lifecycle](en/packages/lifecycle.md) - Application lifecycle hooks and runner
- [trectacore](en/packages/trectacore.md) - Core module and configuration integration
- [flags](en/packages/flags.md) - Feature flags provider and type conversions
- [resilience](en/packages/resilience.md) - Circuit breaker and resilience primitives
- [stream](en/packages/stream.md) - Stream processing, parallel execution, and collectors

### Configuration & Observability
- [config](en/packages/config.md) - Configuration loader, tree, placeholders, validation, and redaction
- [config/consul](en/packages/config-consul.md) - Consul configuration source
- [config/toml](en/packages/config-toml.md) - TOML configuration codec
- [config/vault](en/packages/config-vault.md) - HashiCorp Vault configuration source and watcher
- [config/yaml](en/packages/config-yaml.md) - YAML configuration codec
- [log](en/packages/log.md) - Structured logging, redaction, and log rotation
- [otel](en/packages/otel.md) - OpenTelemetry tracing, metrics, logging, and HTTP/middleware instrumentation
- [audit](en/packages/audit.md) - Audit logging, sinks, and HTTP middleware
- [goatui](en/packages/goatui.md) - Terminal UI inspector, log viewer, and metrics chart

### Database & Persistence
- [db](en/packages/db.md) - Database manager, transactions, mapper, and observers
- [db/drivertest](en/packages/db-drivertest.md) - Driver conformance test suite
- [db/migrate](en/packages/db-migrate.md) - SQL schema migration runner
- [db/mongo](en/packages/db-mongo.md) - MongoDB driver, collections, and filters
- [db/mysql](en/packages/db-mysql.md) - MySQL driver
- [db/postgres](en/packages/db-postgres.md) - PostgreSQL driver
- [db/qb](en/packages/db-qb.md) - SQL query builder
- [db/qb/repo](en/packages/db-qb-repo.md) - Generic repository over query builder
- [db/sqlite](en/packages/db-sqlite.md) - SQLite driver

### Web & HTTP
- [web](en/packages/web.md) - HTTP server, router, context, binding, static files, and uploads
- [web/cors](en/packages/web-cors.md) - CORS middleware
- [web/health](en/packages/web-health.md) - Health check endpoints
- [web/metrics](en/packages/web-metrics.md) - HTTP metrics middleware
- [web/openapi](en/packages/web-openapi.md) - OpenAPI specification generation
- [web/openapi/clientgen](en/packages/web-openapi-clientgen.md) - OpenAPI client code generator
- [web/ratelimit](en/packages/web-ratelimit.md) - Rate limiting middleware
- [web/ratelimit/redis](en/packages/web-ratelimit-redis.md) - Redis-backed rate limiter
- [web/sse](en/packages/web-sse.md) - Server-Sent Events (SSE) and broker
- [web/websocket](en/packages/web-websocket.md) - WebSocket handler and hub
- [httpc](en/packages/httpc.md) - Typed HTTP client, error handling, redaction, and observers

### Authentication & Authorization
- [auth](en/packages/auth.md) - Core authentication, rules, store, and middleware
- [auth/apikey](en/packages/auth-apikey.md) - API key authentication and store
- [auth/jwt](en/packages/auth-jwt.md) - JWT verification and claims
- [auth/oidc](en/packages/auth-oidc.md) - OpenID Connect authentication, state, and logout
- [auth/oidc/client](en/packages/auth-oidc-client.md) - OIDC client, token exchange, and device flow
- [auth/oidc/dpop](en/packages/auth-oidc-dpop.md) - DPoP (Demonstrating Proof-of-Possession)
- [auth/oidc/github](en/packages/auth-oidc-github.md) - GitHub OAuth/OIDC provider
- [auth/password](en/packages/auth-password.md) - Password hashing and verification
- [auth/storeredis](en/packages/auth-storeredis.md) - Redis-backed auth store, replay protection, and revoker

### Messaging, Caching, Discovery & gRPC
- [broker](en/packages/broker.md) - Message broker interface, in-memory broker, and observers
- [broker/events](en/packages/broker-events.md) - Event bus integration for brokers
- [broker/kafka](en/packages/broker-kafka.md) - Kafka broker and retry handling
- [broker/nats](en/packages/broker-nats.md) - NATS broker and subscriptions
- [broker/rabbitmq](en/packages/broker-rabbitmq.md) - RabbitMQ broker and subscriptions
- [events](en/packages/events.md) - In-process event publisher and middleware
- [inbox](en/packages/inbox.md) - Transactional inbox pattern
- [outbox](en/packages/outbox.md) - Transactional outbox pattern
- [cache](en/packages/cache.md) - Cache interface, distributed lock, singleflight, and versioning
- [cache/cached](en/packages/cache-cached.md) - Typed cache wrapper
- [cache/memory](en/packages/cache-memory.md) - In-memory cache
- [cache/redis](en/packages/cache-redis.md) - Redis cache, locker, pubsub, and TLS
- [discovery](en/packages/discovery.md) - Service discovery, DNS/static providers, and pickers
- [grpc](en/packages/grpc.md) - gRPC server, manager, interceptors, metrics, and TLS
