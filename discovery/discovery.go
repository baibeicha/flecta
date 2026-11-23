// Package discovery — обнаружение сервисов: резолверы адресов, балансировка
// между инстансами и кеширующий менеджер с периодическим обновлением.
//
// Пакет зависит только от стандартной библиотеки.
package discovery

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Instance — один инстанс сервиса.
type Instance struct {
	// Addr — адрес подключения в форме host:port.
	Addr string
	// Weight — вес при взвешенной балансировке; <= 0 трактуется как 1.
	Weight int
	// Metadata — произвольные атрибуты инстанса.
	Metadata map[string]string
}

// Resolver находит инстансы сервиса по имени.
//
// Watch — опциональная возможность резолвера: реализации без поддержки
// подписки возвращают ErrWatchUnsupported.
type Resolver interface {
	// Resolve возвращает текущий набор инстансов сервиса.
	Resolve(ctx context.Context, service string) ([]Instance, error)
	// Watch вызывает fn при изменении набора инстансов и блокируется до
	// отмены ctx. Если подписка не поддерживается — ErrWatchUnsupported.
	Watch(ctx context.Context, service string, fn func([]Instance)) error
}

// ResolverFunc — адаптер функции к интерфейсу Resolver.
type ResolverFunc func(ctx context.Context, service string) ([]Instance, error)

var _ Resolver = ResolverFunc(nil)

// Resolve вызывает f.
func (f ResolverFunc) Resolve(ctx context.Context, service string) ([]Instance, error) {
	if f == nil {
		return nil, errors.New("discovery: resolver func is nil")
	}
	return f(ctx, service)
}

// Watch не поддерживается ResolverFunc.
func (ResolverFunc) Watch(context.Context, string, func([]Instance)) error {
	return fmt.Errorf("discovery: resolver func: %w", ErrWatchUnsupported)
}

var (
	// ErrNotFound — сервис не найден или у него нет инстансов.
	ErrNotFound = errors.New("service not found")
	// ErrWatchUnsupported — резолвер не поддерживает Watch.
	ErrWatchUnsupported = errors.New("watch is not supported")
	// ErrInvalidService — некорректное имя сервиса.
	ErrInvalidService = errors.New("invalid service name")
	// ErrClosed — менеджер уже закрыт.
	ErrClosed = errors.New("manager is closed")
)

const (
	// DefaultTTL — TTL кеша по умолчанию для DNS и Manager.
	DefaultTTL = 30 * time.Second
	// DefaultTimeout — таймаут одного Resolve в Manager.
	DefaultTimeout = 5 * time.Second
)

// cloneInstances возвращает независимую копию списка: слайс и Metadata
// копируются, чтобы вызывающий не мог испортить кеш резолвера.
func cloneInstances(src []Instance) []Instance {
	if src == nil {
		return nil
	}
	out := make([]Instance, len(src))
	for i, in := range src {
		out[i] = cloneInstance(in)
	}
	return out
}

func cloneInstance(in Instance) Instance {
	if in.Metadata == nil {
		return in
	}
	md := make(map[string]string, len(in.Metadata))
	for k, v := range in.Metadata {
		md[k] = v
	}
	in.Metadata = md
	return in
}
