package storeredis_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/baibeicha/flecta/auth"
	"github.com/baibeicha/flecta/auth/storeredis"
	"github.com/redis/go-redis/v9"
	"github.com/redis/go-redis/v9/logging"
)

// Store реализует auth.Store и auth.SubjectStore (индекс subject → сессии).
var (
	_ auth.Store        = (*storeredis.Store)(nil)
	_ auth.SubjectStore = (*storeredis.Store)(nil)
	_ storeredis.Client = (*fakeClient)(nil)
)

// setCall — запомненные аргументы Set.
type setCall struct {
	key        string
	value      []byte
	expiration time.Duration
}

// memberCall — запомненные аргументы SAdd/SRem.
type memberCall struct {
	key     string
	members []string
}

// expireCall — запомненные аргументы Expire.
type expireCall struct {
	key string
	ttl time.Duration
}

// fakeClient — Client без Redis: запоминает вызовы и отдаёт заданные результаты.
//
// delHook позволяет смоделировать сбой конкретного DEL (например, только
// удаления индекса). Вызывается под мьютексом фейка, поэтому сам хук не должен
// трогать fakeClient.
type fakeClient struct {
	mu sync.Mutex

	gets     []string
	sets     []setCall
	dels     [][]string
	sadds    []memberCall
	srems    []memberCall
	smembers []string
	expires  []expireCall
	ops      []string

	getVal      string
	getErr      error
	setErr      error
	delVal      int64
	delErr      error
	saddErr     error
	sremErr     error
	smembersVal []string
	smembersErr error
	expireErr   error
	delHook     func(keys []string) error
}

func (f *fakeClient) Get(_ context.Context, key string) *redis.StringCmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gets = append(f.gets, key)
	f.ops = append(f.ops, "get")
	return redis.NewStringResult(f.getVal, f.getErr)
}

func (f *fakeClient) Set(_ context.Context, key string, value any, expiration time.Duration) *redis.StatusCmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, _ := value.([]byte)
	f.sets = append(f.sets, setCall{key: key, value: raw, expiration: expiration})
	f.ops = append(f.ops, "set")
	return redis.NewStatusResult("OK", f.setErr)
}

func (f *fakeClient) Del(_ context.Context, keys ...string) *redis.IntCmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dels = append(f.dels, append([]string(nil), keys...))
	f.ops = append(f.ops, "del")
	if f.delHook != nil {
		if err := f.delHook(keys); err != nil {
			return redis.NewIntResult(0, err)
		}
	}
	return redis.NewIntResult(f.delVal, f.delErr)
}

func (f *fakeClient) SAdd(_ context.Context, key string, members ...any) *redis.IntCmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sadds = append(f.sadds, memberCall{key: key, members: stringsOf(members)})
	f.ops = append(f.ops, "sadd")
	return redis.NewIntResult(int64(len(members)), f.saddErr)
}

func (f *fakeClient) SRem(_ context.Context, key string, members ...any) *redis.IntCmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.srems = append(f.srems, memberCall{key: key, members: stringsOf(members)})
	f.ops = append(f.ops, "srem")
	return redis.NewIntResult(int64(len(members)), f.sremErr)
}

func (f *fakeClient) SMembers(_ context.Context, key string) *redis.StringSliceCmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.smembers = append(f.smembers, key)
	f.ops = append(f.ops, "smembers")
	return redis.NewStringSliceResult(f.smembersVal, f.smembersErr)
}

func (f *fakeClient) Expire(_ context.Context, key string, ttl time.Duration) *redis.BoolCmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.expires = append(f.expires, expireCall{key: key, ttl: ttl})
	f.ops = append(f.ops, "expire")
	return redis.NewBoolResult(true, f.expireErr)
}

// stringsOf приводит членов множества к строкам: тесты передают только id.
func stringsOf(members []any) []string {
	out := make([]string, 0, len(members))
	for _, member := range members {
		out = append(out, fmt.Sprint(member))
	}
	return out
}

