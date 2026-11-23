// Package consul — провайдер конфигурации Consul KV для flecta/config.
//
// Пакет — отдельный модуль github.com/baibeicha/flecta/config/consul: ядро
// flecta/config остаётся без внешних зависимостей, а HTTP-клиент Consul
// подключается явным импортом. Зависимости — только stdlib: net/http и
// encoding/json. Официальный github.com/hashicorp/consul/api не нужен.
//
// # Возможности
//
//	Get    — значение точного ключа как набор полей;
//	List   — рекурсивный список ключей под префиксом;
//	Enable — регистрация секции flecta.consul и компонента *Client в DI.
//
// # Секция
//
//	type Section struct {
//	    Addr       string        `json:"addr" default:"http://127.0.0.1:8500"`
//	    Token      config.Secret `json:"token"`
//	    Prefix     string        `json:"prefix" default:"flecta"`
//	    Datacenter string        `json:"datacenter"`
//	    Timeout    time.Duration `json:"timeout" default:"5s"`
//	}
//
// Путь секции — flecta.consul:
//
//	{
//	  "flecta": {
//	    "consul": {
//	      "addr": "http://127.0.0.1:8500",
//	      "token": "${CONSUL_HTTP_TOKEN}",
//	      "prefix": "flecta",
//	      "datacenter": "dc1",
//	      "timeout": "5s"
//	    }
//	  }
//	}
//
// Token — config.Secret: значение маскируется в fmt, slog, JSON и Dump
// конфига. Addr без схемы трактуется как http. Prefix — корень KV: Get читает
// <Section.Prefix>/<key>, List — ключи под <Section.Prefix>/<prefix>/.
// Datacenter уходит параметром dc, пустое значение означает датацентр агента.
//
// # Get и List
//
// Get делает GET /v1/kv/<Section.Prefix>/<key> (точный ключ) и разбирает
// значение:
//
//   - пустое значение (Value = null или пустая base64-строка) — пустая строка,
//     JSON null внутри значения остаётся nil;
//   - валидный JSON-объект возвращается как map его полей;
//   - любой другой JSON (массив, строка, число, bool) или plain-строка
//     оборачивается в map под последним сегментом ключа.
//
// Пример:
//
//	flecta/db          = {"host":"db.internal","port":5432}
//	flecta/db/dsn      = postgres://db/app
//	flecta/db/options  = {"pool":10}
//
//	client.Get(ctx, "db")        // {"host":"db.internal","port":5432}
//	client.Get(ctx, "db/dsn")    // {"dsn":"postgres://db/app"}
//	client.List(ctx, "db")       // {"dsn":"postgres://db/app", "options":{"pool":10}}
//
// List делает GET /v1/kv/<Section.Prefix>/<prefix>/?recurse и возвращает map,
// где ключ — путь относительно корня списка: flecta/db/pool/size →
// "pool/size". Ключи-каталоги (имена с завершающим слешем) пропускаются;
// точный ключ, равный корню списка, в результат не входит — его читает Get.
// Пустой prefix означает весь Section.Prefix. Пустой ответ или 404 —
// ErrNotFound.
//
// Значения в JSON разбираются encoding/json, поэтому числа приходят float64,
// а не int. Если значение должно быть точным или строковым, храните его в
// Consul строкой: "5432" останется строкой, 5432 станет float64.
//
// # Использование без DI
//
//	client, err := consul.New(&consul.Section{
//	    Addr:   "http://127.0.0.1:8500",
//	    Token:  "xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx",
//	    Prefix: "flecta",
//	})
//	if err != nil {
//	    return err
//	}
//	defer client.Close()
//
//	db, err := client.Get(ctx, "db")
//	if err != nil {
//	    return err
//	}
//	dsn, _ := db["dsn"].(string)
//
// Новый клиент сеть не трогает: первый запрос делает Get или List.
//
// # Использование через DI
//
//	consul.Enable()
//	app := flecta.New()
//	if err := app.Build(ctx); err != nil {
//	    return err
//	}
//	client, err := app.Container().Resolve[*consul.Client]()
//
// Enable идемпотентен и регистрирует ровно две вещи: секцию flecta.consul и
// конструктор *Client (consul.New) поверх неё. Клиент реализует lifecycle-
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
//	func (c *Client) Load(ctx context.Context, key string) config.Source
//
// в пакете нет — её не к чему подключить. Взамен есть два рабочих способа.
//
// Способ 1 — компонент: Enable регистрирует *Client, значения читаются из кода
// через Get и List. Это основной путь.
//
// Способ 2 — оверрайд до Build: значения раскладываются в flecta.Set,
// последний слой конфига, поэтому их видят и секции, и плейсхолдеры:
//
//	vals, err := client.List(ctx, "db")
//	if err != nil {
//	    return err
//	}
//	items := []any{
//	    flecta.Config[consul.Section](flecta.Path("consul")),
//	    flecta.Of(db.New),
//	}
//	for key, value := range vals {
//	    items = append(items, flecta.Set("flecta.db."+strings.ReplaceAll(key, "/", "."), value))
//	}
//	app := flecta.New(items...)
//
// Имена ключей в способе 2 должны совпадать с полями секции: strict-режим
// отвергает лишние. Плейсхолдеры вида ${consul:...} не поддерживаются — ядро о
// Consul не знает.
//
// # Ошибки
//
// Ответ Consul с не-200 статусом — *Error:
//
//	type Error struct {
//	    StatusCode int
//	    Method     string
//	    Path       string
//	}
//
// errors.Is сопоставляет статус с сентинельными ошибками:
//
//	errors.Is(err, consul.ErrNotFound)     // 404
//	errors.Is(err, consul.ErrForbidden)    // 403
//	errors.Is(err, consul.ErrUnauthorized) // 401
//	errors.Is(err, consul.ErrClosed)       // клиент закрыт
//
// Таймаут и отмена контекста приходят обёрнутыми как обычно:
// errors.Is(err, context.DeadlineExceeded) и errors.Is(err, context.Canceled).
// Тело ответа в текст ошибки не попадает — только статус и путь.
//
// # Безопасность
//
//   - токен хранится в config.Secret и уходит только в заголовке
//     X-Consul-Token; пакет ничего не логирует;
//   - ошибки не содержат ни токена, ни заголовков, ни тела ответа;
//   - по умолчанию клиент не следует редиректам на другой хост, чтобы stdlib
//     не скопировал заголовок с токеном чужому серверу;
//   - прочитанные значения — обычные map[string]any, их маскировка остаётся за
//     вызывающим.
//
// # Ограничения
//
// У KV нет push-уведомлений, и подписки в API пакета нет: значения читаются
// запросом на каждое обращение. После Close Get и List возвращают ErrClosed.
// Размер тела ответа ограничен 16 MiB — рекурсивный список очень большого
// префикса вернёт ошибку, а не съест память.
package consul
