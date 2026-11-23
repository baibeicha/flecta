package discovery

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDNSResolveSRV(t *testing.T) {
	var gotService, gotProto, gotName string
	calls := 0
	lookup := func(_ context.Context, service, proto, name string) (string, []*net.SRV, error) {
		calls++
		gotService, gotProto, gotName = service, proto, name
		return "srv.example.com.", []*net.SRV{
			{Target: "srv-b.example.com.", Port: 9090, Priority: 10, Weight: 1},
			{Target: "srv-a.example.com.", Port: 8080, Priority: 10, Weight: 5},
			{Target: "srv-c.example.com.", Port: 7070, Priority: 5, Weight: 1},
			{Target: ".", Port: 1, Priority: 1, Weight: 1}, // сервис не предоставляется
		}, nil
	}

	r := NewDNS(DNSOptions{LookupSRV: lookup, TTL: time.Minute})
	got, err := r.Resolve(context.Background(), "_http._tcp.example.com")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	if gotService != "http" || gotProto != "tcp" || gotName != "example.com" {
		t.Fatalf("lookup args: service=%q proto=%q name=%q", gotService, gotProto, gotName)
	}
	if calls != 1 {
		t.Fatalf("lookup calls: %d", calls)
	}

	want := []Instance{
		{Addr: "srv-c.example.com:7070", Weight: 1},
		{Addr: "srv-a.example.com:8080", Weight: 5},
		{Addr: "srv-b.example.com:9090", Weight: 1},
	}
	if len(got) != len(want) {
		t.Fatalf("instances: %+v", got)
	}
	for i := range want {
		if got[i].Addr != want[i].Addr || got[i].Weight != want[i].Weight {
			t.Fatalf("instance %d: got %+v want %+v", i, got[i], want[i])
		}
	}
}

func TestDNSNameForms(t *testing.T) {
	tests := []struct {
		name        string
		wantService string
		wantProto   string
		wantHost    string
	}{
		{"_http._tcp.example.com", "http", "tcp", "example.com"},
		{"_http._tcp.example.com.", "http", "tcp", "example.com"},
		{"_http.example.com", "http", "tcp", "example.com"},
		{"http.example.com", "http", "tcp", "example.com"},
		{"http._tcp.example.com", "http", "tcp", "example.com"},
		{"_GRPC._TCP.Example.COM", "grpc", "tcp", "example.com"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotService, gotProto, gotHost string
			lookup := func(_ context.Context, service, proto, name string) (string, []*net.SRV, error) {
				gotService, gotProto, gotHost = service, proto, name
				return "", []*net.SRV{{Target: "node.example.com.", Port: 80, Weight: 1}}, nil
			}
			r := NewDNS(DNSOptions{LookupSRV: lookup})
			if _, err := r.Resolve(context.Background(), tt.name); err != nil {
				t.Fatalf("resolve: %v", err)
			}
			if gotService != tt.wantService || gotProto != tt.wantProto || gotHost != tt.wantHost {
				t.Fatalf("lookup args: service=%q proto=%q name=%q", gotService, gotProto, gotHost)
			}
		})
	}
}

