# Документация Flecta

Язык: [English](README.md) | Русский

## Руководства

- [Быстрый старт](quickstart.md)
- [Модули](modules.md)
- [Наблюдаемость](observability.md)

## Справочник пакетов

### Ядро и жизненный цикл приложения
- [flecta](ru/packages/flecta.md) - Корневой контейнер приложения, опции и подключение модулей
- [di](ru/packages/di.md) - Контейнер внедрения зависимостей, области видимости и граф зависимостей
- [lifecycle](ru/packages/lifecycle.md) - Хуки жизненного цикла и запуск приложения
- [trectacore](ru/packages/trectacore.md) - Базовый модуль и интеграция конфигурации
- [flags](ru/packages/flags.md) - Провайдер фича-флагов и преобразование типов
- [resilience](ru/packages/resilience.md) - Автоматический выключатель (circuit breaker) и примитивы отказоустойчивости
- [stream](ru/packages/stream.md) - Потоковая обработка, параллельное выполнение и коллекторы

### Конфигурация и наблюдаемость
- [config](ru/packages/config.md) - Загрузчик конфигурации, дерево, плейсхолдеры, валидация и редактирование секретов
- [config/consul](ru/packages/config-consul.md) - Источник конфигурации Consul
- [config/toml](ru/packages/config-toml.md) - Кодек конфигурации TOML
- [config/vault](ru/packages/config-vault.md) - Источник конфигурации HashiCorp Vault и отслеживание изменений
- [config/yaml](ru/packages/config-yaml.md) - Кодек конфигурации YAML
- [log](ru/packages/log.md) - Структурированное логирование, редактирование и ротация логов
- [otel](ru/packages/otel.md) - Трассировка, метрики, логирование и инструментация OpenTelemetry
- [audit](ru/packages/audit.md) - Аудит-логирование, приемники (sinks) и HTTP middleware
- [goatui](ru/packages/goatui.md) - Терминальный UI-инспектор, просмотр логов и графики метрик

### Базы данных и хранение данных
- [db](ru/packages/db.md) - Менеджер БД, транзакции, маппер и наблюдатели
- [db/drivertest](ru/packages/db-drivertest.md) - Набор тестов совместимости драйверов
- [db/migrate](ru/packages/db-migrate.md) - Инструмент выполнения SQL-миграций
- [db/mongo](ru/packages/db-mongo.md) - Драйвер MongoDB, коллекции и фильтры
- [db/mysql](ru/packages/db-mysql.md) - Драйвер MySQL
- [db/postgres](ru/packages/db-postgres.md) - Драйвер PostgreSQL
- [db/qb](ru/packages/db-qb.md) - Конструктор SQL-запросов
- [db/qb/repo](ru/packages/db-qb-repo.md) - Обобщенный репозиторий поверх конструктора запросов
- [db/sqlite](ru/packages/db-sqlite.md) - Драйвер SQLite

### Веб и HTTP
- [web](ru/packages/web.md) - HTTP-сервер, маршрутизатор, контекст, привязка данных, статика и загрузка файлов
- [web/cors](ru/packages/web-cors.md) - Middleware для CORS
- [web/health](ru/packages/web-health.md) - Эндпоинты проверки состояния (health checks)
- [web/metrics](ru/packages/web-metrics.md) - Middleware для HTTP-метрик
- [web/openapi](ru/packages/web-openapi.md) - Генерация спецификации OpenAPI
- [web/openapi/clientgen](ru/packages/web-openapi-clientgen.md) - Генератор клиентского кода по OpenAPI
- [web/ratelimit](ru/packages/web-ratelimit.md) - Middleware ограничения скорости запросов (rate limiting)
- [web/ratelimit/redis](ru/packages/web-ratelimit-redis.md) - Ограничитель скорости запросов на базе Redis
- [web/sse](ru/packages/web-sse.md) - Server-Sent Events (SSE) и брокер
- [web/websocket](ru/packages/web-websocket.md) - Обработчик WebSocket и хаб
- [httpc](ru/packages/httpc.md) - Типизированный HTTP-клиент, обработка ошибок, редактирование и наблюдатели

### Аутентификация и авторизация
- [auth](ru/packages/auth.md) - Базовая аутентификация, правила, хранилище и middleware
- [auth/apikey](ru/packages/auth-apikey.md) - Аутентификация по API-ключам и хранилище
- [auth/jwt](ru/packages/auth-jwt.md) - Проверка JWT и claims
- [auth/oidc](ru/packages/auth-oidc.md) - Аутентификация OpenID Connect, состояние и выход
- [auth/oidc/client](ru/packages/auth-oidc-client.md) - Клиент OIDC, обмен токенов и device flow
- [auth/oidc/dpop](ru/packages/auth-oidc-dpop.md) - DPoP (Demonstrating Proof-of-Possession)
- [auth/oidc/github](ru/packages/auth-oidc-github.md) - Провайдер GitHub OAuth/OIDC
- [auth/password](ru/packages/auth-password.md) - Хеширование и проверка паролей
- [auth/storeredis](ru/packages/auth-storeredis.md) - Хранилище аутентификации на Redis, защита от повторов и отзыв токенов

### Обмен сообщениями, кэширование, обнаружение сервисов и gRPC
- [broker](ru/packages/broker.md) - Интерфейс брокера сообщений, in-memory брокер и наблюдатели
- [broker/events](ru/packages/broker-events.md) - Интеграция шины событий с брокерами
- [broker/kafka](ru/packages/broker-kafka.md) - Брокер Kafka и обработка повторов
- [broker/nats](ru/packages/broker-nats.md) - Брокер NATS и подписки
- [broker/rabbitmq](ru/packages/broker-rabbitmq.md) - Брокер RabbitMQ и подписки
- [events](ru/packages/events.md) - Внутрипроцессный издатель событий и middleware
- [inbox](ru/packages/inbox.md) - Паттерн транзакционных входящих сообщений (inbox)
- [outbox](ru/packages/outbox.md) - Паттерн транзакционных исходящих сообщений (outbox)
- [cache](ru/packages/cache.md) - Интерфейс кэша, распределенная блокировка, singleflight и версионирование
- [cache/cached](ru/packages/cache-cached.md) - Типизированная обертка над кэшем
- [cache/memory](ru/packages/cache-memory.md) - Кэш в памяти
- [cache/redis](ru/packages/cache-redis.md) - Кэш на Redis, блокировки, pubsub и TLS
- [discovery](ru/packages/discovery.md) - Обнаружение сервисов, DNS/статические провайдеры и балансировка
- [grpc](ru/packages/grpc.md) - gRPC-сервер, менеджер, перехватчики, метрики и TLS
