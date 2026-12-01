package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/baibeicha/flecta/auth/jwt"
	"github.com/baibeicha/flecta/auth/password"
)

// Session — серверная сессия (stateful).
type Session struct {
	Subject string
	Roles   []string
	Scopes  []string
	// Created — момент начала цепочки сессий (логин). Передаётся по
	// наследству при ротации refresh и ограничивается Section.AbsoluteTTL.
	Created time.Time
	Expires time.Time
	// Refresh помечает refresh-сессию: её можно предъявить только на
	// /auth/refresh, но не как access-токен.
	Refresh bool
}

// Store хранит сессии по идентификатору.
type Store interface {
	Get(ctx context.Context, id string) (*Session, bool)
	Put(ctx context.Context, id string, s *Session) error
	Delete(ctx context.Context, id string) error
}

// Revoker — denylist отозванных идентификаторов токенов (jti).
// Revoke заносит jti в список до момента until (обычно exp токена);
// Revoked сообщает, отозван ли jti. Реализация должна быть потокобезопасной
// и пригодной к конкурентному использованию из разных горутин.
type Revoker interface {
	Revoke(ctx context.Context, jti string, until time.Time) error
	Revoked(ctx context.Context, jti string) (bool, error)
}

// MemoryRevoker — процессный in-memory denylist. Подходит для одного
// инстанса; в HA-конфигурации нужен общий Revoker (Redis и т.п.), иначе
// logout и ротация refresh не видны другим репликам.
type MemoryRevoker struct {
	mu sync.Mutex
	m  map[string]time.Time
}

// NewMemoryRevoker создаёт in-memory denylist.
func NewMemoryRevoker() Revoker { return &MemoryRevoker{m: make(map[string]time.Time)} }

// Revoke запоминает jti до until. Уже истёкшие записи не сохраняются.
func (r *MemoryRevoker) Revoke(_ context.Context, jti string, until time.Time) error {
	if jti == "" {
		return nil
	}
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if !until.After(now) {
		delete(r.m, jti)
		return nil
	}
	r.m[jti] = until
	if len(r.m) > 1024 {
		r.purge(now)
	}
	return nil
}

// Revoked проверяет, отозван ли jti на текущий момент.
func (r *MemoryRevoker) Revoked(_ context.Context, jti string) (bool, error) {
	if jti == "" {
		return false, nil
	}
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	until, ok := r.m[jti]
	if !ok {
		return false, nil
	}
	if !now.Before(until) {
		delete(r.m, jti)
		return false, nil
	}
	return true, nil
}

// purge удаляет истёкшие записи; вызывается под mu.
func (r *MemoryRevoker) purge(now time.Time) {
	for jti, until := range r.m {
		if !now.Before(until) {
			delete(r.m, jti)
		}
	}
}

// SubjectStore — хранилище, умеющее удалять все сессии субъекта
// (нужно для OIDC back-channel logout).
type SubjectStore interface {
	Store
	DeleteBySubject(ctx context.Context, subject string) error
}

// MemoryStore — in-memory store с ленивой очисткой истёкших сессий.
type MemoryStore struct {
	mu sync.RWMutex
	m  map[string]Session
}

// NewMemoryStore создаёт in-memory хранилище.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{m: make(map[string]Session)}
}

func (s *MemoryStore) Get(_ context.Context, id string) (*Session, bool) {
	s.mu.RLock()
	sess, ok := s.m[id]
	s.mu.RUnlock()
	if !ok {
		return nil, false
	}
	if !sess.Expires.IsZero() && time.Now().After(sess.Expires) {
		s.mu.Lock()
		delete(s.m, id)
		s.mu.Unlock()
		return nil, false
	}
	return &sess, true
}

func (s *MemoryStore) Put(_ context.Context, id string, sess *Session) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[id] = *sess
	return nil
}

func (s *MemoryStore) Delete(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, id)
	return nil
}

// DeleteBySubject удаляет все сессии субъекта.
func (s *MemoryStore) DeleteBySubject(_ context.Context, subject string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, sess := range s.m {
		if sess.Subject == subject {
			delete(s.m, id)
		}
	}
	return nil
}

// StoreFactory создаёт хранилище по секции конфига.
type StoreFactory func(cfg *Section) (Store, error)

var (
	storeMu        sync.RWMutex
	storeFactories = map[string]StoreFactory{
		"memory": func(*Section) (Store, error) { return NewMemoryStore(), nil },
	}
)

// RegisterStore регистрирует драйвер хранилища (например, "redis").
func RegisterStore(name string, f StoreFactory) {
	storeMu.Lock()
	defer storeMu.Unlock()
	storeFactories[strings.ToLower(name)] = f
}

// NewStore создаёт store по конфигу.
func NewStore(cfg *Section) (Store, error) {
	return newStoreWithOptions(cfg, nil)
}

