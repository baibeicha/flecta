// Package apikey — API-ключи для flecta/web.
//
// Ключ имеет формат flk_<id>_<secret>: id — случайный hex-идентификатор,
// secret — 32 случайных байта в base64url без padding. Хранится только
// SHA-256(secret) в hex-виде; сам секрет возвращается вызывающему один раз
// в Issue и больше нигде не сохраняется. Сравнение хэша — constant-time.
//
// Middleware пакета заполняет scoped-авторизацию flecta/auth
// (см. auth.Set), поэтому ключ работает совместно с auth-правилами и
// гейтами web (HasRole/HasScope). Пакет предполагает, что приложение
// подключило auth (auth.Enable): без scoped-компонента авторизации
// корректный ключ получит 500. Пустой заголовок означает «ключа нет»:
// запрос передаётся дальше, и решение принимает auth. Невалидный ключ
// отклоняется 401 invalid api key; причина (не найден, отозван, истёк,
// неверный секрет) не раскрывается.
//
// Enable регистрирует секцию flecta.apikey и *Authenticator. Благодаря
// web.MiddlewareProvider сервер сам вставляет middleware в глобальную
// цепочку с приоритетом 6 — до auth, чтобы principal был доступен правилам
// auth и последующим middleware.
package apikey

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/auth"
	"github.com/baibeicha/flecta/config"
	"github.com/baibeicha/flecta/web"
)

const (
	// keyPrefix — префикс всех API-ключей.
	keyPrefix = "flk_"

	// defaultHeader — заголовок с ключом по умолчанию.
	defaultHeader = "X-API-Key"

	// idBytes — энтропия идентификатора ключа (128 бит).
	idBytes = 16

	// secretBytes — длина секрета в байтах до кодирования.
	secretBytes = 32

	// maxKeyLen ограничивает значение заголовка, чтобы разбор не мог
	// заставить хэшировать произвольно большой объём данных.
	maxKeyLen = 512
)

// ErrNotFound возвращается Store, если ключ с таким id не найден.
var ErrNotFound = errors.New("apikey: key not found")

// ErrExists возвращается Store при попытке создать ключ с существующим id.
var ErrExists = errors.New("apikey: key already exists")

// Key — сохранённый API-ключ. Секрет в Key не хранится: только Hash.
type Key struct {
	ID       string
	TenantID string
	Prefix   string
	Name     string
	Hash     string // sha256(secret), hex
	Roles    []string
	// Scopes — права ключа (scope:x в principal).
	Scopes []string
	// ExpiresAt — срок действия; zero означает «бессрочный».
	ExpiresAt  time.Time
	CreatedAt  time.Time
	LastUsedAt time.Time
	Revoked    bool
	Metadata   map[string]string
}

// Store хранит API-ключи. Реализация должна быть потокобезопасной.
//
// Create получает секрет, чтобы драйвер мог сам вычислить/проверить хэш,
// но обязан сохранять только Key.Hash и никогда — plaintext-секрет.
type Store interface {
	Create(ctx context.Context, k *Key, secret string) error
	GetByID(ctx context.Context, id string) (*Key, error)
	Revoke(ctx context.Context, id string) error
	List(ctx context.Context) ([]*Key, error)
}

// Section — секция конфига flecta.apikey.
type Section struct {
	// Header — заголовок, из которого читается ключ.
	Header string `json:"header" default:"X-API-Key"`
	// Pepper — необязательный секрет для HMAC-SHA256 хэширования ключей.
	Pepper config.Secret `json:"pepper"`
}

// Authenticator проверяет API-ключи и выдаёт их.
type Authenticator struct {
	store Store
	cfg   *Section
}

// Убеждаемся, что сервер сможет автоматически подключить middleware.
var _ web.MiddlewareProvider = (*Authenticator)(nil)

