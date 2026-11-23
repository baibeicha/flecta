package flecta

import (
	"log/slog"
	"reflect"

	"github.com/baibeicha/flecta/events"
)

// Opt — опция компонента.
type Opt interface{ isOpt() }

type optKind int

const (
	optAs optKind = iota
	optName
	optPrimary
	optPrivate
	optGroup
	optPath
	optNotListener
	optScoped
)

type opt struct {
	kind  optKind
	name  string
	group string
	typ   reflect.Type
}

func (*opt) isOpt() {}

// As сужает набор интерфейсов, под которыми экспонируется компонент.
func As[I any]() Opt { return &opt{kind: optAs, typ: reflect.TypeFor[I]()} }

// Name задаёт идентификатор компонента в ключе.
func Name(name string) Opt { return &opt{kind: optName, name: name} }

// Primary помечает реализатор как предпочитаемый для интерфейса.
func Primary() Opt { return &opt{kind: optPrimary} }

// Private ограничивает видимость пакетом регистрации.
func Private() Opt { return &opt{kind: optPrivate} }

// Group кладёт результат в именованную группу.
func Group(name string) Opt { return &opt{kind: optGroup, group: name} }

// Path задаёт явный путь секции конфига вместо конвенции.
func Path(path string) Opt { return &opt{kind: optPath, name: path} }

// NotListener отключает авто-подписку по Handle-методу.
func NotListener() Opt { return &opt{kind: optNotListener} }

// Scoped делает компонент экземпляром на scope (per-request/tenant).
func Scoped() Opt { return &opt{kind: optScoped} }

type optionKind int

const (
	optionWithConfig optionKind = iota
	optionWithProfile
	optionSet
	optionLenient
	optionEvents
	optionLogger
)

type option struct {
	kind   optionKind
	path   string
	value  any
	names  []string
	opts   []events.Option
	logger *slog.Logger
}

func (*option) isOption() {}

// WithConfig задаёт путь к файлу конфига (перекрывает авто-дискавери).
func WithConfig(path string) Option { return &option{kind: optionWithConfig, path: path} }

// WithProfile добавляет профиль: config.<profile>.json поверх базового файла.
func WithProfile(names ...string) Option {
	return &option{kind: optionWithProfile, names: names}
}

// Set добавляет программный оверрайд — последний слой конфига (тесты, CLI).
func Set(path string, v any) Option { return &option{kind: optionSet, path: path, value: v} }

// Lenient отключает strict-режим (неизвестные ключи под flecta игнорируются).
func Lenient() Option { return &option{kind: optionLenient} }

// WithEvents настраивает шину событий.
func WithEvents(opts ...events.Option) Option {
	return &option{kind: optionEvents, opts: opts}
}

// WithLogger подменяет логгер по умолчанию.
func WithLogger(l *slog.Logger) Option { return &option{kind: optionLogger, logger: l} }

func hasOpt(opts []Opt, kind optKind) bool {
	for _, o := range opts {
		if v, ok := o.(*opt); ok && v.kind == kind {
			return true
		}
	}
	return false
}

func optString(opts []Opt, kind optKind) string {
	for _, o := range opts {
		if v, ok := o.(*opt); ok && v.kind == kind {
			return v.name
		}
	}
	return ""
}
