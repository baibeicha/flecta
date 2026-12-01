// Package goatui интегрирует TUI-фреймворк github.com/baibeicha/goatui в flecta.
//
// Модуль поддерживает оба режима построения приложений GoatUI:
//   - goatui.App со вкладками (TabProvider или *goatui.App);
//   - window.WindowManager + router.Router с URL-маршрутами и Omnibar (Routable).
//
// Для базовой работы подключите Module() (или Enable() + ResetRegistry в тестах).
// Для запуска TUI в основном потоке используйте goatui.Run(app); для запуска
// в фоне вместе с HTTP/gRPC-серверами через lifecycle.Run установите
// background: true в секции flecta.goatui.
//
// Встроенная панель инспектора (живые slog-логи, проверки health.Registry,
// метрики и runtime-статистика) включается отдельно через InspectorModule() или
// EnableInspector().
package goatui
