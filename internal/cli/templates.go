package cli

import (
	"fmt"
	"io/fs"
	"strconv"
	"strings"
)

// projectFile — один файл скаффолда.
type projectFile struct {
	name    string
	content string
	perm    fs.FileMode
}

// projectFiles собирает содержимое нового проекта.
func projectFiles(name, module, replace string) []projectFile {
	sub := strings.NewReplacer(
		"{{NAME}}", name,
		"{{MODULE}}", module,
		"{{VERSION}}", DefaultFlectaVersion,
		"{{BT}}", "`",
		"{{FENCE}}", "```",
	)
	return []projectFile{
		{name: "go.mod", content: goModFile(module, replace), perm: 0o644},
		{name: "main.go", content: sub.Replace(mainFile), perm: 0o644},
		// config.yaml создаётся 0600: файл предназначен для секретов
		// (пароли, токены, DSN) и не должен быть доступен другим
		// пользователям даже до того, как в него что-то положат.
		{name: "config.yaml", content: configFile, perm: 0o600},
		{name: "Dockerfile", content: dockerFile, perm: 0o644},
		{name: "README.md", content: sub.Replace(readmeFile), perm: 0o644},
		{name: ".gitignore", content: sub.Replace(gitignoreFile), perm: 0o644},
		{name: "Makefile", content: sub.Replace(makefileFile), perm: 0o644},
	}
}

// goModFile пишет go.mod: зависимость от flecta и, при --local, replace.
func goModFile(module, replace string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "module %s\n\ngo 1.27\n\nrequire github.com/baibeicha/flecta %s\n", module, DefaultFlectaVersion)
	if replace != "" {
		fmt.Fprintf(&b, "\nreplace github.com/baibeicha/flecta => %s\n", quoteModPath(replace))
	}
	return b.String()
}

// quoteModPath берёт путь в кавычки, если он содержит пробелы или кавычки.
func quoteModPath(p string) string {
	if strings.ContainsAny(p, " \t\"") {
		return strconv.Quote(p)
	}
	return p
}

// mainFile — точка входа: web, health и lifecycle.
const mainFile = `// Command {{NAME}} — сервис на flecta.
package main

import (
	"context"
	"log/slog"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/lifecycle"
	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/flecta/web/health"
)

// App — корень приложения: маршруты описаны в Routes.
type App struct{}

// NewApp создаёт приложение.
func NewApp() *App { return &App{} }

// Routes реализует web.Routable: сервер вызывает его при старте.
func (App) Routes(r *web.Router) {
	r.GET("/hello", func(context.Context) (map[string]string, error) {
		return map[string]string{"message": "hello from {{NAME}}"}, nil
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
`

// configFile — эталон конфигурации с префиксом flecta.
//
// Файл создаётся с правами 0600: секреты (пароли, токены, DSN) храните только
// через env-плейсхолдеры ${VAR} или внешний провайдер секретов, а не
// литералами в репозитории.
const configFile = `# Конфигурация сервиса: секции фреймворка живут под ключом flecta.
#
# Секреты не храните здесь: используйте env-плейсхолдеры (${VAR}) или
# внешний провайдер секретов. Файл создаётся с правами 0600.
flecta:
  http:
    addr: ":8080"
    log_routes: true
  log:
    level: info
    format: text
  health:
    live_path: /healthz
    ready_path: /readyz
`

// dockerFile — multi-stage сборка статического бинарника.
const dockerFile = `# syntax=docker/dockerfile:1

# ---- build stage ----
FROM golang:1.27-alpine AS build

WORKDIR /src

# Зависимости отдельным слоем: они меняются реже исходников.
COPY go.mod ./
RUN go mod download

COPY . .

# CGO выключен: получается статический бинарник без libc.
ENV CGO_ENABLED=0
RUN go build -trimpath -ldflags="-s -w" -o /out/app .

# ---- runtime stage ----
FROM alpine:3.21

RUN adduser -D -u 10001 app
WORKDIR /app

COPY --from=build /out/app /app/app
# config.yaml создаётся в репозитории с 0600 и копируется с теми же правами:
# в нём могут оказаться секреты, если их положили туда вручную.
COPY --chmod=600 config.yaml /app/config.yaml

USER app
EXPOSE 8080
ENTRYPOINT ["/app/app"]
`