func TestDNSTTLCacheWithFakeClock(t *testing.T) {
	clock := newFakeClock()

	var mu sync.Mutex
	calls := 0
	records := []*net.SRV{{Target: "a.example.com.", Port: 8080, Weight: 2}}
	lookup := func(context.Context, string, string, string) (string, []*net.SRV, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		return "", records, nil
	}

	r := NewDNS(DNSOptions{LookupSRV: lookup, TTL: 30 * time.Second}).(*dnsResolver)
	r.now = clock.Now

	got, err := r.Resolve(context.Background(), "_http._tcp.example.com")
	if err != nil {
		t.Fatalf("first resolve: %v", err)
	}
	if len(got) != 1 || got[0].Addr != "a.example.com:8080" {
		t.Fatalf("first instances: %+v", got)
	}

	// Внутри TTL — попадание в кеш, без повторного lookup.
	clock.Advance(29 * time.Second)
	got, err = r.Resolve(context.Background(), "_http._tcp.example.com")
	if err != nil || len(got) != 1 || got[0].Addr != "a.example.com:8080" {
		t.Fatalf("cached resolve: %+v, %v", got, err)
	}
	if calls != 1 {
		t.Fatalf("lookup calls within TTL: %d", calls)
	}

	// После истечения TTL запись перечитывается.
	mu.Lock()
	records = []*net.SRV{{Target: "b.example.com.", Port: 9090, Weight: 3}}
	mu.Unlock()
	clock.Advance(2 * time.Second)

	got, err = r.Resolve(context.Background(), "_http._tcp.example.com")
	if err != nil {
		t.Fatalf("resolve after TTL: %v", err)
	}
	if len(got) != 1 || got[0].Addr != "b.example.com:9090" || got[0].Weight != 3 {
		t.Fatalf("refreshed instances: %+v", got)
	}
	if calls != 2 {
		t.Fatalf("lookup calls after TTL: %d", calls)
	}
}

func TestDNSDefaultTTL(t *testing.T) {
	r := NewDNS(DNSOptions{}).(*dnsResolver)
	if r.ttl != DefaultTTL {
		t.Fatalf("TTL: got %s want %s", r.ttl, DefaultTTL)
	}
	if r.lookupSRV == nil {
		t.Fatal("default LookupSRV must be set")
	}
}

func TestDNSLookupError(t *testing.T) {
	boom := errors.New("srv: nxdomain")
	calls := 0
	lookup := func(context.Context, string, string, string) (string, []*net.SRV, error) {
		calls++
		return "", nil, boom
	}

	r := NewDNS(DNSOptions{LookupSRV: lookup})
	for i := 0; i < 2; i++ {
		_, err := r.Resolve(context.Background(), "_http._tcp.example.com")
		if !errors.Is(err, boom) {
			t.Fatalf("want wrapped %v, got %v", boom, err)
		}
		if !strings.Contains(err.Error(), "_http._tcp.example.com") {
			t.Fatalf("error must name the query: %v", err)
		}
	}
	if calls != 2 {
		t.Fatalf("errors must not be cached, calls: %d", calls)
	}
}

func TestDNSNoRecords(t *testing.T) {
	lookup := func(context.Context, string, string, string) (string, []*net.SRV, error) {
		return "", nil, nil
	}
	r := NewDNS(DNSOptions{LookupSRV: lookup})
	_, err := r.Resolve(context.Background(), "_http._tcp.example.com")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestDNSInvalidName(t *testing.T) {
	calls := 0
	lookup := func(context.Context, string, string, string) (string, []*net.SRV, error) {
		calls++
		return "", nil, nil
	}
	r := NewDNS(DNSOptions{LookupSRV: lookup})

	for _, name := range []string{"", "http", "_http", "_http._tcp.", "http..example.com"} {
		_, err := r.Resolve(context.Background(), name)
		if !errors.Is(err, ErrInvalidService) {
			t.Fatalf("%q: want ErrInvalidService, got %v", name, err)
		}
	}
	if calls != 0 {
		t.Fatalf("invalid names must not hit DNS, calls: %d", calls)
	}
}

func TestDNSContextCanceled(t *testing.T) {
	calls := 0
	lookup := func(context.Context, string, string, string) (string, []*net.SRV, error) {
		calls++
		return "", nil, nil
	}
	r := NewDNS(DNSOptions{LookupSRV: lookup})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := r.Resolve(ctx, "_http._tcp.example.com"); !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if calls != 0 {
		t.Fatalf("canceled resolve must not hit DNS, calls: %d", calls)
	}
}

func TestDNSWatchUnsupported(t *testing.T) {
	r := NewDNS(DNSOptions{LookupSRV: func(context.Context, string, string, string) (string, []*net.SRV, error) {
		return "", nil, nil
	}})
	err := r.Watch(context.Background(), "_http._tcp.example.com", func([]Instance) {})
	if !errors.Is(err, ErrWatchUnsupported) {
		t.Fatalf("want ErrWatchUnsupported, got %v", err)
	}
}