// singleSet возвращает единственный записанный вызов Set.
func (f *fakeClient) singleSet(t *testing.T) setCall {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sets) != 1 {
		t.Fatalf("Set called %d times, want 1", len(f.sets))
	}
	return f.sets[0]
}

// lastGet возвращает ключ последнего вызова Get.
func (f *fakeClient) lastGet(t *testing.T) string {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.gets) == 0 {
		t.Fatal("Get was not called")
	}
	return f.gets[len(f.gets)-1]
}

// setCount возвращает число вызовов Set.
func (f *fakeClient) setCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sets)
}

// delCalls возвращает все вызовы Del.
func (f *fakeClient) delCalls(t *testing.T) [][]string {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]string(nil), f.dels...)
}

// sAddCalls возвращает все вызовы SAdd.
func (f *fakeClient) sAddCalls(t *testing.T) []memberCall {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]memberCall(nil), f.sadds...)
}

// sRemCalls возвращает все вызовы SRem.
func (f *fakeClient) sRemCalls(t *testing.T) []memberCall {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]memberCall(nil), f.srems...)
}

// sMembersKeys возвращает ключи всех вызовов SMembers.
func (f *fakeClient) sMembersKeys(t *testing.T) []string {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.smembers...)
}

// expireCalls возвращает все вызовы Expire.
func (f *fakeClient) expireCalls(t *testing.T) []expireCall {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]expireCall(nil), f.expires...)
}

// opsSnapshot возвращает последовательность операций над клиентом.
func (f *fakeClient) opsSnapshot(t *testing.T) []string {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.ops...)
}

// setGetResult задаёт результат следующих вызовов Get.
func (f *fakeClient) setGetResult(value string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.getVal, f.getErr = value, err
}

func TestPutStoresJSONUnderPrefixWithSessionTTL(t *testing.T) {
	f := &fakeClient{}
	s := storeredis.New(f)
	expires := time.Now().Add(30 * time.Minute).UTC().Truncate(time.Second)
	sess := &auth.Session{
		Subject: "user-1",
		Roles:   []string{"admin"},
		Scopes:  []string{"read", "write"},
		Expires: expires,
	}

	if err := s.Put(context.Background(), "sid-1", sess); err != nil {
		t.Fatalf("Put: %v", err)
	}

	call := f.singleSet(t)
	if want := "flecta:session:sid-1"; call.key != want {
		t.Errorf("key = %q, want %q", call.key, want)
	}
	// TTL — остаток до sess.Expires (между моментом расчёта и проверкой).
	if call.expiration <= 29*time.Minute || call.expiration > 30*time.Minute {
		t.Errorf("expiration = %v, want in (29m, 30m]", call.expiration)
	}

	var got struct {
		Subject string    `json:"Subject"`
		Roles   []string  `json:"Roles"`
		Scopes  []string  `json:"Scopes"`
		Expires time.Time `json:"Expires"`
	}
	if err := json.Unmarshal(call.value, &got); err != nil {
		t.Fatalf("stored value is not JSON: %v (value=%q)", err, call.value)
	}
	if got.Subject != "user-1" {
		t.Errorf("Subject = %q, want %q", got.Subject, "user-1")
	}
	if !slices.Equal(got.Roles, []string{"admin"}) {
		t.Errorf("Roles = %v, want [admin]", got.Roles)
	}
	if !slices.Equal(got.Scopes, []string{"read", "write"}) {
		t.Errorf("Scopes = %v, want [read write]", got.Scopes)
	}
	if !got.Expires.Equal(expires) {
		t.Errorf("Expires = %v, want %v", got.Expires, expires)
	}
}