// gitignoreFile — мусор сборки, секреты и файлы редакторов.
const gitignoreFile = `# Сборка
/bin/
/app
/app.exe
*.exe
/{{NAME}}

# Локальные секреты
.env
config.local.*

# Покрытие
coverage.out
coverage.html

# Редакторы и ОС
.idea/
.vscode/
.DS_Store
`

// makefileFile собирается конкатенацией: отступы в правилах Makefile —
// настоящие табы, а не пробелы.
const makefileFile = "APP ?= {{NAME}}\n" +
	"BIN ?= bin/$(APP)\n" +
	"GO ?= go\n" +
	"\n" +
	".PHONY: run test build vet tidy\n" +
	"\n" +
	"run:\n" +
	"\t$(GO) run .\n" +
	"\n" +
	"test:\n" +
	"\t$(GO) test ./... -count=1\n" +
	"\n" +
	"build:\n" +
	"\tCGO_ENABLED=0 $(GO) build -trimpath -ldflags=\"-s -w\" -o $(BIN) .\n" +
	"\n" +
	"vet:\n" +
	"\t$(GO) vet ./...\n" +
	"\n" +
	"tidy:\n" +
	"\t$(GO) mod tidy\n"

// readmeFile — описание проекта. Вместо обратных кавычек используются
// плейсхолдеры {{BT}} и {{FENCE}}: сырая строка их не допускает.
const readmeFile = `# {{NAME}}

Сервис на [flecta](https://github.com/baibeicha/flecta): HTTP-сервер,
health-проверки, конфиг и graceful shutdown из коробки.

## Требования

- Go 1.27+
- flecta {{VERSION}} (уже в {{BT}}go.mod{{BT}})

## Быстрый старт

{{FENCE}}sh
go run .
{{FENCE}}

Проверка:

{{FENCE}}sh
curl http://localhost:8080/hello
curl http://localhost:8080/healthz
curl http://localhost:8080/readyz
{{FENCE}}

## Маршруты

| метод | путь | назначение |
| ----- | ---- | ---------- |
| GET | {{BT}}/hello{{BT}} | приветствие |
| GET | {{BT}}/healthz{{BT}} | liveness |
| GET | {{BT}}/readyz{{BT}} | readiness |

## Конфигурация

Значения по умолчанию продублированы в {{BT}}config.yaml{{BT}}:

| ключ | значение | назначение |
| ---- | -------- | ---------- |
| {{BT}}flecta.http.addr{{BT}} | {{BT}}:8080{{BT}} | адрес HTTP-сервера |
| {{BT}}flecta.log.level{{BT}} | {{BT}}info{{BT}} | debug, info, warn, error |
| {{BT}}flecta.health.live_path{{BT}} | {{BT}}/healthz{{BT}} | liveness |
| {{BT}}flecta.health.ready_path{{BT}} | {{BT}}/readyz{{BT}} | readiness |

Ядро flecta декодирует JSON; YAML подключается отдельным модулем
{{BT}}github.com/baibeicha/flecta/config/yaml{{BT}}. Чтобы {{BT}}config.yaml{{BT}}
читался, добавьте зависимость и пустой импорт:

{{FENCE}}sh
require github.com/baibeicha/flecta/config/yaml {{VERSION}}

import _ "github.com/baibeicha/flecta/config/yaml"
{{FENCE}}

Пока драйвер не подключён, действуют значения по умолчанию из таблицы выше.

## Структура

{{FENCE}}
main.go       точка входа: web, health, lifecycle
config.yaml   конфиг с префиксом flecta
Dockerfile    multi-stage, статический бинарник
Makefile      run / test / build / vet / tidy
{{FENCE}}

## Сборка

{{FENCE}}sh
make run     # go run .
make test    # go test ./... -count=1
make build   # бинарник в bin/{{NAME}}
{{FENCE}}

## Docker

{{FENCE}}sh
docker build -t {{NAME}} .
docker run --rm -p 8080:8080 {{NAME}}
{{FENCE}}
`
