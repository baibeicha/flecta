package redis_test

import (
	"context"
	"errors"
	"net"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/cache"
	cacheredis "github.com/baibeicha/flecta/cache/redis"
	"github.com/baibeicha/flecta/config"
	"github.com/redis/go-redis/v9"
	"github.com/redis/go-redis/v9/logging"
)

var (
	_ cacheredis.Client = (*fakeClient)(nil)
	_ cache.Cache       = (*cacheredis.Cache)(nil)
)

// setCall — запомненные аргументы Set.
type setCall struct {
	key        string
	value      any
	expiration time.Duration
}

// evalCall — запомненные аргументы Eval.
type evalCall struct {
	script string
	keys   []string
	args   []any
}

// publishCall — запомненные аргументы Publish.
type publishCall struct {
	channel string
	message any
}

// fakeClient — Client без Redis: запоминает вызовы и отдаёт заранее заданные
// результаты через redis.New*Result.
type fakeClient struct {
	mu sync.Mutex

	gets  []string
	sets  []setCall
	dels  [][]string
	incrs []string
	evals []evalCall
	pubs  []publishCall
	subs  []string

	getVal  string
	getErr  error
	setErr  error
	delErr  error
	incrVal int64
	incrErr error
	evalVal any
	evalErr error
	evalFn  func(script string, keys []string, args ...any) (any, error)
	pubVal  int64
	pubErr  error
}

func (f *fakeClient) Get(_ context.Context, key string) *redis.StringCmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gets = append(f.gets, key)
	return redis.NewStringResult(f.getVal, f.getErr)
}

func (f *fakeClient) Set(_ context.Context, key string, value any, expiration time.Duration) *redis.StatusCmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sets = append(f.sets, setCall{key: key, value: value, expiration: expiration})
	return redis.NewStatusResult("OK", f.setErr)
}

func (f *fakeClient) Del(_ context.Context, keys ...string) *redis.IntCmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dels = append(f.dels, append([]string(nil), keys...))
	return redis.NewIntResult(int64(len(keys)), f.delErr)
}

func (f *fakeClient) Incr(_ context.Context, key string) *redis.IntCmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.incrs = append(f.incrs, key)
	return redis.NewIntResult(f.incrVal, f.incrErr)
}

func (f *fakeClient) Eval(_ context.Context, script string, keys []string, args ...any) *redis.Cmd {
	f.mu.Lock()
	f.evals = append(f.evals, evalCall{
		script: script,
		keys:   append([]string(nil), keys...),
		args:   append([]any(nil), args...),
	})
	val, err, hook := f.evalVal, f.evalErr, f.evalFn
	f.mu.Unlock()

	if hook != nil {
		val, err = hook(script, keys, args...)
	}
	return redis.NewCmdResult(val, err)
}

func (f *fakeClient) Publish(_ context.Context, channel string, message any) *redis.IntCmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pubs = append(f.pubs, publishCall{channel: channel, message: message})
	return redis.NewIntResult(f.pubVal, f.pubErr)
}

func (f *fakeClient) Subscribe(_ context.Context, channels ...string) *redis.PubSub {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.subs = append(f.subs, append([]string(nil), channels...)...)
	return nil
}

func (f *fakeClient) getKeys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.gets...)
}

func (f *fakeClient) setCalls() []setCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]setCall(nil), f.sets...)
}

func (f *fakeClient) delCalls() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]string(nil), f.dels...)
}

func (f *fakeClient) incrKeys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.incrs...)
}

func (f *fakeClient) evalCalls() []evalCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]evalCall(nil), f.evals...)
}

func (f *fakeClient) publishCalls() []publishCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]publishCall(nil), f.pubs...)
}

func (f *fakeClient) subscriptions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.subs...)
}

// ─── unit-тесты (без сети) ───────────────────────────────────────────────

func TestEnableIdempotent(t *testing.T) {
	// Повторные вызовы не должны паниковать или регистрировать секцию дважды.
	cacheredis.Enable()
	cacheredis.Enable()
	cacheredis.Enable()
}