func TestPutTTL(t *testing.T) {
	future := time.Now().Add(30 * time.Minute)
	past := time.Now().Add(-time.Hour)

	tests := []struct {
		name    string
		expires time.Time
		opts    []storeredis.Option
		minTTL  time.Duration
		maxTTL  time.Duration
	}{
		{
			name:   "no expiry uses default ttl",
			minTTL: storeredis.DefaultTTL,
			maxTTL: storeredis.DefaultTTL,
		},
		{
			name:    "past expiry uses default ttl",
			expires: past,
			minTTL:  storeredis.DefaultTTL,
			maxTTL:  storeredis.DefaultTTL,
		},
		{
			name:   "custom store ttl",
			opts:   []storeredis.Option{storeredis.WithTTL(5 * time.Minute)},
			minTTL: 5 * time.Minute,
			maxTTL: 5 * time.Minute,
		},
		{
			name:   "zero ttl disables expiry",
			opts:   []storeredis.Option{storeredis.WithTTL(0)},
			minTTL: 0,
			maxTTL: 0,
		},
		{
			name:   "negative ttl disables expiry",
			opts:   []storeredis.Option{storeredis.WithTTL(-time.Minute)},
			minTTL: 0,
			maxTTL: 0,
		},
		{
			name:    "future expiry wins over zero ttl",
			expires: future,
			opts:    []storeredis.Option{storeredis.WithTTL(0)},
			minTTL:  29 * time.Minute,
			maxTTL:  30 * time.Minute,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeClient{}
			s := storeredis.New(f, tt.opts...)
			if err := s.Put(context.Background(), "sid", &auth.Session{Subject: "u", Expires: tt.expires}); err != nil {
				t.Fatalf("Put: %v", err)
			}
			ttl := f.singleSet(t).expiration
			if ttl < tt.minTTL || ttl > tt.maxTTL {
				t.Fatalf("expiration = %v, want in [%v, %v]", ttl, tt.minTTL, tt.maxTTL)
			}
		})
	}
}

// TestPutAddsSessionToSubjectIndex проверяет ключ индекса, члена множества,
// порядок операций и то, что индекс получает TTL сессии.
func TestPutAddsSessionToSubjectIndex(t *testing.T) {
	f := &fakeClient{}
	s := storeredis.New(f)
	sess := &auth.Session{Subject: "user-1", Expires: time.Now().Add(30 * time.Minute)}

	if err := s.Put(context.Background(), "sid-1", sess); err != nil {
		t.Fatalf("Put: %v", err)
	}

	sadds := f.sAddCalls(t)
	if len(sadds) != 1 {
		t.Fatalf("SAdd called %d times, want 1", len(sadds))
	}
	if want := "flecta:session:sub:user-1"; sadds[0].key != want {
		t.Errorf("SAdd key = %q, want %q", sadds[0].key, want)
	}
	if want := []string{"sid-1"}; !slices.Equal(sadds[0].members, want) {
		t.Errorf("SAdd members = %v, want %v", sadds[0].members, want)
	}

	expires := f.expireCalls(t)
	if len(expires) != 1 {
		t.Fatalf("Expire called %d times, want 1", len(expires))
	}
	if want := "flecta:session:sub:user-1"; expires[0].key != want {
		t.Errorf("Expire key = %q, want %q", expires[0].key, want)
	}

	// TTL индекса не отличается от TTL сессии: иначе множество переживёт
	// сессии (утечка) или исчезнет раньше (потеря индекса).
	sessTTL := f.singleSet(t).expiration
	if idxTTL := expires[0].ttl; idxTTL != sessTTL {
		t.Errorf("index TTL = %v, session TTL = %v, want equal", idxTTL, sessTTL)
	}
	if sessTTL <= 29*time.Minute || sessTTL > 30*time.Minute {
		t.Errorf("session TTL = %v, want in (29m, 30m]", sessTTL)
	}

	// Сначала сессия, затем индекс: если SET не прошёл, SAdd не нужен.
	if ops := f.opsSnapshot(t); !slices.Equal(ops, []string{"set", "sadd", "expire"}) {
		t.Errorf("ops = %v, want [set sadd expire]", ops)
	}
}

