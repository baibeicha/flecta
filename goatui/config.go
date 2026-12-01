package goatui

import (
	"errors"
	"fmt"
	"strings"

	"github.com/baibeicha/goatui/pkg/theme"
)

// Режимы запуска TUI в Section.Mode.
const (
	// ModeAuto выбирает режим автоматически по зарегистрированным компонентам:
	// явная модель (WithModel), TabProvider -> "app", Routable -> "window",
	// по умолчанию — "app".
	ModeAuto = "auto"

	// ModeApp запускает *goatui.App со вкладками (TabProvider).
	ModeApp = "app"

	// ModeWindow запускает *window.WindowManager + *router.Router (Routable).
	ModeWindow = "window"

	// ModeModel запускает пользовательскую модель tea.Model напрямую.
	ModeModel = "model"
)

// Значения по умолчанию для секции flecta.goatui.
const (
	DefaultTitle        = "flecta"
	DefaultInitialRoute = "/"
	DefaultLogCapacity  = 500
)

var (
	// ErrInvalidConfig возвращается при некорректной секции flecta.goatui.
	ErrInvalidConfig = errors.New("goatui: invalid config")

	// ErrHostClosed возвращается при повторной инициализации после Shutdown.
	ErrHostClosed = errors.New("goatui: host closed")
)

// Section — секция конфига flecta.goatui.
type Section struct {
	// Title — заголовок приложения в режиме ModeApp.
	Title string `json:"title" default:"flecta"`

	// Mode — режим работы: "auto", "app", "window" или "model".
	Mode string `json:"mode" default:"auto" validate:"oneof=auto app window model"`

	// Theme — имя темы (встроенной или загруженной из ThemeFile/ThemeDir).
	Theme string `json:"theme"`

	// ThemeFile — путь к YAML-файлу темы для загрузки при старте.
	ThemeFile string `json:"theme_file"`

	// ThemeDir — каталог с YAML-темами (при наличии включается hot-reload).
	ThemeDir string `json:"theme_dir"`

	// InitialRoute — стартовый маршрут в режиме ModeWindow.
	InitialRoute string `json:"initial_route" default:"/"`

	// KittyKeyboard включает протокол Kitty Keyboard (по умолчанию false).
	KittyKeyboard bool `json:"kitty_keyboard" default:"false"`

	// CatchCtrlC перехватывает Ctrl+C как QuitMsg.
	CatchCtrlC bool `json:"catch_ctrl_c" default:"true"`

	// FPS ограничивает частоту отрисовки кадров (tea.WithFPS).
	// Значение 0 отключает ограничение (кадр рисуется на каждый батч событий).
	FPS int `json:"fps" default:"0" validate:"min=0"`

	// Background запускает tea.Program.Run в фоновой горутине внутри Init,
	// чтобы совмещать TUI с lifecycle.Run. Если false (по умолчанию), TUI
	// запускается в главном потоке через goatui.Run или host.Run.
	Background bool `json:"background" default:"false"`

	// SuppressStdout подавляет вывод обычного slog-хендлера в stdout, пока
	// активен терминальный драйвер GoatUI (при отключённом testkit-драйвере).
	SuppressStdout bool `json:"suppress_stdout" default:"true"`

	// LogCapacity — ёмкость кольцевого буфера живых логов для инспектора.
	LogCapacity int `json:"log_capacity" default:"500" validate:"min=1"`
}

func defaultSection() Section {
	return Section{
		Title:          DefaultTitle,
		Mode:           ModeAuto,
		InitialRoute:   DefaultInitialRoute,
		CatchCtrlC:     true,
		SuppressStdout: true,
		LogCapacity:    DefaultLogCapacity,
	}
}

func normalizeSection(cfg *Section) Section {
	if cfg == nil {
		return defaultSection()
	}
	s := *cfg
	s.Title = strings.TrimSpace(s.Title)
	if s.Title == "" {
		s.Title = DefaultTitle
	}
	s.Mode = strings.ToLower(strings.TrimSpace(s.Mode))
	if s.Mode == "" {
		s.Mode = ModeAuto
	}
	s.Theme = strings.TrimSpace(s.Theme)
	s.ThemeFile = strings.TrimSpace(s.ThemeFile)
	s.ThemeDir = strings.TrimSpace(s.ThemeDir)
	s.InitialRoute = strings.TrimSpace(s.InitialRoute)
	if s.InitialRoute == "" {
		s.InitialRoute = DefaultInitialRoute
	}
	if s.LogCapacity <= 0 {
		s.LogCapacity = DefaultLogCapacity
	}
	return s
}

func validateSection(s Section) error {
	switch s.Mode {
	case ModeAuto, ModeApp, ModeWindow, ModeModel:
	default:
		return fmt.Errorf("%w: unknown mode %q", ErrInvalidConfig, s.Mode)
	}
	if s.LogCapacity <= 0 {
		return fmt.Errorf("%w: log_capacity must be positive", ErrInvalidConfig)
	}
	if s.FPS < 0 {
		return fmt.Errorf("%w: fps must be non-negative", ErrInvalidConfig)
	}
	return nil
}

// NewThemeManager создаёт менеджер тем, загружает темы из ThemeDir/ThemeFile
// (если указаны) и применяет выбранную Theme.
func NewThemeManager(cfg *Section) (*theme.ThemeManager, error) {
	s := normalizeSection(cfg)
	tm := theme.NewThemeManager()

	if s.ThemeDir != "" {
		if _, err := tm.LoadDirectory(s.ThemeDir); err != nil {
			return nil, fmt.Errorf("%w: load theme_dir %q: %v", ErrInvalidConfig, s.ThemeDir, err)
		}
	}
	var loadedFileTheme string
	if s.ThemeFile != "" {
		loaded, err := tm.LoadFile(s.ThemeFile)
		if err != nil {
			return nil, fmt.Errorf("%w: load theme_file %q: %v", ErrInvalidConfig, s.ThemeFile, err)
		}
		loadedFileTheme = loaded.Name
	}

	target := s.Theme
	if target == "" {
		target = loadedFileTheme
	}
	if target != "" {
		if _, ok := tm.SetTheme(target); !ok {
			return nil, fmt.Errorf("%w: unknown theme %q", ErrInvalidConfig, target)
		}
	}
	return tm, nil
}
