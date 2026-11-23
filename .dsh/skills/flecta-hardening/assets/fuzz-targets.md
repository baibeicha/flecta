# Fuzz-targets flecta — цели, шаблоны, порядок внедрения

Состояние на 2026-11-23 16:15: `func Fuzz` — **0** (проверено
`Get-ChildItem -Recurse -Filter *_test.go | Select-String '^func Fuzz'`), `testing.F` не
используется нигде, нативный фаззинг Go не включён ни в один гейт. Это P1-пробел:
парсеры недоверенного ввода (роутер, bind, JWT, OIDC, DPoP, qb, upload, CORS,
placeholders, httpc) — идеальные кандидаты для `go test -fuzz`.

## 0. Правила размещения

- Файл: `<пакет>/fuzz_test.go` (не обязательно `*_fuzz_test.go`, но такое имя
  облегчает grep). Для **неэкспортированных** функций — `package <pkg>` (внутренний
  фаззинг), для публичного API — `package <pkg>_test`.
- Seed corpus: `testdata/fuzz/<FuzzTargetName>/<hash>` — кладётся в git. Первый seed
  добавляй руками (валидный пример), остальное Go кэширует в `GOCACHE`.
- Один target = одна функция ввода. Не смешивай JSON и multipart в одном fuzz.
- Каждый target обязан: (а) не паниковать на любом входе, (б) не зависать
  (никаких сетевых вызовов и `time.Sleep` в теле; время — фиксированное через
  инъекцию `WithClock`), (в) проверять инварианты явно, а не «просто не упасть».
- Fuzz не заменяет unit-тесты: найденный вход превращается в обычный
  table-тест/seed, fuzz-функция остаётся регрессионным щитом.

## 1. Smoke-команды (Windows PowerShell 5.1)

```powershell
$Root = 'D:\go\flecta'; Set-Location $Root

# один target, 10 секунд (минимум для PR)
go test -run '^$' -fuzz=FuzzParsePattern -fuzztime=10s ./web

# несколько целей пакета по очереди
foreach ($f in 'FuzzParsePattern','FuzzTrustedHosts') {
    go test -run '^$' -fuzz=$f -fuzztime=10s ./web
    if ($LASTEXITCODE -ne 0) { Write-Host "FUZZ FAIL: $f"; exit 1 }
}

# ночной прогон (30–60 мин на target)
go test -run '^$' -fuzz=FuzzJWTVerify -fuzztime=30m ./auth/jwt
```

Требования к окружению: `go1.27.4` (см. `go.mod`), фаззинг использует
`GOMAXPROCS` воркеров — на машине с 16 CPU один target грузит все ядра; не запускай
fuzz параллельно с benchmark-сессией.

CI smoke (в job `test`, после unit-тестов): каждая цель 10–30 с, суммарно ≤ 5 мин;
падение = fail сборки. Fuzz на 30–60 мин — nightly.

## 2. Цели P1 (security/парсеры недоверенного ввода)

| # | Target | Пакет, файл | Вход | Что проверять | Приоритет |
|---|--------|-------------|------|---------------|-----------|
| 1 | `FuzzParsePattern` | `web`, `web/fuzz_test.go` (`package web`) | `p string` | `parsePattern(p)` не паникует; ошибка при невалидном; успешный результат round-trip через `joinPath`/`Router.GET`; catch-all только последним; нет пустых сегментов | P1 |
| 2 | `FuzzBindJSON` | `web`, `package web` | `body []byte` | `bindBody` не паникует; на валидном JSON заполняет структуру; unknown-field/validate ошибки — не паника; лимит размера | P1 |
| 3 | `FuzzJWTVerify` | `auth/jwt` | `token string` | `Signer.Verify(token)`: произвольный токен → ошибка, не паника; alg confusion (alg=none/HS256 с RSA-ключом) отвергается; claims после verify валидны по времени/iss/aud | P1 |
| 4 | `FuzzOIDCClaims` | `auth/oidc` (`package oidc`) | `raw []byte` | `expiryFromClaims`/`audienceMatches`/`tokenTypeError` не паникуют на произвольном JSON; exp/aud/typ обязательны; числовые типы (json.Number) не приводят к overflow | P1 |
| 5 | `FuzzOIDCState` | `auth/oidc` (`package oidc`) | `id string`, `ttl int64` | `MemoryStateStore.Put/Take`: произвольный id → ошибка или вставка, не паника; повторный Take одноразовый; TTL не продлевается; purge не гонит гонку (см. race) | P1 |
| 6 | `FuzzDPoPProof` | `auth/oidc/dpop` | `proof string` | `Verifier.VerifyWithToken(...)`: произвольный proof → ошибка, не паника; проверяются htm/htu/jti/iat/ath; повтор jti отвергается; replay store вызывается | P1 |
| 7 | `FuzzValidIdentifier` | `db/qb` | `s string` | `ValidIdentifier(s)`/`ValidateIdentifier(s)`: нет паники; `true` только для `^[A-Za-z_][A-Za-z0-9_]*(\.[...])?$`; возврат `true` ⇒ подстановка в SQL не даёт инъекцию (проверить `Select(...).From(s)` с `Build` и отсутствие `;`/кавычек) | P1 |
| 8 | `FuzzSanitizeFilename` | `web` (`package web`) | `name string` | `sanitizeFilename(name)` не паникует; не возвращает пустую строку на непустом входе, где это ломает `Upload.SafeName`; нет `..`, `/`, `\`, NUL, CR/LF; длина ограничена; результат идемпотентен (`f(f(x))==f(x)`) | P1 |
| 9 | `FuzzUploadMultipart` | `web` (`package web`) | `part []byte` | `bindFiles`/`UploadConfig.check` на битом multipart: ошибка, не паника; лимиты `MaxBytes`/`MaxFiles`/`AllowedTypes` не обходятся; имя файла санитизируется | P1 |
| 10 | `FuzzCORSParseOrigin` | `web/cors` (`package cors`) | `raw string` | `parseOrigin`/`normalizeOrigin`: `*` только для `*`; wildcard `https://*.example.com` матчит одну метку; нет паники на `null`, userinfo, пробелах, не-ASCII; `Vary: Origin` ставится при не-`*` | P1 |
| 11 | `FuzzTrustedHosts` | `web` (`package web`) | `host string` | `newHostList`/`normalizeHost`: произвольный `Host` не паникует; порт отбрасывается; wildcard `*.example.com` не матчит `a.b.example.com` (одна метка), не матчит `example.com`; пустой host → 400, не паника | P1 |
| 12 | `FuzzHTTPCResolveURL` | `httpc` (`package httpc`) | `ref string` | `resolveURL` (client.go:243): ошибка вместо паники; `..`/абсолютный host/смена схемы отклоняются (`ErrPathEscape`); cross-host флаг `true` только при реальной смене host; `url.JoinPath`-выход внутри base-пути | P1 |