// New создаёт аутентификатор. store обязателен; nil cfg означает пустую
// секцию: заголовок по умолчанию подставляется здесь же.
func New(store Store, cfg *Section) (*Authenticator, error) {
	if store == nil {
		return nil, errors.New("apikey: nil store")
	}
	var c Section
	if cfg != nil {
		c = *cfg
	}
	c.Header = strings.TrimSpace(c.Header)
	if c.Header == "" {
		c.Header = defaultHeader
	}
	if err := validateHeader(c.Header); err != nil {
		return nil, err
	}
	return &Authenticator{store: store, cfg: &c}, nil
}

// validateHeader проверяет, что имя заголовка — корректный HTTP-token.
func validateHeader(name string) error {
	if name == "" {
		return errors.New("apikey: header is empty")
	}
	for i := 0; i < len(name); i++ {
		if !isTokenChar(name[i]) {
			return fmt.Errorf("apikey: invalid header name %q", name)
		}
	}
	return nil
}

// isTokenChar сообщает, входит ли байт в RFC 9110 token.
func isTokenChar(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	}
	switch c {
	case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	}
	return false
}

// Header returns the configured HTTP header name carrying the API key.
func (a *Authenticator) Header() string {
	if a == nil || a.cfg == nil || a.cfg.Header == "" {
		return defaultHeader
	}
	return a.cfg.Header
}

