// Package grpc — gRPC-сервер и клиент для flecta.
//
// Сервер (Server) собирает сервисы из DI-контейнера: компоненты, реализующие
// Routable (аналог web.Routable), регистрируют себя на *grpc.Server в Init.
// Встроенная цепочка интерсепторов выполняется в порядке:
//
//	recover → request-id → access-log → metrics → auth → RegisterUnary/Stream
//
// recover превращает панику в codes.Internal; request-id читает metadata
// x-request-id (или генерирует UUID), проверяет значение ([A-Za-z0-9._-]{1,64})
// и кладёт его в контекст и заголовки ответа; access-log пишет метод, код и
// длительность через slog; metrics рассылает Event наблюдателям
// (RegisterObserver); auth включается только через WithVerifier и проверяет
// Bearer-токен (значение authorization без префикса Bearer отклоняется).
//
// # Транспорт
//
// TLS включается парой Section.TLS.cert_file/key_file. Plaintext — только при
// явном Section.Insecure=true (или TLS.Insecure=true): если TLS не настроен и
// insecure не задан, Init возвращает ошибку, а не открывает сервер молча.
// Reflection-сервис по умолчанию выключен: включите Section.Reflection или
// Section.Debug.
//
// # TLS и mTLS
//
// Если задан ca_file, включается проверка клиентских сертификатов:
// client_auth=require (он же verify, он же пустое значение по умолчанию)
// требует сертификат, подписанный одним из CA из ca_file
// (tls.RequireAndVerifyClientCert); client_auth=request запрашивает
// сертификат, но допускает клиента без него (tls.RequestClientCert);
// client_auth=none отключает запрос. Неполная пара cert/key, неизвестный
// client_auth и ca_file без сертификата — ошибка конфигурации: NewServer
// проверяет секцию, а возвращает ошибку Init (сигнатура конструктора
// зафиксирована для DI, как у web.NewServer). Сами файлы читаются в Init,
// поэтому отсутствующие или битые PEM тоже видны до запуска Serve.
//
// Клиент использует TLS при Insecure=false (значение по умолчанию): TLS.CAFile
// заменяет системные корни, TLS.ServerName задаёт проверяемое имя, пара
// TLS.CertFile/KeyFile включает mTLS. Plaintext (Insecure=true или
// TLS.Insecure=true) требует явного ClientConfig.AllowPlaintext=true; иначе
// NewManager возвращает ErrInvalidConfig.
//
// # Метрики
//
// Модуль metrics (web/metrics) не импортирует grpc, иначе получился бы цикл
// импортов, поэтому наблюдатель подключает приложение:
//
//	reg := metrics.NewRegistry()
//	grpc.RegisterObserver(grpc.MetricsObserver(reg))
//
// Наблюдатель пишет flecta_grpc_requests_total{service,method,code} и
// flecta_grpc_request_duration_seconds{service,method}; service и method
// выделяются из полного имени метода, code — из status.Code. События есть и
// у сервера, и у клиента.
//
// # Аутентификация и авторизация
//
// По умолчанию auth-интерсептор выключен: gRPC-вызовы приходят вне web-scope
// и не обязаны иметь HTTP-сессию. Чтобы включить проверку, передайте
// WithVerifier — обычно сам auth.Verify:
//
//	grpc.Enable(grpc.WithVerifier(auth.Verify))
//
// При включённом verifier сервер на время RPC создаёт DI-scope и кладёт его
// в контекст (web.WithScope). Благодаря этому auth.Verify и auth.Set
// работают штатно; после успешной проверки Principal доступен через
// grpc.PrincipalFrom и web.PrincipalFrom, а scoped-Authorization заполняется
// для auth.From. Если модуль auth не подключён, проверка токена всё равно
// выполняется, а невозможность auth.Set игнорируется (Principal публикуется
// напрямую). Отсутствующий или невалидный токен даёт codes.Unauthenticated.
//
// Проверка прав — гейты HasAuthority/HasAnyAuthority/HasRole/HasAnyRole/
// HasScope/HasAnyScope (и ...Stream-варианты), аналоги web/gates.go:
//
//	grpc.RegisterUnary("admin-only", grpc.HasRole("admin"))
//
// Отсутствие principal даёт codes.Unauthenticated, недостаток прав —
// codes.PermissionDenied. Для точечной проверки внутри обработчика есть
// grpc.Allowed(ctx, "role:admin").
//
// Отдельный scope нужен потому, что auth.Verify и auth.Set работают через
// web.Scope(ctx); без него они возвращают ошибку "request scope is not
// available". Если контейнера нет (сервер создан вручную с nil), scope не
// создаётся, и verifier должен сам уметь проверять токен без scope.
//
// # Клиенты
//
//	mgr, _ := grpc.NewManager(cfg)
//	conn, _ := mgr.Default()
//	defer mgr.Close()
//
// Insecure=false (по умолчанию) использует TLS: с TLS=nil это системные
// корни, с TLS.CAFile — только указанные корни, с TLS.ServerName — проверка
// имени, с TLS.CertFile/KeyFile — клиентский сертификат для mTLS.
// Insecure=true или TLS.Insecure=true означает plaintext и требует
// allow_plaintext: true (в ручных структурах — ClientConfig.AllowPlaintext).
package grpc
