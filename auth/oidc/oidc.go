// Package oidc — OAuth2/OIDC для flecta: resource server, code flow, M2M-клиенты.
package oidc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/auth"
	"github.com/baibeicha/flecta/config"
)

// ErrAudienceRequired — ResourceServer=true, но Audience не задан.
//
// Без ожидаемого audience проверка aud отключалась бы, и валидно подписанный
// токен, выпущенный IdP для другого клиента (в том числе ID-токен), принимался
// бы как access-токен.
var ErrAudienceRequired = errors.New("oidc: flecta.oidc.audience is required for resource server")

// ErrPublicURLRequired — DPoP включён, но PublicURL не задан.
//
// htu DPoP-proof строится из внешнего origin сервиса. Брать его из Host и
// X-Forwarded-Proto нельзя: оба значения контролирует клиент (за прокси —
// тоже), и тогда проверка htu становится управляемой.
var ErrPublicURLRequired = errors.New("oidc: flecta.oidc.public_url is required when dpop is enabled")

// ErrReplayStoreRequired — DPoP включён, настроен Redis-store (HA), но общий
// ReplayStore не задан через dpop.UseReplayStore, а in-memory режим явно не
// разрешён. Fail-closed: иначе replay-защита работает только в пределах одной
// реплики.
var ErrReplayStoreRequired = errors.New("oidc: dpop with a Redis store requires dpop.UseReplayStore(...) or flecta.oidc.allow_in_memory_replay=true")

// validateSection проверяет обязательные поля секции.
func validateSection(cfg *Section) error {
	if cfg.ResourceServer && cfg.Audience == "" {
		return ErrAudienceRequired
	}
	// O-07: state-cookie и code передаются по redirect_uri, поэтому
	// абсолютный redirect_url обязан быть https (localhost — для разработки).
	if err := validateRedirectURL(cfg.RedirectURL); err != nil {
		return err
	}
	// D-02: без внешнего origin DPoP-проверка опиралась бы на Host/XFP.
	if cfg.DPoP && strings.TrimSpace(cfg.PublicURL) == "" {
		return ErrPublicURLRequired
	}
	if strings.TrimSpace(cfg.PublicURL) != "" {
		if err := validatePublicURL(cfg.PublicURL); err != nil {
			return err
		}
	}
	return nil
}

// validateRedirectURL принимает относительный путь или абсолютный https-URL.
// http допускается только для localhost: иначе state и code уходят открытым
// текстом.
func validateRedirectURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("oidc: flecta.oidc.redirect_url %q is malformed: %w", raw, err)
	}
	if u.Scheme == "" && u.Host == "" {
		// Относительный путь резолвится браузером относительно текущего origin.
		return nil
	}
	if u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("oidc: flecta.oidc.redirect_url %q must be an absolute URL or a path", raw)
	}
	if schemeAllows(u) {
		return nil
	}
	return errors.New("oidc: flecta.oidc.redirect_url must use https (http is allowed only for localhost)")
}

// validatePublicURL проверяет, что public_url — это origin (scheme://host[:port])
// без пути, query и fragment.
func validatePublicURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("oidc: flecta.oidc.public_url %q is malformed: %w", raw, err)
	}
	if u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("oidc: flecta.oidc.public_url %q must be an absolute URL", raw)
	}
	if u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return errors.New("oidc: flecta.oidc.public_url must be an origin without userinfo, query or fragment")
	}
	if path := strings.Trim(u.Path, "/"); path != "" {
		return errors.New("oidc: flecta.oidc.public_url must be an origin without a path")
	}
	if schemeAllows(u) {
		return nil
	}
	return errors.New("oidc: flecta.oidc.public_url must use https (http is allowed only for localhost)")
}

// schemeAllows сообщает, что URL можно использовать: https или http на
// localhost (локальная разработка).
func schemeAllows(u *url.URL) bool {
	switch strings.ToLower(u.Scheme) {
	case "https":
		return true
	case "http":
		return isLocalhostHost(u.Hostname())
	}
	return false
}

// isLocalhostHost сообщает, что host указывает на локальную машину.
func isLocalhostHost(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if h == "localhost" {
		return true
	}
	addr, err := netip.ParseAddr(h)
	return err == nil && addr.IsLoopback()
}