func newStoreWithOptions(cfg *Section, opts *options) (Store, error) {
	if opts != nil && opts.store != nil {
		return opts.store, nil
	}
	kind := "memory"
	if cfg != nil && cfg.Store != nil && cfg.Store.Type != "" {
		kind = cfg.Store.Type
	}

	storeMu.RLock()
	factory, ok := storeFactories[strings.ToLower(kind)]
	storeMu.RUnlock()
	if !ok {
		return nil, errors.New("auth: unsupported store type " + kind + " (import a driver, e.g. auth/storeredis)")
	}
	return factory(cfg)
}

// newSessionID генерирует идентификатор сессии.
func newSessionID() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// NewSigner создаёт JWT-подписант из секции.
//
// Если задан Section.Keys, строится набор ключей (jwt.NewSignerKeys):
// первый ключ подписывает, остальные проверяют — это позволяет ротировать
// ключ без мгновенной инвалидации всех токенов (A-08/R-03). Иначе
// используется одиночный ключ из Secret/PrivateKey/....
func NewSigner(cfg *Section) (*jwt.Signer, error) {
	if cfg == nil {
		return nil, errors.New("auth: nil section")
	}
	alg := jwt.Algorithm(cfg.Algorithm)
	if alg == "" {
		alg = jwt.HS256
	}

	if len(cfg.Keys) > 0 {
		keys := make([]jwt.Key, 0, len(cfg.Keys))
		for i, kc := range cfg.Keys {
			key, err := keyFromConfig(alg, kc)
			if err != nil {
				return nil, fmt.Errorf("auth: flecta.auth.keys[%d]: %w", i, err)
			}
			keys = append(keys, key)
		}
		signer, err := jwt.NewSignerKeys(keys...)
		if err != nil {
			return nil, fmt.Errorf("auth: %w", err)
		}
		return signer, nil
	}

	key, err := keyFromConfig(alg, KeyConfig{
		KeyID:          cfg.KeyID,
		Secret:         cfg.Secret,
		PrivateKey:     cfg.PrivateKey,
		PublicKey:      cfg.PublicKey,
		PrivateKeyFile: cfg.PrivateKeyFile,
		PublicKeyFile:  cfg.PublicKeyFile,
	})
	if err != nil {
		return nil, err
	}
	return jwt.NewSigner(key)
}

// keyFromConfig собирает jwt.Key из KeyConfig; алгоритм секции используется,
// если у ключа он не задан.
func keyFromConfig(sectionAlg jwt.Algorithm, kc KeyConfig) (jwt.Key, error) {
	alg := sectionAlg
	if kc.Algorithm != "" {
		alg = jwt.Algorithm(kc.Algorithm)
	}
	key := jwt.Key{Algorithm: alg, KeyID: kc.KeyID}

	switch alg {
	case jwt.HS256, jwt.HS384, jwt.HS512:
		secret := kc.Secret.Reveal()
		if secret == "" {
			return jwt.Key{}, errors.New("auth: flecta.auth.secret is required for HS* algorithms")
		}
		// Дублируем проверку jwt.NewSigner, чтобы ошибка несла контекст
		// конкретного ключа набора (A-07).
		if len(secret) < jwt.MinHMACSecretBytes {
			return jwt.Key{}, fmt.Errorf("jwt: %s secret must be at least %d bytes, got %d (generate one with `openssl rand -base64 48`)",
				alg, jwt.MinHMACSecretBytes, len(secret))
		}
		key.Secret = []byte(secret)
	default:
		priv, err := readMaterial(kc.PrivateKey, kc.PrivateKeyFile)
		if err != nil {
			return jwt.Key{}, errors.New("auth: private key: " + err.Error())
		}
		pub, err := readMaterial(kc.PublicKey, kc.PublicKeyFile)
		if err != nil && (kc.PublicKey != "" || kc.PublicKeyFile != "") {
			return jwt.Key{}, errors.New("auth: public key: " + err.Error())
		}
		key.PrivatePEM = priv
		key.PublicPEM = pub
	}
	return key, nil
}

func readMaterial(inline, file string) ([]byte, error) {
	if inline != "" {
		return []byte(inline), nil
	}
	if file != "" {
		return os.ReadFile(file)
	}
	return nil, errors.New("not configured")
}

// NewEncoder создаёт энкодер паролей из секции.
func NewEncoder(cfg *Section) (password.Encoder, error) {
	return newEncoderWithOptions(cfg, nil)
}

func newEncoderWithOptions(cfg *Section, opts *options) (password.Encoder, error) {
	if opts != nil && opts.encoder != nil {
		return opts.encoder, nil
	}
	p := &PasswordSection{}
	if cfg != nil && cfg.Password != nil {
		p = cfg.Password
	}
	switch p.Encoder {
	case "", "bcrypt":
		return password.Bcrypt(p.Cost), nil
	case "pbkdf2":
		return password.PBKDF2(p.Iterations), nil
	case "argon2id":
		return password.Argon2ID(password.Argon2Params{
			Memory:  p.Memory,
			Time:    p.Time,
			Threads: p.Threads,
		}), nil
	}
	return nil, errors.New("auth: unsupported password encoder " + p.Encoder)
}