// TestPutIndexWithoutExpiry: сессия без TTL — индекс тоже без Expire.
func TestPutIndexWithoutExpiry(t *testing.T) {
	f := &fakeClient{}
	s := storeredis.New(f, storeredis.WithTTL(0))

	if err := s.Put(context.Background(), "sid", &auth.Session{Subject: "user-1"}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if got := len(f.sAddCalls(t)); got != 1 {
		t.Errorf("SAdd called %d times, want 1", got)
	}
	if got := len(f.expireCalls(t)); got != 0 {
		t.Errorf("Expire called %d times for a session without TTL, want 0", got)
	}
	if ttl := f.singleSet(t).expiration; ttl != 0 {
		t.Errorf("Set expiration = %v, want 0", ttl)
	}
}

// TestPutIndexErrors: сбой SAdd/Expire не теряет сессию, но возвращается
// с ErrIndex и исходной ошибкой клиента.
func TestPutIndexErrors(t *testing.T) {
	t.Run("sadd error", func(t *testing.T) {
		boom := errors.New("sadd failed")
		f := &fakeClient{saddErr: boom}

		err := storeredis.New(f).Put(context.Background(), "sid-1", &auth.Session{Subject: "user-1"})
		if !errors.Is(err, boom) {
			t.Fatalf("Put error = %v, want wrapped %v", err, boom)
		}
		if !errors.Is(err, storeredis.ErrIndex) {
			t.Errorf("Put error = %v, want wrapped %v", err, storeredis.ErrIndex)
		}
		if !strings.Contains(err.Error(), "sid-1") {
			t.Errorf("Put error %q does not mention the session id", err)
		}
		// Сессия осталась записанной: откат не выполняется.
		if got := f.setCount(); got != 1 {
			t.Errorf("Set called %d times, want 1 (session must survive index failure)", got)
		}
		// После сбоя SAdd Expire не нужен.
		if got := len(f.expireCalls(t)); got != 0 {
			t.Errorf("Expire called %d times after a failed SAdd, want 0", got)
		}
	})

	t.Run("expire error", func(t *testing.T) {
		boom := errors.New("expire failed")
		f := &fakeClient{expireErr: boom}

		err := storeredis.New(f).Put(context.Background(), "sid-1", &auth.Session{Subject: "user-1"})
		if !errors.Is(err, boom) {
			t.Fatalf("Put error = %v, want wrapped %v", err, boom)
		}
		if !errors.Is(err, storeredis.ErrIndex) {
			t.Errorf("Put error = %v, want wrapped %v", err, storeredis.ErrIndex)
		}
		if got := f.setCount(); got != 1 {
			t.Errorf("Set called %d times, want 1 (session must survive index failure)", got)
		}
		if got := len(f.sAddCalls(t)); got != 1 {
			t.Errorf("SAdd called %d times, want 1", got)
		}
	})
}

// TestIndexUsesCustomPrefix: индекс живёт под тем же префиксом, что и сессии.
func TestIndexUsesCustomPrefix(t *testing.T) {
	f := &fakeClient{delVal: 1}
	s := storeredis.New(f, storeredis.WithPrefix("app:sess:"))

	if err := s.Put(context.Background(), "sid-1", &auth.Session{Subject: "user-1"}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if want := "app:sess:sub:user-1"; f.sAddCalls(t)[0].key != want {
		t.Errorf("SAdd key = %q, want %q", f.sAddCalls(t)[0].key, want)
	}

	f.setGetResult(`{"Subject":"user-1"}`, nil)
	if err := s.Delete(context.Background(), "sid-1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if want := "app:sess:sub:user-1"; f.sRemCalls(t)[0].key != want {
		t.Errorf("SRem key = %q, want %q", f.sRemCalls(t)[0].key, want)
	}
}

func TestGet(t *testing.T) {
	const payload = `{"Subject":"user-1","Roles":["admin"],"Scopes":["read"],"Expires":"2030-01-02T03:04:05Z"}`
	f := &fakeClient{getVal: payload}
	s := storeredis.New(f)

	sess, ok := s.Get(context.Background(), "sid-1")
	if !ok || sess == nil {
		t.Fatalf("Get = (%v, %v), want session, true", sess, ok)
	}
	if want := "flecta:session:sid-1"; f.lastGet(t) != want {
		t.Errorf("key = %q, want %q", f.lastGet(t), want)
	}
	if sess.Subject != "user-1" {
		t.Errorf("Subject = %q, want %q", sess.Subject, "user-1")
	}
	if !slices.Equal(sess.Roles, []string{"admin"}) {
		t.Errorf("Roles = %v, want [admin]", sess.Roles)
	}
	if !slices.Equal(sess.Scopes, []string{"read"}) {
		t.Errorf("Scopes = %v, want [read]", sess.Scopes)
	}
	if want := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC); !sess.Expires.Equal(want) {
		t.Errorf("Expires = %v, want %v", sess.Expires, want)
	}

	// Get отдаёт копию: каждая выдача — новый указатель.
	first, _ := s.Get(context.Background(), "sid-1")
	second, _ := s.Get(context.Background(), "sid-1")
	if first == second {
		t.Error("Get returned the same pointer twice, want a copy per call")
	}
}

func TestGetMiss(t *testing.T) {
	tests := []struct {
		name  string
		value string
		err   error
	}{
		{name: "missing key", err: redis.Nil},
		{name: "client error", err: errors.New("connection reset by peer")},
		{name: "malformed json", value: `{"Subject":`},
		{name: "empty value"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeClient{getVal: tt.value, getErr: tt.err}
			sess, ok := storeredis.New(f).Get(context.Background(), "sid")
			if ok || sess != nil {
				t.Fatalf("Get = (%v, %v), want (nil, false)", sess, ok)
			}
		})
	}
}