func TestSectionDefaults(t *testing.T) {
	// Теги default применяет config.Loader: секция целиком может отсутствовать
	// в конфиге, но New/Connect получат заполненные поля.
	loader := config.New(config.Set("flecta.cache.redis.addr", "redis.internal:6380"))
	if err := loader.Register(config.Section{
		Path: "flecta.cache.redis",
		Type: reflect.TypeFor[cacheredis.Section](),
	}); err != nil {
		t.Fatalf("register section: %v", err)
	}
	if err := loader.Load(t.Context()); err != nil {
		t.Fatalf("load config: %v", err)
	}

	v, ok := loader.Value(reflect.TypeFor[cacheredis.Section]())
	if !ok {
		t.Fatal("section is not loaded")
	}
	cfg, ok := v.(*cacheredis.Section)
	if !ok {
		t.Fatalf("section value is %T, want *cacheredis.Section", v)
	}

	if cfg.Addr != "redis.internal:6380" {
		t.Errorf("addr = %q, want override", cfg.Addr)
	}
	if cfg.DB != 0 {
		t.Errorf("db = %d, want 0", cfg.DB)
	}
	if cfg.Prefix != "flecta:cache:" {
		t.Errorf("prefix = %q, want %q", cfg.Prefix, "flecta:cache:")
	}
	if cfg.TTL != 5*time.Minute {
		t.Errorf("ttl = %v, want 5m", cfg.TTL)
	}
	if cfg.Username != "" || !cfg.Password.IsZero() {
		t.Errorf("credentials must be empty: %q %v", cfg.Username, cfg.Password)
	}
}

func TestNewDefaults(t *testing.T) {
	if cacheredis.DefaultAddr != "localhost:6379" {
		t.Errorf("DefaultAddr = %q", cacheredis.DefaultAddr)
	}
	if cacheredis.DefaultPrefix != "flecta:cache:" {
		t.Errorf("DefaultPrefix = %q", cacheredis.DefaultPrefix)
	}
	if cacheredis.DefaultTTL != 5*time.Minute {
		t.Errorf("DefaultTTL = %v, want 5m", cacheredis.DefaultTTL)
	}
	if cacheredis.DefaultTTL != cache.DefaultTTL {
		t.Errorf("DefaultTTL = %v, cache.DefaultTTL = %v", cacheredis.DefaultTTL, cache.DefaultTTL)
	}

	f := &fakeClient{}
	c := cacheredis.New(f)
	ctx := t.Context()

	if _, _, err := c.Get(ctx, "users:1"); err != nil {
		t.Fatalf("get: %v", err)
	}
	if keys := f.getKeys(); len(keys) != 1 || keys[0] != "flecta:cache:users:1" {
		t.Fatalf("get keys = %v, want [flecta:cache:users:1]", keys)
	}

	if _, err := c.Version(ctx, "users"); err != nil {
		t.Fatalf("version: %v", err)
	}
	if keys := f.getKeys(); keys[len(keys)-1] != "flecta:cache:ver:users" {
		t.Fatalf("version key = %q, want flecta:cache:ver:users", keys[len(keys)-1])
	}

	if err := c.Bump(ctx, "users"); err != nil {
		t.Fatalf("bump: %v", err)
	}
	if keys := f.incrKeys(); len(keys) != 1 || keys[0] != "flecta:cache:ver:users" {
		t.Fatalf("incr keys = %v", keys)
	}

	if err := c.Set(ctx, "users:1", []byte("v"), 0); err != nil {
		t.Fatalf("set: %v", err)
	}
	if exp := f.setCalls()[0].expiration; exp != cacheredis.DefaultTTL {
		t.Fatalf("expiration = %v, want %v", exp, cacheredis.DefaultTTL)
	}
}