// Verify validates a raw API key (flk_<id>_<secret>) and returns the resolved
// Principal without requiring an active web.Scope in ctx.
func (a *Authenticator) Verify(ctx context.Context, raw string) (*auth.Principal, error) {
	if a == nil || a.store == nil {
		return nil, errors.New("apikey: authenticator is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	id, secret, ok := parseKey(strings.TrimSpace(raw))
	if !ok {
		return nil, errors.New("apikey: invalid api key")
	}
	key, err := a.store.GetByID(ctx, id)
	if err != nil || key == nil || key.Revoked || expired(key.ExpiresAt, time.Now()) || !a.secretMatches(key.Hash, secret) {
		return nil, errors.New("apikey: invalid api key")
	}
	return buildPrincipal(id, key), nil
}

// buildPrincipal собирает Principal из проверенного ключа и заполняет Extra.
func buildPrincipal(id string, key *Key) *auth.Principal {
	subject := "apikey:" + id
	p := auth.NewPrincipal(subject).
		WithRoles(key.Roles...).
		WithScopes(key.Scopes...)
	p.Expires = key.ExpiresAt
	p.Extra = map[string]any{
		"key_id":     id,
		"key_prefix": key.Prefix,
	}
	if key.TenantID != "" {
		p.Extra["tenant_id"] = key.TenantID
	}
	return p
}

// IssueRequest описывает параметры выпуска API-ключа для тенанта.
type IssueRequest struct {
	TenantID string
	Name     string
	Prefix   string
	Roles    []string
	Scopes   []string
	Metadata map[string]string
	TTL      time.Duration
}

// Issue создаёт ключ и возвращает его id и секрет. Секрет возвращается один
// раз: в хранилище попадает только его хэш. ttl == 0 — бессрочный ключ,
// отрицательный ttl — ошибка.
func (a *Authenticator) Issue(ctx context.Context, name string, roles, scopes []string, ttl time.Duration) (id, secret string, err error) {
	return a.IssueForTenant(ctx, IssueRequest{
		Name:   name,
		Roles:  roles,
		Scopes: scopes,
		TTL:    ttl,
	})
}

// IssueForTenant создаёт ключ с расширенными атрибутами (включая TenantID,
// Prefix и Metadata) и возвращает его id и секрет.
func (a *Authenticator) IssueForTenant(ctx context.Context, req IssueRequest) (id, secret string, err error) {
	if a == nil || a.store == nil {
		return "", "", errors.New("apikey: authenticator is not configured")
	}
	if req.TTL < 0 {
		return "", "", errors.New("apikey: ttl must not be negative")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	rawID := make([]byte, idBytes)
	if _, err := rand.Read(rawID); err != nil {
		return "", "", fmt.Errorf("apikey: generate id: %w", err)
	}
	rawSecret := make([]byte, secretBytes)
	if _, err := rand.Read(rawSecret); err != nil {
		return "", "", fmt.Errorf("apikey: generate secret: %w", err)
	}

	id = hex.EncodeToString(rawID)
	secret = base64.RawURLEncoding.EncodeToString(rawSecret)
	now := time.Now()
	k := &Key{
		ID:        id,
		TenantID:  req.TenantID,
		Prefix:    req.Prefix,
		Name:      req.Name,
		Hash:      a.hashSecret(secret),
		Roles:     append([]string(nil), req.Roles...),
		Scopes:    append([]string(nil), req.Scopes...),
		Metadata:  maps.Clone(req.Metadata),
		CreatedAt: now,
	}
	if req.TTL > 0 {
		k.ExpiresAt = now.Add(req.TTL)
	}
	if err := a.store.Create(ctx, k, secret); err != nil {
		return "", "", fmt.Errorf("apikey: create: %w", err)
	}
	return id, secret, nil
}

const hmacPrefix = "hmac256:"

func (a *Authenticator) pepper() string {
	if a == nil || a.cfg == nil {
		return ""
	}
	return a.cfg.Pepper.Reveal()
}

func (a *Authenticator) hashSecret(secret string) string {
	if p := a.pepper(); p != "" {
		return hashSecretHMAC(secret, p)
	}
	return hashSecret(secret)
}

func (a *Authenticator) secretMatches(hash, secret string) bool {
	return secretMatchesWithPepper(hash, secret, a.pepper())
}

// hashSecretHMAC возвращает "hmac256:<hex>" HMAC-SHA256(pepper, secret).
func hashSecretHMAC(secret, pepper string) string {
	mac := hmac.New(sha256.New, []byte(pepper))
	mac.Write([]byte(secret))
	return hmacPrefix + hex.EncodeToString(mac.Sum(nil))
}

// hashSecret возвращает lowercase hex SHA-256 секрета, как он был выдан
// (то есть от base64url-строки, а не от декодированных байт).
func hashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// secretMatchesWithPepper проверяет HMAC-хэш (если задан префикс hmac256:)
// или откатывается к обычному hex SHA-256 для legacy-ключей.
func secretMatchesWithPepper(hash, secret, pepper string) bool {
	if hexHash, isHMAC := strings.CutPrefix(hash, hmacPrefix); isHMAC {
		if pepper == "" {
			return false
		}
		want, err := hex.DecodeString(hexHash)
		if err != nil || len(want) != sha256.Size {
			return false
		}
		mac := hmac.New(sha256.New, []byte(pepper))
		mac.Write([]byte(secret))
		return subtleConstantTimeCompare(mac.Sum(nil), want)
	}
	return secretMatches(hash, secret)
}

// secretMatches сравнивает хэш из хранилища с секретом за постоянное время.
func secretMatches(hash, secret string) bool {
	want, err := hex.DecodeString(hash)
	if err != nil || len(want) != sha256.Size {
		return false
	}
	got := sha256.Sum256([]byte(secret))
	return subtleConstantTimeCompare(got[:], want)
}

type moduleKey struct{}

// Module возвращает stateless-бандл apikey (секция flecta.apikey, *MemoryStore и *Authenticator).
func Module() flecta.Component {
	return flecta.Module(
		flecta.Config[Section](flecta.Path("apikey")),
		flecta.Of(NewMemoryStore),
		flecta.Of(New),
	)
}

// Enable регистрирует модуль: секцию flecta.apikey, in-memory Store по
// умолчанию и *Authenticator. Идемпотентен до вызова flecta.ResetRegistry.
//
// *Authenticator реализует web.MiddlewareProvider, поэтому web.Server сам
// ставит его middleware в цепочку перед auth. Для собственного хранилища
// зарегистрируйте его как apikey.Store с flecta.Mock/Override либо соберите
// приложение без Enable, вызвав flecta.Config[Section], flecta.Of(store) и
// flecta.Of(New).
func Enable() {
	flecta.UseOnce(moduleKey{}, Module())
}
