# flecta/goatui

Интеграция TUI-фреймворка [GoatUI](https://github.com/baibeicha/goatui) в `flecta`.

## Возможности

- **Оба режима GoatUI (`flecta.goatui.mode`)**:
  - `app` — вкладки на `*goatui.App`: реализуйте `goatui.TabProvider` (`RegisterTabs(*goatui.App)`).
  - `window` — стек экранов и URL-навигация на `*window.WindowManager` + `*router.Router`: реализуйте `goatui.Routable` (`Routes(*router.Router)`).
  - `model` — произвольная `tea.Model` через `goatui.WithModel(...)`.
  - `auto` (по умолчанию) — выбирает режим автоматически по зарегистрированным компонентам (`TabProvider`, `Routable`, `tea.Model`).
- **Жизненный цикл**:
  - `goatui.Run(app)` поднимает DI-граф (`Init` HTTP/gRPC/БД), запускает `tea.Program.Run` на главном потоке и после выхода закрывает контейнер (`Close`).
  - При `background: true` в конфиге `Host.Init` запускает `tea.Program` в фоне для совместимости с `lifecycle.Run`, а `Shutdown` корректно завершает программу и ждёт восстановления терминала.
- **Безопасное логирование, FPS и мост событий**:
  - `*LogBuffer` буферизует `slog`-записи и при `suppress_stdout: true` подавляет вывод в `stdout`, пока активен терминал GoatUI.
  - Параметр `fps` в `flecta.goatui` ограничивает частоту рендера через `tea.WithFPS`.
  - `goatui.Bridge[E]` пересылает события из `events.Bus` в цикл сообщений GoatUI через `goatui.Sender`.
  - Пользовательские экраны в `ModeApp`, реализующие `ConsumesKey(input.Key) bool`, сохраняют ввод без перехвата глобальными клавишами `App`.
- **Opt-in инспектор flecta (`InspectorModule` / `EnableInspector`)**:
  - Включается отдельно и добавляет вкладку `Inspector` (в режиме `app`) или маршрут `/flecta/inspector` в `Router`/`Omnibar` (в режиме `window`).
  - Показывает живые `slog`-логи с фильтром по уровню (`l`), автопрокруткой (`f`), очисткой (`c`), а также сортируемые таблицы (`VirtualTable`) проверок `health.Registry` и сэмплов `metrics.Registry` (`r` — обновить, `p` / `Tab` — фокус панели, `s` — сортировка).

## Подключение

```go
fgui.Enable()
fgui.EnableInspector() // опционально

flecta.Use(flecta.Of(NewMyTabs))
log.Fatal(fgui.Run(flecta.New()))
```