func TestOptions(t *testing.T) {
	f := &fakeClient{}
	c := cacheredis.New(f, cacheredis.WithPrefix("app:cache:"), cacheredis.WithTTL(time.Minute))
	ctx := t.Context()

	if _, _, err := c.Get(ctx, "k"); err != nil {
		t.Fatalf("get: %v", err)
	}
	if keys := f.getKeys(); len(keys) != 1 || keys[0] != "app:cache:k" {
		t.Fatalf("get keys = %v, want [app:cache:k]", keys)
	}

	if err := c.Set(ctx, "k", []byte("v"), 0); err != nil {
		t.Fatalf("set: %v", err)
	}
	if exp := f.setCalls()[0].expiration; exp != time.Minute {
		t.Fatalf("expiration = %v, want 1m", exp)
	}

	// Явный TTL важнее TTL по умолчанию.
	if err := c.Set(ctx, "k", []byte("v"), 90*time.Second); err != nil {
		t.Fatalf("set explicit ttl: %v", err)
	}
	calls := f.setCalls()
	if exp := calls[len(calls)-1].expiration; exp != 90*time.Second {
		t.Fatalf("expiration = %v, want 90s", exp)
	}

	if err := c.Bump(ctx, "users"); err != nil {
		t.Fatalf("bump: %v", err)
	}
	if keys := f.incrKeys(); len(keys) != 1 || keys[0] != "app:cache:ver:users" {
		t.Fatalf("incr keys = %v, want [app:cache:ver:users]", keys)
	}
}

