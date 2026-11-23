// Package vault — провайдер секретов HashiCorp Vault (KV v1 и v2) для
// flecta/config.
//
// Пакет — отдельный модуль github.com/baibeicha/flecta/config/vault: ядро
// flecta/config остаётся без внешних зависимостей, а HTTP-клиент Vault
// подключается явным импортом. Зависимости — только stdlib: net/http и
// encoding/json.
//
// # Возможности
//
//	Get    — секрет по пути: KV v2 ходит в <mount>/data/<path> и берёт поля
//	         из data.data, KV v1 — в <mount>/<path> и берёт поля из data;
//	Watch  — опрос секрета с периодом и callback на изменение;
//	Props  — поля секрета как config.Props (строки конвертируются по типу);
//	Bind   — декод полей секрета в структуру (config.Props.Bind, strict JSON);
//	Enable — регистрация секции flecta.vault и компонента *Client в DI.
//
// # Секция
//
//	type Section struct {
//	    Addr          string        `json:"addr" validate:"required"`
//	    Token         config.Secret `json:"token"`
//	    Mount         string        `json:"mount" default:"secret"`
//	    Path          string        `json:"path" validate:"required"`
//	    KVVersion     int           `json:"kv_version" default:"2"`
//	    Timeout       time.Duration `json:"timeout" default:"5s"`
//	    WatchInterval time.Duration `json:"watch_interval" default:"30s"`
//	    AllowHTTP     bool          `json:"allow_http"`
//	}
//
// Путь секции — flecta.vault:
//
//	{
//	  "flecta": {
//	    "vault": {
//	      "addr": "https://vault.internal:8200",
//	      "token": "${VAULT_TOKEN}",
//	      "mount": "secret",
//	      "path": "apps/billing",
//	      "kv_version": 2,
//	      "timeout": "5s"
//	    }
//	  }
//	}
//
// Token — config.Secret: значение маскируется в fmt, slog, JSON и Dump
// конфига. Addr без схемы трактуется как https; http:// разрешён только для
// loopback или при allow_http: true. Path — путь секрета по умолчанию: его
// читают Get и Watch, если path пуст.
//
// # Использование без DI
//
//	client, err := vault.New(&vault.Section{
//	    Addr:  "https://vault.internal:8200",
//	    Token: "s.xxxx",
//	    Path:  "apps/billing",
//	})
//	if err != nil {
//	    return err
//	}
//	defer client.Close()
//
//	secret, err := client.Get(ctx, "") // "" — Section.Path
//	if err != nil {
//	    return err
//	}
//	dsn, _ := secret["dsn"].(string)
//
// Новый клиент сеть не трогает: первый запрос делает Get (или Watch).
//
// # Использование через DI
//
//	vault.Enable()
//	app := flecta.New()
//	if err := app.Build(ctx); err != nil {
//	    return err
//	}
//	client, err := app.Container().Resolve[*vault.Client]()
//
// Enable идемпотентен и регистрирует ровно две вещи: секцию flecta.vault и
// конструктор *Client (vault.New) поверх неё. Клиент реализует lifecycle-
// контракт Shutdown, поэтому app.Close закрывает его автоматически.
//
// # Интеграция с config.Loader
//
// В flecta/config нет интерфейса источника (source). Слои загрузчика — это
// default-теги полей, файлы config.*, профили и программные оверрайды
// config.Set; Option-функции создаются только экспортируемыми
// конструкторами (WithFile, WithProfile, Set, Lenient, WithDecoder), а поля
// Loader закрыты. Поэтому сторонний пакет не может вклиниться между файлом и
// декодом, и функции вида
//
//	func (c *Client) Load(ctx context.Context, path string) config.Source
//
// в пакете нет — её не к чему подключить. Взамен есть три рабочих способа.
//
// Способ 1 — компонент: Enable регистрирует *Client, секреты читаются из кода
// через Get. Это основной путь.
//
// Способ 2 — Props/Bind: поля секрета читаются через config.Props, то есть тем
// же кодеком, что и секции. Props.Get конвертирует строки в целевой тип
// (time.Duration, int, config.Secret, срезы, мапы, свой TextUnmarshaler),
// Bind — строгий JSON-декод (config.Props.Bind):
//
//	props, err := client.Props(ctx, "apps/billing")
//	dsn, err := props.Get[string]("dsn")
//	var cfg DBSection
//	err = client.Bind(ctx, "apps/billing", &cfg)
//
// Способ 3 — оверрайд до Build: секрет раскладывается в flecta.Set, последний
// слой конфига, поэтому его видят и секции, и плейсхолдеры:
//
//	secret, err := client.Get(ctx, "apps/billing")
//	items := []any{
//		flecta.Config[vault.Section](flecta.Path("vault")),
//		flecta.Of(db.New),
//	}
//	for key, value := range secret {
//		items = append(items, flecta.Set("flecta.db."+key, value))
//	}
//	app := flecta.New(items...)
//
// Props.Get конвертирует строку в целевой тип, Bind — нет (это
// config.Props.Bind): строковые числа в Vault не станут int, читайте их через
// Props.Get по одному полю.
//
// Первый способ не требует Vault на этапе Build; второй и третий делают
// запрос из main до старта приложения. Имена ключей в способе 3 должны
// совпадать с полями секции: strict-режим отвергает лишние. Плейсхолдеры
// вида ${vault:...} не поддерживаются — ядро о Vault не знает.
//
// # Ошибки
//
// Ответ Vault с не-200 статусом — *Error:
//
//	type Error struct {
//	    StatusCode int
//	    Method     string
//	    Path       string
//	    Errors     []string
//	}
//
// errors.Is сопоставляет статус с сентинельными ошибками:
//
//	errors.Is(err, vault.ErrNotFound)     // 404
//	errors.Is(err, vault.ErrForbidden)    // 403
//	errors.Is(err, vault.ErrUnauthorized) // 401
//	errors.Is(err, vault.ErrClosed)       // клиент закрыт
//
// Таймаут и отмена контекста приходят обёрнутыми как обычно:
// errors.Is(err, context.DeadlineExceeded) и errors.Is(err, context.Canceled).
// Тело ответа в текст ошибки не попадает — только разобранный массив errors:
// Vault умеет возвращать значения секрета в теле, и они не должны оседать в
// логах.
//
// # Безопасность
//
//   - токен хранится в config.Secret и уходит только в заголовке
//     X-Vault-Token; пакет ничего не логирует;
//   - http-клиент не следует редиректам на другой хост (и запрещает
//     downgrade https→http): X-Vault-Token не утечёт через 307/308;
//   - plaintext http:// допускается только для loopback или при
//     allow_http: true;
//   - ошибки не содержат ни токена, ни заголовков, ни тела ответа;
//   - прочитанные секреты — обычные map[string]any, их маскировка остаётся
//     за вызывающим.
//
// # Ограничения
//
// У KV нет push-уведомлений, поэтому Watch — polling: изменение видно с
// задержкой до WatchInterval, каждый опрос — отдельный HTTP-запрос. Ошибка
// опроса завершает Watch, перезапуск — за вызывающим. После Close Get и
// Watch возвращают ErrClosed.
//
// Числа в JSON приходят как float64 (так работает encoding/json); если
// значение должно быть точным, храните его в Vault строкой.
package vault