// warnInsecureCookie предупреждает, что state-cookie уйдёт без флага Secure:
// браузер отправит её по открытому http.
func warnInsecureCookie(cfg *Section) {
	if cfg.CookieSecure {
		return
	}
	slog.Warn("oidc: flecta.oidc.cookie_secure=false: state cookie is sent without Secure flag",
		"issuer", cfg.Issuer, "state_cookie", cfg.StateCookie)
}

// Section — секция конфига flecta.oidc.
type Section struct {
	Issuer       string        `json:"issuer" validate:"required"`
	Audience     string        `json:"audience"`
	ClientID     string        `json:"client_id"`
	ClientSecret config.Secret `json:"client_secret"`
	RedirectURL  string        `json:"redirect_url" default:"/auth/oidc/callback"`
	AfterLogin   string        `json:"after_login" default:"/"`
	Scopes       []string      `json:"scopes" default:"openid"`

	// PublicURL — внешний origin сервиса (scheme://host[:port]) для построения
	// абсолютных URL. Обязателен при dpop=true: htu proof нельзя строить из
	// Host/X-Forwarded-Proto, которые контролирует клиент.
	PublicURL string `json:"public_url"`

	ResourceServer bool `json:"resource_server" default:"true"`
	Login          bool `json:"login" default:"false"`
	Introspection  bool `json:"introspection" default:"false"`
	DPoP           bool `json:"dpop" default:"false"`
	// AllowInMemoryReplay разрешает in-memory DPoP replay-кэш даже при
	// настроенном Redis-store. Только для одного инстанса/разработки.
	AllowInMemoryReplay bool `json:"allow_in_memory_replay" default:"false"`

	FrontChannelLogout bool `json:"frontchannel_logout" default:"true"`
	BackChannelLogout  bool `json:"backchannel_logout" default:"true"`

	RolesClaim  string `json:"roles_claim" default:"roles"`
	ScopesClaim string `json:"scopes_claim" default:"scope"`

	// AccessTokenTypes — допустимые значения claim typ/token_use. По умолчанию
	// Bearer (Keycloak), at+jwt (RFC 9068), access_token и access. Проверка
	// fail-closed: неизвестное значение считается не access-токеном (защита от
	// token confusion с ID-токеном).
	AccessTokenTypes []string `json:"access_token_types"`

	HTTPTimeout  time.Duration `json:"http_timeout" default:"10s"`
	StateCookie  string        `json:"state_cookie" default:"flecta_oidc_state"`
	CookieSecure bool          `json:"cookie_secure" default:"true"`
	SessionTTL   time.Duration `json:"session_ttl" default:"24h"`

	Routes *RoutesSection `json:"routes"`
}

// RoutesSection — пути встроенных OIDC-роутов.
type RoutesSection struct {
	Login        string `json:"login" default:"/auth/oidc/login"`
	Callback     string `json:"callback" default:"/auth/oidc/callback"`
	Logout       string `json:"logout" default:"/auth/oidc/logout"`
	FrontChannel string `json:"front_channel" default:"/auth/oidc/frontchannel-logout"`
	BackChannel  string `json:"back_channel" default:"/auth/oidc/backchannel-logout"`
}

func normalize(cfg *Section) *Section {
	if cfg.RedirectURL == "" {
		cfg.RedirectURL = "/auth/oidc/callback"
	}
	if cfg.AfterLogin == "" {
		cfg.AfterLogin = "/"
	}
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = []string{"openid"}
	}
	if cfg.RolesClaim == "" {
		cfg.RolesClaim = "roles"
	}
	if cfg.ScopesClaim == "" {
		cfg.ScopesClaim = "scope"
	}
	cfg.PublicURL = strings.TrimRight(strings.TrimSpace(cfg.PublicURL), "/")
	cfg.AccessTokenTypes = normalizeTokenTypes(cfg.AccessTokenTypes)
	if cfg.HTTPTimeout <= 0 {
		cfg.HTTPTimeout = 10 * time.Second
	}
	if cfg.StateCookie == "" {
		cfg.StateCookie = "flecta_oidc_state"
	}
	if cfg.SessionTTL <= 0 {
		cfg.SessionTTL = 24 * time.Hour
	}
	if cfg.Routes == nil {
		cfg.Routes = &RoutesSection{}
	}
	if cfg.Routes.Login == "" {
		cfg.Routes.Login = "/auth/oidc/login"
	}
	if cfg.Routes.Callback == "" {
		cfg.Routes.Callback = "/auth/oidc/callback"
	}
	if cfg.Routes.Logout == "" {
		cfg.Routes.Logout = "/auth/oidc/logout"
	}
	if cfg.Routes.FrontChannel == "" {
		cfg.Routes.FrontChannel = "/auth/oidc/frontchannel-logout"
	}
	if cfg.Routes.BackChannel == "" {
		cfg.Routes.BackChannel = "/auth/oidc/backchannel-logout"
	}
	return cfg
}