func TestDelete(t *testing.T) {
	f := &fakeClient{delVal: 1}
	s := storeredis.New(f)

	if err := s.Delete(context.Background(), "sid-1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	dels := f.delCalls(t)
	if len(dels) != 1 {
		t.Fatalf("Del called %d times, want 1", len(dels))
	}
	if want := []string{"flecta:session:sid-1"}; !slices.Equal(dels[0], want) {
		t.Errorf("Del keys = %v, want %v", dels[0], want)
	}
	// Сессии нет (пустое значение) — субъект неизвестен, SRem не нужен.
	if got := len(f.sRemCalls(t)); got != 0 {
		t.Errorf("SRem called %d times for a missing session, want 0", got)
	}
}

// TestDeleteRemovesIndexMember: GET → SRem → DEL, id уходит из индекса субъекта.
func TestDeleteRemovesIndexMember(t *testing.T) {
	f := &fakeClient{getVal: `{"Subject":"user-1","Roles":["admin"]}`, delVal: 1}
	s := storeredis.New(f)

	if err := s.Delete(context.Background(), "sid-1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	srems := f.sRemCalls(t)
	if len(srems) != 1 {
		t.Fatalf("SRem called %d times, want 1", len(srems))
	}
	if want := "flecta:session:sub:user-1"; srems[0].key != want {
		t.Errorf("SRem key = %q, want %q", srems[0].key, want)
	}
	if want := []string{"sid-1"}; !slices.Equal(srems[0].members, want) {
		t.Errorf("SRem members = %v, want %v", srems[0].members, want)
	}

	dels := f.delCalls(t)
	if len(dels) != 1 {
		t.Fatalf("Del called %d times, want 1", len(dels))
	}
	if want := []string{"flecta:session:sid-1"}; !slices.Equal(dels[0], want) {
		t.Errorf("Del keys = %v, want %v", dels[0], want)
	}

	if ops := f.opsSnapshot(t); !slices.Equal(ops, []string{"get", "srem", "del"}) {
		t.Errorf("ops = %v, want [get srem del]", ops)
	}
}

// TestDeleteMissingSessionSkipsIndexCleanup: промах GET — только DEL.
func TestDeleteMissingSessionSkipsIndexCleanup(t *testing.T) {
	f := &fakeClient{getErr: redis.Nil}
	s := storeredis.New(f)

	if err := s.Delete(context.Background(), "sid-1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if got := len(f.sRemCalls(t)); got != 0 {
		t.Errorf("SRem called %d times for a missing session, want 0", got)
	}
	if got := len(f.delCalls(t)); got != 1 {
		t.Errorf("Del called %d times, want 1", got)
	}
}

// TestDeleteRepeated: второй Delete идёт по промаху и остаётся успешным.
func TestDeleteRepeated(t *testing.T) {
	f := &fakeClient{getVal: `{"Subject":"user-1"}`, delVal: 1}
	s := storeredis.New(f)

	if err := s.Delete(context.Background(), "sid-1"); err != nil {
		t.Fatalf("first Delete: %v", err)
	}
	f.setGetResult("", redis.Nil) // сессия удалена
	if err := s.Delete(context.Background(), "sid-1"); err != nil {
		t.Fatalf("second Delete: %v", err)
	}

	if got := len(f.sRemCalls(t)); got != 1 {
		t.Errorf("SRem called %d times, want 1", got)
	}
	if got := len(f.delCalls(t)); got != 2 {
		t.Errorf("Del called %d times, want 2", got)
	}
}

// TestDeleteIndexErrorStillDeletesSession: чистка индекса не блокирует удаление.
func TestDeleteIndexErrorStillDeletesSession(t *testing.T) {
	boom := errors.New("srem failed")
	f := &fakeClient{getVal: `{"Subject":"user-1"}`, sremErr: boom, delVal: 1}

	err := storeredis.New(f).Delete(context.Background(), "sid-1")
	if !errors.Is(err, boom) {
		t.Fatalf("Delete error = %v, want wrapped %v", err, boom)
	}
	if !errors.Is(err, storeredis.ErrIndex) {
		t.Errorf("Delete error = %v, want wrapped %v", err, storeredis.ErrIndex)
	}
	if got := len(f.delCalls(t)); got != 1 {
		t.Errorf("Del called %d times, want 1 (session must be deleted anyway)", got)
	}
}

// TestDeleteGetError: ошибка чтения не маскируется — субъект неизвестен,
// удалять запись вслепую нельзя, иначе индекс осиротеет.
func TestDeleteGetError(t *testing.T) {
	boom := errors.New("connection reset by peer")
	f := &fakeClient{getErr: boom}

	err := storeredis.New(f).Delete(context.Background(), "sid-1")
	if !errors.Is(err, boom) {
		t.Fatalf("Delete error = %v, want wrapped %v", err, boom)
	}
	if got := len(f.delCalls(t)); got != 0 {
		t.Errorf("Del called %d times after a failed GET, want 0", got)
	}
}

func TestDeleteError(t *testing.T) {
	boom := errors.New("boom")
	f := &fakeClient{delErr: boom}

	err := storeredis.New(f).Delete(context.Background(), "sid-1")
	if !errors.Is(err, boom) {
		t.Fatalf("Delete error = %v, want wrapped %v", err, boom)
	}
	if !strings.Contains(err.Error(), "sid-1") {
		t.Errorf("Delete error %q does not mention the session id", err)
	}
}

// TestDeleteBySubject: все сессии субъекта одним DEL, затем DEL индекса.
func TestDeleteBySubject(t *testing.T) {
	f := &fakeClient{smembersVal: []string{"sid-1", "sid-2"}, delVal: 2}
	s := storeredis.New(f)

	if err := s.DeleteBySubject(context.Background(), "user-1"); err != nil {
		t.Fatalf("DeleteBySubject: %v", err)
	}

	if got, want := f.sMembersKeys(t), []string{"flecta:session:sub:user-1"}; !slices.Equal(got, want) {
		t.Errorf("SMembers keys = %v, want %v", got, want)
	}

	dels := f.delCalls(t)
	if len(dels) != 2 {
		t.Fatalf("Del called %d times, want 2 (sessions + index)", len(dels))
	}
	if want := []string{"flecta:session:sid-1", "flecta:session:sid-2"}; !slices.Equal(dels[0], want) {
		t.Errorf("Del session keys = %v, want %v (one batch)", dels[0], want)
	}
	if want := []string{"flecta:session:sub:user-1"}; !slices.Equal(dels[1], want) {
		t.Errorf("Del index keys = %v, want %v", dels[1], want)
	}

	if ops := f.opsSnapshot(t); !slices.Equal(ops, []string{"smembers", "del", "del"}) {
		t.Errorf("ops = %v, want [smembers del del]", ops)
	}
}

// TestDeleteBySubjectNoSessions: пустой/неизвестный индекс — no-op без DEL.
func TestDeleteBySubjectNoSessions(t *testing.T) {
	tests := []struct {
		name    string
		subject string
		f       *fakeClient
	}{
		{name: "empty index", subject: "user-1", f: &fakeClient{}},
		{name: "unknown subject", subject: "nobody", f: &fakeClient{smembersVal: []string{}}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := storeredis.New(tt.f).DeleteBySubject(context.Background(), tt.subject); err != nil {
				t.Fatalf("DeleteBySubject: %v", err)
			}
			if got := len(tt.f.delCalls(t)); got != 0 {
				t.Errorf("Del called %d times for a no-op, want 0", got)
			}
			if got := len(tt.f.sMembersKeys(t)); got != 1 {
				t.Errorf("SMembers called %d times, want 1", got)
			}
		})
	}
}

func TestDeleteBySubjectErrors(t *testing.T) {
	boom := errors.New("boom")

	t.Run("smembers error", func(t *testing.T) {
		f := &fakeClient{smembersErr: boom}
		err := storeredis.New(f).DeleteBySubject(context.Background(), "user-1")
		if !errors.Is(err, boom) {
			t.Fatalf("DeleteBySubject error = %v, want wrapped %v", err, boom)
		}
		if got := len(f.delCalls(t)); got != 0 {
			t.Errorf("Del called %d times after a failed SMembers, want 0", got)
		}
	})

	t.Run("del sessions error keeps index", func(t *testing.T) {
		f := &fakeClient{smembersVal: []string{"sid-1"}, delErr: boom}
		err := storeredis.New(f).DeleteBySubject(context.Background(), "user-1")
		if !errors.Is(err, boom) {
			t.Fatalf("DeleteBySubject error = %v, want wrapped %v", err, boom)
		}
		// Индекс сохраняется: повторный вызов должен снова найти сессии.
		dels := f.delCalls(t)
		if len(dels) != 1 {
			t.Fatalf("Del called %d times, want 1 (index must be kept for retry)", len(dels))
		}
		if want := []string{"flecta:session:sid-1"}; !slices.Equal(dels[0], want) {
			t.Errorf("Del keys = %v, want %v", dels[0], want)
		}
	})

	t.Run("del index error", func(t *testing.T) {
		index := "flecta:session:sub:user-1"
		f := &fakeClient{smembersVal: []string{"sid-1"}, delVal: 1}
		f.delHook = func(keys []string) error {
			if len(keys) == 1 && keys[0] == index {
				return boom
			}
			return nil
		}

		err := storeredis.New(f).DeleteBySubject(context.Background(), "user-1")
		if !errors.Is(err, boom) {
			t.Fatalf("DeleteBySubject error = %v, want wrapped %v", err, boom)
		}
		if !errors.Is(err, storeredis.ErrIndex) {
			t.Errorf("DeleteBySubject error = %v, want wrapped %v", err, storeredis.ErrIndex)
		}
		if got := len(f.delCalls(t)); got != 2 {
			t.Errorf("Del called %d times, want 2", got)
		}
	})
}

func TestPutError(t *testing.T) {
	boom := errors.New("connection reset by peer")
	f := &fakeClient{setErr: boom}

	err := storeredis.New(f).Put(context.Background(), "sid-1", &auth.Session{Subject: "u"})
	if !errors.Is(err, boom) {
		t.Fatalf("Put error = %v, want wrapped %v", err, boom)
	}
	// SET не прошёл — индекс не трогаем.
	if got := len(f.sAddCalls(t)); got != 0 {
		t.Errorf("SAdd called %d times after a failed Set, want 0", got)
	}
}

func TestPutNilSession(t *testing.T) {
	f := &fakeClient{}
	if err := storeredis.New(f).Put(context.Background(), "sid", nil); err == nil {
		t.Fatal("Put(nil) = nil error, want error")
	}
	if f.setCount() != 0 {
		t.Fatal("Put(nil) wrote to Redis, want no write")
	}
}

func TestDefaults(t *testing.T) {
	if storeredis.DefaultPrefix != "flecta:session:" {
		t.Errorf("DefaultPrefix = %q, want %q", storeredis.DefaultPrefix, "flecta:session:")
	}
	if storeredis.DefaultTTL != 24*time.Hour {
		t.Errorf("DefaultTTL = %v, want 24h", storeredis.DefaultTTL)
	}

	f := &fakeClient{}
	if err := storeredis.New(f).Put(context.Background(), "sid", &auth.Session{Subject: "u"}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	call := f.singleSet(t)
	if call.key != "flecta:session:sid" {
		t.Errorf("key = %q, want %q", call.key, "flecta:session:sid")
	}
	if call.expiration != storeredis.DefaultTTL {
		t.Errorf("expiration = %v, want %v", call.expiration, storeredis.DefaultTTL)
	}
	if idx := f.expireCalls(t); len(idx) != 1 || idx[0].ttl != storeredis.DefaultTTL {
		t.Errorf("index Expire = %v, want one call with %v", idx, storeredis.DefaultTTL)
	}
}

func TestOptionsOverride(t *testing.T) {
	f := &fakeClient{}
	s := storeredis.New(f, storeredis.WithPrefix("app:sess:"), storeredis.WithTTL(time.Minute))

	if err := s.Put(context.Background(), "sid", &auth.Session{Subject: "u"}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	call := f.singleSet(t)
	if call.key != "app:sess:sid" {
		t.Errorf("key = %q, want %q", call.key, "app:sess:sid")
	}
	if call.expiration != time.Minute {
		t.Errorf("expiration = %v, want 1m", call.expiration)
	}

	f.setGetResult(`{"Subject":"u"}`, nil)
	if _, ok := s.Get(context.Background(), "sid"); !ok {
		t.Fatal("Get after override = miss, want hit")
	}
	if apply := f.lastGet(t); apply != "app:sess:sid" {
		t.Errorf("Get key = %q, want %q", apply, "app:sess:sid")
	}
}

// TestFactoryPingError проверяет регистрацию драйвера "redis" и то, что
// недоступный сервер даёт ошибку с контекстом, а не панику.
func TestFactoryPingError(t *testing.T) {
	// go-redis повторяет dial и пишет об этом в stderr — для теста это шум.
	logging.Disable()
	t.Cleanup(logging.Enable)

	cfg := &auth.Section{
		Store: &auth.StoreSection{
			Type:  "redis",
			Redis: &auth.RedisSection{Addr: "127.0.0.1:1"},
		},
	}

	start := time.Now()
	store, err := auth.NewStore(cfg)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatalf("NewStore = %T, nil error, want ping error", store)
	}
	if !strings.Contains(err.Error(), "auth/storeredis") {
		t.Errorf("error %q lacks package context", err)
	}
	if !strings.Contains(err.Error(), "127.0.0.1:1") {
		t.Errorf("error %q lacks the redis address", err)
	}
	if strings.Contains(err.Error(), "unsupported store type") {
		t.Fatalf("driver %q is not registered: %v", "redis", err)
	}
	if elapsed > 5*time.Second {
		t.Errorf("ping took %v, want fast failure", elapsed)
	}
}
