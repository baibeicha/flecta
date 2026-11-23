// Package config: секции, плейсхолдеры, Secret, Props.
package config

import (
	"errors"
	"log/slog"

	jsonv2 "encoding/json/v2"
)

// ErrNotImplemented — заглушка этапа скелета.
var ErrNotImplemented = errors.New("config: not implemented")

const redacted = "[REDACTED]"

// Secret — строка, которая маскируется в fmt, slog и JSON.
//
// Известная дырка: %#v на вложенной структуре печатает содержимое —
// документируется, закрывается линтером.
type Secret string

// Reveal возвращает исходное значение.
func (s Secret) Reveal() string { return string(s) }

// String маскирует значение.
func (s Secret) String() string { return redacted }

// GoString маскирует значение при %#v на самом Secret.
func (s Secret) GoString() string { return redacted }

// LogValue маскирует значение в slog.
func (s Secret) LogValue() slog.Value { return slog.StringValue(redacted) }

// MarshalJSON маскирует значение.
func (s Secret) MarshalJSON() ([]byte, error) { return []byte(`"[REDACTED]"`), nil }

// MarshalText маскирует значение.
func (s Secret) MarshalText() ([]byte, error) { return []byte(redacted), nil }

// UnmarshalText читает плейнтекст из env и плейсхолдеров.
func (s *Secret) UnmarshalText(b []byte) error {
	*s = Secret(b)
	return nil
}

// UnmarshalJSON читает плейнтекст из JSON.
func (s *Secret) UnmarshalJSON(b []byte) error {
	var raw string
	if err := jsonv2.Unmarshal(b, &raw); err != nil {
		return err
	}
	*s = Secret(raw)
	return nil
}

// IsZero сообщает, что секрет не задан.
func (s Secret) IsZero() bool { return s == "" }

// Decoder — формат конфига. Decode возвращает generic-дерево,
// которое нормализуется в JSON и декодируется единственным путём.
type Decoder interface {
	Name() string
	Decode(data []byte) (any, error)
}

// JSONDecoder — встроенный декодер.
type JSONDecoder struct{}

// Name возвращает имя формата.
func (JSONDecoder) Name() string { return "json" }

// Decode разбирает JSON в generic-дерево.
func (JSONDecoder) Decode(data []byte) (any, error) {
	var v any
	if err := jsonv2.Unmarshal(data, &v); err != nil {
		return nil, err
	}
	return v, nil
}

// JSON возвращает встроенный декодер.
func JSON() Decoder { return JSONDecoder{} }

// Validator — расширяемая валидация секции.
type Validator interface {
	Validate(path string, dst any) error
}