// Provider — discovery, JWKS, oauth2-конфиг и проверка ID-токенов.
type Provider struct {
	cfg      *Section
	provider *oidc.Provider
	keyset   oidc.KeySet
	verifier *oidc.IDTokenVerifier
	oauth2   *oauth2.Config
	http     *http.Client

	introspectionURL string
	endSessionURL    string
}

// NewProvider выполняет discovery и готовит ключи/эндпоинты.
func NewProvider(ctx context.Context, cfg *Section) (*Provider, error) {
	if cfg == nil || cfg.Issuer == "" {
		return nil, errors.New("oidc: flecta.oidc.issuer is required")
	}
	// Проверяем до discovery: ошибка конфигурации не должна зависеть от
	// доступности IdP.
	if err := validateSection(cfg); err != nil {
		return nil, err
	}
	cfg = normalize(cfg)
	warnInsecureCookie(cfg)

	hc := &http.Client{Timeout: cfg.HTTPTimeout}
	discoCtx := oidc.ClientContext(ctx, hc)

	discovered, err := oidc.NewProvider(discoCtx, cfg.Issuer)
	if err != nil {
		return nil, errors.New("oidc: discovery " + cfg.Issuer + ": " + err.Error())
	}

	var meta struct {
		JWKSURL       string `json:"jwks_uri"`
		Introspection string `json:"introspection_endpoint"`
		EndSession    string `json:"end_session_endpoint"`
	}
	if err := discovered.Claims(&meta); err != nil {
		return nil, errors.New("oidc: discovery claims: " + err.Error())
	}

	p := &Provider{
		cfg:              cfg,
		provider:         discovered,
		http:             hc,
		introspectionURL: meta.Introspection,
		endSessionURL:    meta.EndSession,
	}

	if meta.JWKSURL != "" {
		p.keyset = oidc.NewRemoteKeySet(discoCtx, meta.JWKSURL)
	}
	if cfg.ResourceServer && p.keyset == nil {
		return nil, errors.New("oidc: jwks_uri is missing in discovery document")
	}

	if cfg.Login {
		if cfg.ClientID == "" {
			return nil, errors.New("oidc: flecta.oidc.client_id is required for login")
		}
		p.oauth2 = &oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret.Reveal(),
			Endpoint:     discovered.Endpoint(),
			RedirectURL:  cfg.RedirectURL,
			Scopes:       cfg.Scopes,
		}
		p.verifier = discovered.Verifier(&oidc.Config{ClientID: cfg.ClientID})
	}

	return p, nil
}

type moduleKey struct{}

// Module возвращает stateless-бандл OIDC-модуля (секция flecta.oidc, провайдер,
// StateStore, Service и Controller) без глобального состояния.
func Module() flecta.Component {
	return flecta.Module(
		flecta.Config[Section](flecta.Path("oidc")),
		flecta.Of(NewProvider),
		flecta.Of(NewMemoryStateStore, flecta.As[StateStore]()),
		flecta.Of(NewService),
		flecta.Of(NewControllerWithStateStore),
	)
}

// Enable регистрирует OIDC-модуль: секцию flecta.oidc, провайдера,
// resource-server middleware и роуты входа.
// Идемпотентен до вызова flecta.ResetRegistry.
func Enable() {
	flecta.UseOnce(moduleKey{}, Module())
}

// AuthSection возвращает секцию auth (для проверки режима).
func authModeValid(a *auth.Section) bool { return a != nil && a.Mode == "stateful" }
