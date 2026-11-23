package discovery

import (
	"context"
	"fmt"
)

// staticResolver отдаёт инстансы из заранее заданного конфига.
type staticResolver struct {
	services map[string][]Instance
}

var _ Resolver = (*staticResolver)(nil)

// NewStatic создаёт резолвер из конфига map[service][]Instance.
//
// Входная map и Metadata копируются, поэтому их последующее изменение не
// влияет на резолвер. Запрос незарегистрированного сервиса возвращает
// ошибку с ErrNotFound.
func NewStatic(services map[string][]Instance) Resolver {
	cp := make(map[string][]Instance, len(services))
	for name, list := range services {
		cp[name] = cloneInstances(list)
	}
	return &staticResolver{services: cp}
}

// Resolve возвращает сконфигурированные инстансы сервиса.
func (s *staticResolver) Resolve(ctx context.Context, service string) ([]Instance, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if service == "" {
		return nil, fmt.Errorf("discovery: static: %w: empty service name", ErrInvalidService)
	}
	list, ok := s.services[service]
	if !ok {
		return nil, fmt.Errorf("discovery: static: service %q: %w", service, ErrNotFound)
	}
	return cloneInstances(list), nil
}

// Watch не поддерживается статическим резолвером.
func (*staticResolver) Watch(context.Context, string, func([]Instance)) error {
	return fmt.Errorf("discovery: static: %w", ErrWatchUnsupported)
}
