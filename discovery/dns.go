package discovery

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DNSOptions настраивает DNS-резолвер.
type DNSOptions struct {
	// LookupSRV выполняет поиск SRV-записей; сигнатура совместима с
	// net.Resolver.LookupSRV. nil означает net.DefaultResolver.LookupSRV.
	LookupSRV func(ctx context.Context, service, proto, name string) (string, []*net.SRV, error)
	// TTL — время жизни записи в кеше. <= 0 означает DefaultTTL.
	TTL time.Duration
}

type dnsEntry struct {
	instances []Instance
	expires   time.Time
}

// dnsCall — один выполняющийся запрос: параллельные Resolve ждут его
// результата, а не ходят в DNS повторно.
type dnsCall struct {
	done      chan struct{}
	instances []Instance
	err       error
}

type dnsResolver struct {
	lookupSRV func(context.Context, string, string, string) (string, []*net.SRV, error)
	ttl       time.Duration
	now       func() time.Time

	mu    sync.Mutex
	cache map[string]dnsEntry
	calls map[string]*dnsCall
}

var _ Resolver = (*dnsResolver)(nil)

// NewDNS создаёт резолвер SRV-записей с TTL-кешем.
//
// Имя сервиса задаётся в виде "_http._tcp.example.com"; допустимы также
// сокращения "_http.example.com", "http._tcp.example.com" и
// "http.example.com" (протокол tcp по умолчанию).
// Адрес инстанса собирается как target:port из SRV-записи, Weight берётся
// из поля SRV.Weight. Записи сортируются по priority (меньше — важнее),
// затем по весу и адресу.
func NewDNS(opts DNSOptions) Resolver {
	lookup := opts.LookupSRV
	if lookup == nil {
		lookup = net.DefaultResolver.LookupSRV
	}
	ttl := opts.TTL
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	return &dnsResolver{
		lookupSRV: lookup,
		ttl:       ttl,
		now:       time.Now,
		cache:     make(map[string]dnsEntry),
		calls:     make(map[string]*dnsCall),
	}
}

// Resolve возвращает инстансы из SRV-записей, кешируя их на TTL.
func (d *dnsResolver) Resolve(ctx context.Context, service string) ([]Instance, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	serviceName, proto, host, err := splitSRVName(service)
	if err != nil {
		return nil, fmt.Errorf("discovery: dns: %w: %v", ErrInvalidService, err)
	}
	key := "_" + serviceName + "._" + proto + "." + host

	d.mu.Lock()
	if e, ok := d.cache[key]; ok && d.now().Before(e.expires) {
		out := cloneInstances(e.instances)
		d.mu.Unlock()
		return out, nil
	}
	if c, ok := d.calls[key]; ok {
		d.mu.Unlock()
		select {
		case <-c.done:
			if c.err != nil {
				return nil, c.err
			}
			return cloneInstances(c.instances), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	c := &dnsCall{done: make(chan struct{})}
	d.calls[key] = c
	d.mu.Unlock()

	instances, lookupErr := d.lookup(ctx, serviceName, proto, host)
	if lookupErr != nil {
		if errors.Is(lookupErr, ErrNotFound) {
			lookupErr = fmt.Errorf("discovery: dns: %s: %w", key, ErrNotFound)
		} else {
			lookupErr = fmt.Errorf("discovery: dns: lookup SRV %s: %w", key, lookupErr)
		}
	}

	d.mu.Lock()
	if lookupErr == nil {
		d.cache[key] = dnsEntry{
			instances: cloneInstances(instances),
			expires:   d.now().Add(d.ttl),
		}
	}
	c.instances = instances
	c.err = lookupErr
	delete(d.calls, key)
	close(c.done)
	d.mu.Unlock()

	if lookupErr != nil {
		return nil, lookupErr
	}
	return cloneInstances(instances), nil
}

// Watch не поддерживается DNS-резолвером: SRV-записи опрашиваются по TTL.
func (*dnsResolver) Watch(context.Context, string, func([]Instance)) error {
	return fmt.Errorf("discovery: dns: %w", ErrWatchUnsupported)
}

func (d *dnsResolver) lookup(ctx context.Context, service, proto, host string) ([]Instance, error) {
	_, records, err := d.lookupSRV(ctx, service, proto, host)
	if err != nil {
		return nil, err
	}

	type record struct {
		instance Instance
		priority uint16
	}
	list := make([]record, 0, len(records))
	for _, rec := range records {
		if rec == nil {
			continue
		}
		target := strings.TrimSuffix(strings.TrimSpace(rec.Target), ".")
		if target == "" || target == "." {
			// "." означает, что сервис в этом домене не предоставляется.
			continue
		}
		list = append(list, record{
			instance: Instance{
				Addr:   net.JoinHostPort(target, strconv.Itoa(int(rec.Port))),
				Weight: int(rec.Weight),
			},
			priority: rec.Priority,
		})
	}
	if len(list) == 0 {
		return nil, ErrNotFound
	}

	sort.SliceStable(list, func(i, j int) bool {
		if list[i].priority != list[j].priority {
			return list[i].priority < list[j].priority
		}
		if list[i].instance.Weight != list[j].instance.Weight {
			return list[i].instance.Weight > list[j].instance.Weight
		}
		return list[i].instance.Addr < list[j].instance.Addr
	})

	out := make([]Instance, len(list))
	for i := range list {
		out[i] = list[i].instance
	}
	return out, nil
}

// splitSRVName разбирает имя сервиса на аргументы net.Resolver.LookupSRV.
func splitSRVName(name string) (service, proto, host string, err error) {
	n := strings.TrimSuffix(strings.TrimSpace(name), ".")
	if n == "" {
		return "", "", "", errors.New("empty name")
	}

	parts := strings.Split(n, ".")
	for _, part := range parts {
		if part == "" {
			return "", "", "", fmt.Errorf("%q: empty label", name)
		}
	}
	if strings.HasPrefix(parts[0], "_") {
		service = strings.TrimPrefix(parts[0], "_")
		if len(parts) < 2 {
			return "", "", "", fmt.Errorf("%q: want _service._proto.host", name)
		}
		if strings.HasPrefix(parts[1], "_") {
			proto = strings.TrimPrefix(parts[1], "_")
			host = strings.Join(parts[2:], ".")
		} else {
			proto = "tcp"
			host = strings.Join(parts[1:], ".")
		}
	} else {
		service = parts[0]
		if len(parts) >= 2 && strings.HasPrefix(parts[1], "_") {
			proto = strings.TrimPrefix(parts[1], "_")
			host = strings.Join(parts[2:], ".")
		} else {
			proto = "tcp"
			host = strings.Join(parts[1:], ".")
		}
	}

	if service == "" || proto == "" || host == "" {
		return "", "", "", fmt.Errorf("%q: want _service._proto.host", name)
	}
	return strings.ToLower(service), strings.ToLower(proto), strings.ToLower(host), nil
}