### Шаблоны кода

**Внутренний парсер (web/router.go:670)** — `web/fuzz_test.go`:

```go
package web

import (
	"strings"
	"testing"
)

func FuzzParsePattern(f *testing.F) {
	for _, seed := range []string{"/", "/users/42", "/users/{id}", "/files/{path...}", "/a/b/c"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, p string) {
		segs, err := parsePattern(p) // web/router.go:670
		if err != nil {
			return // любой вход без паники уже норм; невалидный паттерн — ожидаемый путь
		}
		if !strings.HasPrefix(p, "/") {
			t.Fatalf("parsePattern accepted pattern without leading slash: %q", p)
		}
		for i, s := range segs {
			if s.wild && i != len(segs)-1 {
				t.Fatalf("catch-all not last in %q: %+v", p, segs)
			}
			if !s.wild && s.param == "" && s.lit == "" {
				t.Fatalf("empty segment in %q index %d", p, i)
			}
		}
	})
}
```

**Публичный API (JWT)** — `auth/jwt/fuzz_test.go`:

```go
package jwt

import (
	"testing"
	"time"
)

func FuzzJWTVerify(f *testing.F) {
	key := Key{Alg: HS256, Secret: []byte("fuzz-secret-fuzz-secret-fuzz-secret-32")}
	signer, err := NewSigner(key)
	if err != nil { f.Fatal(err) }
	good, err := signer.Sign(Claims{Subject: "u1", Expiry: time.Now().Add(time.Hour)})
	if err != nil { f.Fatal(err) }
	f.Add(good)
	f.Add("eyJhbGciOiJub25lIn0.eyJzdWIiOiJ1In0.")
	f.Add("..")
	f.Fuzz(func(t *testing.T, token string) {
		claims, err := signer.Verify(token) // auth/jwt/jwt.go:241
		if err != nil { return }
		if claims.Subject == "" && claims.Expiry.IsZero() {
			t.Fatalf("accepted empty claims for token %q", token)
		}
	})
}
```

**Парсер JSON/claims** — `auth/oidc/fuzz_test.go` (`package oidc`):

```go
package oidc

import (
	"encoding/json"
	"testing"
	"time"
)

func FuzzOIDCClaims(f *testing.F) {
	f.Add([]byte(`{"exp":2000000000,"aud":"client","typ":"Bearer"}`))
	f.Add([]byte(`{"exp":"never","aud":["a","b"],"typ":["at+jwt"]}`))
	f.Add([]byte(`null`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil { return }
		_ = expiryFromClaims(claimMap(m), time.Unix(1_700_000_000, 0)) // claims.go:104
		_ = audienceMatches(m["aud"], "client")                         // claims.go:81
		_ = tokenTypeError(claimMap(m), []string{"Bearer"}, "client")   // claims.go:149
	})
}
```

**Идентификаторы SQL** — `db/qb/fuzz_test.go` (`package qb`):

