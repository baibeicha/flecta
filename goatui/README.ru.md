# flecta/goatui

[English](README.md)

Интеграция TUI-фреймворка [GoatUI](https://github.com/baibeicha/goatui) в `flecta` (`github.com/baibeicha/flecta/goatui` `v0.1.0-b.1`).

## Возможности

- **Все режимы GoatUI (`flecta.goatui.mode`)**:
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
  - **Live-график метрик инспектора (кольцевой буфер, мультисерийный Braille-график)**:
    - Отрисовывает единый живой мультисерийный Braille-график (`v` / `V` или клик — переключение видимости; настраивается через `WithInspectorChart(bool)`).
    - Выделяет кольцевой буфер фиксированной вместимости только для активно собираемых метрик (`DefaultInspectorChartCapacity = 120` точек, задаётся через `WithInspectorChartCapacity(int)`); отключённые метрики буфер не выделяют.
    - Поддерживает предварительный выбор серий через `WithInspectorChartMetrics(names...)` (по имени метрики или `"name{label=val}"`) и одновременный вывод до 8 цветовых серий.
    - Клавиши управления при фокусе на таблице метрик:
      - `Space`: включить/отключить сбор сэмплов в кольцевой буфер для выбранной метрики
      - `Enter`: включить/отключить отображение выбранной метрики на Braille-графике
      - `n`: переключить нормализацию по сериям
      - `d`: переключить режим rate/delta (сбросы counter сглаживаются в `0`)
      - `z`: пауза/возобновление сбора точек на график
      - `x`: очистить накопленные сэмплы
      - `X`: отключить все серии
      - `+` / `=` и `-` / `_`: изменить долю высоты графика (25%–70%)

## Подключение

```go
fgui.Enable()
fgui.EnableInspector() // опционально

flecta.Use(flecta.Of(NewMyTabs))
log.Fatal(fgui.Run(flecta.New()))
```