func TestSetTTL(t *testing.T) {
	tests := []struct {
		name string
		opts []cacheredis.Option
		ttl  time.Duration
		want time.Duration
	}{
		{name: "zero uses default", ttl: 0, want: cacheredis.DefaultTTL},
		{name: "explicit ttl wins", ttl: 3 * time.Second, want: 3 * time.Second},
		{name: "negative uses default", ttl: -time.Second, want: cacheredis.DefaultTTL},
		{name: "option sets default", opts: []cacheredis.Option{cacheredis.WithTTL(2 * time.Minute)}, ttl: 0, want: 2 * time.Minute},
		{name: "zero default means no expiry", opts: []cacheredis.Option{cacheredis.WithTTL(0)}, ttl: 0, want: 0},
		{name: "negative default means no expiry", opts: []cacheredis.Option{cacheredis.WithTTL(-time.Minute)}, ttl: 0, want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeClient{}
			c := cacheredis.New(f, tt.opts...)
			if err := c.Set(t.Context(), "k", []byte("v"), tt.ttl); err != nil {
				t.Fatalf("set: %v", err)
			}
			if got := f.setCalls()[0].expiration; got != tt.want {
				t.Fatalf("expiration = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSetValueBytes(t *testing.T) {
	f := &fakeClient{}
	c := cacheredis.New(f)
	want := []byte(`{"id":1}`)
	if err := c.Set(t.Context(), "k", want, time.Second); err != nil {
		t.Fatalf("set: %v", err)
	}
	call := f.setCalls()[0]
	raw, ok := call.value.([]byte)
	if !ok {
		t.Fatalf("value is %T, want []byte", call.value)
	}
	if string(raw) != string(want) {
		t.Fatalf("value = %q, want %q", raw, want)
	}
}

func TestGetHit(t *testing.T) {
	f := &fakeClient{getVal: "payload"}
	c := cacheredis.New(f)

	got, ok, err := c.Get(t.Context(), "users:1")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if !ok {
		t.Fatal("hit must report ok")
	}
	if string(got) != "payload" {
		t.Fatalf("value = %q, want payload", got)
	}
}

func TestGetMiss(t *testing.T) {
	// redis.Nil — это промах, а не ошибка.
	f := &fakeClient{getErr: redis.Nil}
	c := cacheredis.New(f)

	got, ok, err := c.Get(t.Context(), "users:1")
	if err != nil {
		t.Fatalf("miss must not fail: %v", err)
	}
	if ok {
		t.Fatal("miss must report !ok")
	}
	if got != nil {
		t.Fatalf("value = %q, want nil", got)
	}
}

func TestGetError(t *testing.T) {
	boom := errors.New("boom")
	f := &fakeClient{getErr: boom}
	c := cacheredis.New(f)

	_, ok, err := c.Get(t.Context(), "users:1")
	if ok {
		t.Fatal("failed get must report !ok")
	}
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	if !strings.Contains(err.Error(), "flecta:cache:users:1") {
		t.Fatalf("err must name the redis key: %v", err)
	}
}

func TestSetError(t *testing.T) {
	boom := errors.New("boom")
	f := &fakeClient{setErr: boom}
	c := cacheredis.New(f)

	err := c.Set(t.Context(), "k", []byte("v"), time.Second)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
}

func TestDelete(t *testing.T) {
	f := &fakeClient{}
	c := cacheredis.New(f)

	if err := c.Delete(t.Context(), "users:1"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	dels := f.delCalls()
	if len(dels) != 1 || !slices.Equal(dels[0], []string{"flecta:cache:users:1"}) {
		t.Fatalf("del calls = %v", dels)
	}
}

func TestDeleteError(t *testing.T) {
	boom := errors.New("boom")
	f := &fakeClient{delErr: boom}
	c := cacheredis.New(f)

	if err := c.Delete(t.Context(), "k"); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
}

func TestVersion(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name    string
		val     string
		err     error
		want    uint64
		wantErr error
	}{
		{name: "parsed", val: "42", want: 42},
		{name: "empty means no version", val: "", want: 0},
		{name: "garbage means no version", val: "not-a-number", want: 0},
		{name: "missing means no version", err: redis.Nil, want: 0},
		{name: "client error is returned", err: boom, want: 0, wantErr: boom},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeClient{getVal: tt.val, getErr: tt.err}
			c := cacheredis.New(f)

			got, err := c.Version(t.Context(), "users")
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatalf("version: %v", err)
			}
			if got != tt.want {
				t.Fatalf("version = %d, want %d", got, tt.want)
			}
			if keys := f.getKeys(); len(keys) != 1 || keys[0] != "flecta:cache:ver:users" {
				t.Fatalf("get keys = %v, want [flecta:cache:ver:users]", keys)
			}
		})
	}
}

func TestBump(t *testing.T) {
	f := &fakeClient{}
	c := cacheredis.New(f)
	ctx := t.Context()

	if err := c.Bump(ctx, "users", "posts"); err != nil {
		t.Fatalf("bump: %v", err)
	}
	want := []string{"flecta:cache:ver:users", "flecta:cache:ver:posts"}
	if got := f.incrKeys(); !slices.Equal(got, want) {
		t.Fatalf("incr keys = %v, want %v", got, want)
	}

	// Без тегов — ни одного Incr.
	if err := c.Bump(ctx); err != nil {
		t.Fatalf("empty bump: %v", err)
	}
	if got := f.incrKeys(); len(got) != 2 {
		t.Fatalf("empty bump must not touch redis: %v", got)
	}
}

func TestBumpError(t *testing.T) {
	boom := errors.New("boom")
	f := &fakeClient{incrErr: boom}
	c := cacheredis.New(f)

	err := c.Bump(t.Context(), "users", "posts")
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	// Сбой одного тега не должен отменять остальные: попытка есть для обоих.
	if keys := f.incrKeys(); len(keys) != 2 {
		t.Fatalf("all tags must be attempted: %v", keys)
	}
}

// findEvent ищет событие по операции, ключу и результату.
func findEvent(events []cache.Event, op, key, result string) (cache.Event, bool) {
	for _, ev := range events {
		if ev.Op == op && ev.Key == key && ev.Result == result {
			return ev, true
		}
	}
	return cache.Event{}, false
}

func TestNotify(t *testing.T) {
	var mu sync.Mutex
	var events []cache.Event
	cache.RegisterObserver(cache.ObserverFunc(func(_ context.Context, ev cache.Event) {
		if !strings.HasPrefix(ev.Key, "obs:") {
			return
		}
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	}))

	ctx := t.Context()
	boom := errors.New("boom")

	if _, ok, err := cacheredis.New(&fakeClient{getVal: "v"}).Get(ctx, "obs:get-hit"); err != nil || !ok {
		t.Fatalf("get hit: %v %v", ok, err)
	}
	if _, ok, err := cacheredis.New(&fakeClient{getErr: redis.Nil}).Get(ctx, "obs:get-miss"); err != nil || ok {
		t.Fatalf("get miss: %v %v", ok, err)
	}
	if _, _, err := cacheredis.New(&fakeClient{getErr: boom}).Get(ctx, "obs:get-error"); err == nil {
		t.Fatal("get error must be returned")
	}
	if err := cacheredis.New(&fakeClient{}).Set(ctx, "obs:set-ok", []byte("v"), 0); err != nil {
		t.Fatalf("set: %v", err)
	}
	if err := cacheredis.New(&fakeClient{setErr: boom}).Set(ctx, "obs:set-error", []byte("v"), 0); err == nil {
		t.Fatal("set error must be returned")
	}
	if err := cacheredis.New(&fakeClient{}).Delete(ctx, "obs:delete-ok"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := cacheredis.New(&fakeClient{delErr: boom}).Delete(ctx, "obs:delete-error"); err == nil {
		t.Fatal("delete error must be returned")
	}
	if err := cacheredis.New(&fakeClient{}).Bump(ctx, "obs:bump-ok"); err != nil {
		t.Fatalf("bump: %v", err)
	}
	if err := cacheredis.New(&fakeClient{incrErr: boom}).Bump(ctx, "obs:bump-error"); err == nil {
		t.Fatal("bump error must be returned")
	}

	mu.Lock()
	got := append([]cache.Event(nil), events...)
	mu.Unlock()

	want := []struct{ op, key, result string }{
		{"get", "obs:get-hit", "hit"},
		{"get", "obs:get-miss", "miss"},
		{"get", "obs:get-error", "error"},
		{"set", "obs:set-ok", "ok"},
		{"set", "obs:set-error", "error"},
		{"delete", "obs:delete-ok", "ok"},
		{"delete", "obs:delete-error", "error"},
		{"bump", "obs:bump-ok", "ok"},
		{"bump", "obs:bump-error", "error"},
	}
	for _, w := range want {
		ev, ok := findEvent(got, w.op, w.key, w.result)
		if !ok {
			t.Errorf("event %s/%s/%s is missing", w.op, w.key, w.result)
			continue
		}
		if ev.Namespace != "obs" {
			t.Errorf("%s: namespace = %q, want obs", w.key, ev.Namespace)
		}
	}
}

func TestConnectNilConfig(t *testing.T) {
	_, err := cacheredis.Connect(t.Context(), nil)
	if err == nil {
		t.Fatal("nil config must fail")
	}
	if !strings.Contains(err.Error(), "nil config") {
		t.Fatalf("want nil config error, got %v", err)
	}
}

func TestConnectPingError(t *testing.T) {
	// go-redis повторяет dial и пишет об этом в stderr — для теста это шум.
	logging.Disable()
	t.Cleanup(logging.Enable)

	// Порт закрыт: Ping падает, клиент не возвращается.
	client, err := cacheredis.Connect(t.Context(), &cacheredis.Section{Addr: "127.0.0.1:1"})
	if err == nil {
		_ = client.Close()
		t.Fatal("unreachable Redis must fail")
	}
	if !strings.Contains(err.Error(), "ping 127.0.0.1:1") {
		t.Fatalf("want ping error, got %v", err)
	}
}

func TestConnectRequiresTLSOutsideLoopback(t *testing.T) {
	// Не loopback и без TLS: ошибка политики до сети, клиента нет.
	client, err := cacheredis.Connect(t.Context(), &cacheredis.Section{Addr: "redis.internal:6379"})
	if err == nil {
		_ = client.Close()
		t.Fatal("plaintext Redis outside loopback must fail")
	}
	if client != nil {
		t.Fatalf("Connect returned %v client, want nil on error", client)
	}
	if !strings.Contains(err.Error(), "not loopback") {
		t.Fatalf("want transport policy error, got %v", err)
	}
}

func TestConnectTLSApplied(t *testing.T) {
	// go-redis повторяет dial и пишет об этом в stderr — для теста это шум.
	logging.Disable()
	t.Cleanup(logging.Enable)

	// TLS-секция проходит проверку политики, а Ping до закрытого порта даёт
	// обычную ошибку соединения: TLSConfig действительно попал в клиент.
	_, err := cacheredis.Connect(t.Context(), &cacheredis.Section{
		Addr: "127.0.0.1:1",
		TLS:  &cacheredis.TLSSection{ServerName: "localhost", InsecureSkipVerify: true},
	})
	if err == nil || !strings.Contains(err.Error(), "ping 127.0.0.1:1") {
		t.Fatalf("want ping error with TLS client, got %v", err)
	}
}

func TestConnectAllowInsecure(t *testing.T) {
	// go-redis повторяет dial и пишет об этом в stderr — для теста это шум.
	logging.Disable()
	t.Cleanup(logging.Enable)

	// allow_insecure снимает требование loopback: Connect доходит до Ping.
	addr := nonLoopbackAddr(t)
	_, err := cacheredis.Connect(t.Context(), &cacheredis.Section{
		Addr: addr,
		TLS:  &cacheredis.TLSSection{AllowInsecure: true},
	})
	if err == nil || !strings.Contains(err.Error(), "ping "+addr) {
		t.Fatalf("want ping error for %s, got %v", addr, err)
	}
	if strings.Contains(err.Error(), "not loopback") {
		t.Fatalf("allow_insecure must skip the loopback policy, got %v", err)
	}
}

// nonLoopbackAddr возвращает адрес локального не-loopback интерфейса с
// заведомо закрытым портом 1. Если такого интерфейса нет, тест пропускается.
func nonLoopbackAddr(t *testing.T) string {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatalf("interface addrs: %v", err)
	}
	for _, a := range addrs {
		ipNet, ok := a.(*net.IPNet)
		if !ok || ipNet.IP.IsLoopback() || ipNet.IP.IsUnspecified() || ipNet.IP.To4() == nil {
			continue
		}
		return net.JoinHostPort(ipNet.IP.String(), "1")
	}
	t.Skip("no non-loopback interface address available")
	return ""
}

func TestEnableRegistersComponent(t *testing.T) {
	logging.Disable()
	t.Cleanup(logging.Enable)

	cacheredis.Enable()

	// Адрес заведомо закрыт: сборка должна упасть на Ping, а не на резолве
	// секции или конструктора, — так проверяется вся регистрация из Enable.
	app := flecta.New(flecta.Set("flecta.cache.redis.addr", "127.0.0.1:1"))
	err := app.Build(t.Context())
	if err == nil {
		t.Fatal("unreachable Redis must fail the build")
	}
	if !strings.Contains(err.Error(), "cache/redis: ping") {
		t.Fatalf("want cache/redis ping error, got %v", err)
	}
	t.Logf("expected failure: %v", err)
}

// ─── интеграционные тесты (FLECTA_TEST_REDIS_ADDR) ───────────────────────

// addrEnv — переменная окружения с адресом тестового Redis. Если она не
// задана, интеграционные тесты пропускаются (t.Skip) и сеть не трогается.
const addrEnv = "FLECTA_TEST_REDIS_ADDR"

// integrationCache подключается к Redis из окружения (иначе пропускает тест)
// и отдаёт драйвер с уникальным префиксом теста, живой клиент и сам префикс.
// Cleanup сносит все ключи префикса, чтобы не мусорить в общем Redis.
func integrationCache(tb testing.TB) (*cacheredis.Cache, *redis.Client, string) {
	tb.Helper()
	addr := os.Getenv(addrEnv)
	if addr == "" {
		tb.Skipf("%s is not set: skipping Redis integration test", addrEnv)
	}
	client, err := cacheredis.Connect(tb.Context(), &cacheredis.Section{Addr: addr})
	if err != nil {
		tb.Fatalf("connect %s: %v", addr, err)
	}
	tb.Cleanup(func() { _ = client.Close() })

	prefix := "flecta:it:" + tb.Name() + ":"
	tb.Cleanup(func() {
		ctx := context.Background()
		var keys []string
		iter := client.Scan(ctx, 0, prefix+"*", 100).Iterator()
		for iter.Next(ctx) {
			keys = append(keys, iter.Val())
		}
		if len(keys) > 0 {
			_ = client.Del(ctx, keys...).Err()
		}
	})
	return cacheredis.New(client, cacheredis.WithPrefix(prefix)), client, prefix
}

func TestIntegrationSetGetDelete(t *testing.T) {
	c, client, prefix := integrationCache(t)
	ctx := t.Context()

	want := []byte(`{"id":1}`)
	if err := c.Set(ctx, "k1", want, time.Minute); err != nil {
		t.Fatalf("set: %v", err)
	}
	// Ключ лежит в Redis ровно под именем prefix+key.
	raw, err := client.Get(ctx, prefix+"k1").Result()
	if err != nil {
		t.Fatalf("raw get %q: %v", prefix+"k1", err)
	}
	if raw != string(want) {
		t.Fatalf("raw value = %q, want %q", raw, want)
	}

	got, ok, err := c.Get(ctx, "k1")
	if err != nil || !ok {
		t.Fatalf("get: %v %v", ok, err)
	}
	if string(got) != string(want) {
		t.Fatalf("value = %q, want %q", got, want)
	}

	if err := c.Delete(ctx, "k1"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, ok, err := c.Get(ctx, "k1"); err != nil || ok {
		t.Fatalf("after delete: %v %v", ok, err)
	}
	// Удаление отсутствующего ключа — не ошибка.
	if err := c.Delete(ctx, "k1"); err != nil {
		t.Fatalf("second delete: %v", err)
	}
}

func TestIntegrationVersionBump(t *testing.T) {
	c, client, prefix := integrationCache(t)
	ctx := t.Context()

	if v, err := c.Version(ctx, "users"); err != nil || v != 0 {
		t.Fatalf("initial version = %d, %v", v, err)
	}
	if err := c.Bump(ctx, "users", "posts"); err != nil {
		t.Fatalf("bump: %v", err)
	}
	if v, err := c.Version(ctx, "users"); err != nil || v != 1 {
		t.Fatalf("users version = %d, %v", v, err)
	}
	if v, err := c.Version(ctx, "posts"); err != nil || v != 1 {
		t.Fatalf("posts version = %d, %v", v, err)
	}
	if err := c.Bump(ctx, "users"); err != nil {
		t.Fatalf("second bump: %v", err)
	}
	if v, err := c.Version(ctx, "users"); err != nil || v != 2 {
		t.Fatalf("users version = %d, %v", v, err)
	}
	// Теги независимы.
	if v, err := c.Version(ctx, "posts"); err != nil || v != 1 {
		t.Fatalf("posts version after users bump = %d, %v", v, err)
	}
	// Ключ версии живёт без TTL: иначе счётчик сбросился бы и старые записи
	// снова стали бы читаемыми.
	if d, err := client.TTL(ctx, prefix+"ver:users").Result(); err != nil || d != -1 {
		t.Fatalf("version key TTL = %v, %v; want -1 (no expiry)", d, err)
	}
}

func TestIntegrationTTL(t *testing.T) {
	c, _, _ := integrationCache(t)
	ctx := t.Context()

	if err := c.Set(ctx, "ttl", []byte("v"), 25*time.Millisecond); err != nil {
		t.Fatalf("set: %v", err)
	}
	if _, ok, err := c.Get(ctx, "ttl"); err != nil || !ok {
		t.Fatalf("get before ttl: %v %v", ok, err)
	}

	time.Sleep(50 * time.Millisecond)

	got, ok, err := c.Get(ctx, "ttl")
	if err != nil {
		t.Fatalf("get after ttl: %v", err)
	}
	if ok {
		t.Fatalf("value %q survived TTL", got)
	}
}