```go
package qb

import "testing"

func FuzzValidIdentifier(f *testing.F) {
	for _, s := range []string{"users", "public.users", "_x1", "a.b", "1bad", `"x"`, "a; DROP TABLE t"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if ValidIdentifier(s) { // identifier.go:29
			if err := ValidateIdentifier(s); err != nil { // identifier.go:33
				t.Fatalf("ValidIdentifier(%q)=true, но ValidateIdentifier вернул %v", s, err)
			}
		}
		if _, err := Select("id").From(s).Build("postgres"); err != nil {
			_ = err // ожидаемо для невалидных; главное — без паники и без выполнения SQL
		}
	})
}
```

## 3. Цели P2 (ввод/вывод и не-security парсеры)

| # | Target | Пакет | Вход | Инвариант |
|---|--------|-------|------|-----------|
| 13 | `FuzzSSEEvent` | `web/sse` | `id, name string`, `data []byte` | `Event.validate` отвергает CR/LF и превышение `Max*Len`; `Writer.Send` на httptest.ResponseRecorder не паникует и не пишет больше лимита; `normalizeData` идемпотентен |
| 14 | `FuzzParseTemplate` | `config` (`package config`) | `s string` | `parseTemplate`/`expandString` (placeholder.go:27,126): ошибка вместо паники; `${VAR:default}` с вложенными/незакрытыми скобками не приводит к бесконечной рекурсии; `$${` экранирование соблюдается |
| 15 | `FuzzParseTLSVersion` | `web` (`package web`) | `v string` | `parseTLSVersion` (server.go:341): принимает только `1.2`/`1.3` (и документированные синонимы), на остальном — ошибка; legacy TLS не включается молча |
| 16 | `FuzzParsePprofNets` | `web` (`package web`) | `s string` | `parsePprofNets` (server.go:471): CIDR/IP парсится строго; `0.0.0.0/0` не обходит ожидания (явный allow — осознанное решение), мусор → ошибка |
| 17 | `FuzzMetricNames` | `web/metrics` (`package metrics`) | `name, label, help string` | `validMetricName`/`validLabelName`/`escapeLabelValue`/`escapeHelp` (metrics.go:429,447,762,784): Prometheus text 0.0.4 остаётся парсибельным и не даёт инъекцию `\n`/`"` |
| 18 | `FuzzRetryAfter` | `httpc` (`package httpc`) | `v string` | `parseRetryAfter` (client.go:459): произвольный `Retry-After` → валидная `time.Duration` в разумных пределах либо 0, без паники |
| 19 | `FuzzRedact` | `log` (`package log`), `httpc` (`package httpc`) | `key, value string` | redaction secret-ключей (`log/redact.go:40`, `httpc/redact.go:61`): секрет не попадает в вывод, URL userinfo вырезается, обычный текст не портится сверх меры |
| 20 | `FuzzOpenAPIYAML` | `web/openapi` (`package openapi`) | `doc map[string]any`/строка описания | `writeYAMLValue`/`yamlScalar` (openapi.go:461,572): любой значение → валидная YAML-строка; числа/строки не теряют тип; нет паники |
| 21 | `FuzzCLIProjectName` | `internal/cli` | `name string` | `NewProject`/`projectFiles` (new.go, templates.go): имя проекта не создаёт path traversal (`../`), не ломает `go.mod`; отказ — ошибка, не паника |

## 4. Порядок внедрения (по волнам)

1. **Волна 1 (P1, ~1 день):** #1, #3, #7, #8, #9, #10, #11, #12 — дешёвые парсеры,
   сразу дают CI-smoke. Seed corpus — по 3–5 строк, найденные падения → regression.
2. **Волна 2 (P1, auth):** #4, #5, #6 — требуют аккуратной инъекции времени/clock и
   replay store; обязательны после любых правок OIDC/DPoP.
3. **Волна 3 (P2):** #2, #13–#21 — по мере появления CI-времени.
4. **Правило каденции:** каждый security-фикс (см. `04-testing-fuzzing.md`, §8) обязан
   либо добавить target, либо добавить seed в существующий; PR без этого не готов.

## 5. Критерии приёмки

- [ ] Для каждого P1-таргета: файл `fuzz_test.go`, минимум 3 seed в `testdata/fuzz/`,
      зелёный `go test -run '^$' ./<pkg>` (seed-прогон без `-fuzz`).
- [ ] Smoke в CI: все P1-таргеты по 10–30 с, суммарно ≤ 5 мин, падений нет.
- [ ] Ночной прогон: 30–60 мин на каждый P1-таргет без новых падений; найденные
      входы добавлены в seed corpus и закрыты обычным тестом.
- [ ] Ни один fuzz-таргет не делает сетевых вызовов, не спит и не зависит от
      реального времени (только инъекция clock / `testing/synctest`).
- [ ] `go test -fuzz=... -fuzztime=10s` не оставляет незакоммиченного корпуса в
      `testdata` (новые файлы — осознанно, в отдельном коммите).
- [ ] Отчёт: `Fuzz: N targets / M мин smoke / 0 crashes` в релизном гейте.
